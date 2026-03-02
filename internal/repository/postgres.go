package repository

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"withdrawal-service/internal/domain"
)

// Postgres реализует все операции с базой данных.
type Postgres struct {
	pool *pgxpool.Pool
}

// New создаёт репозиторий на основе переданного пула соединений.
func New(pool *pgxpool.Pool) *Postgres {
	return &Postgres{pool: pool}
}

// GetBalanceForUpdate блокирует строку баланса и возвращает сумму в рамках транзакции.
func (r *Postgres) GetBalanceForUpdate(ctx context.Context, tx pgx.Tx, userID uuid.UUID) (decimal.Decimal, error) {
	var s string
	err := tx.QueryRow(ctx,
		"SELECT amount::text FROM balances WHERE user_id = $1 FOR UPDATE",
		userID).Scan(&s)
	if errors.Is(err, pgx.ErrNoRows) {
		return decimal.Zero, domain.ErrNotFound
	}
	if err != nil {
		return decimal.Zero, err
	}
	return decimal.NewFromString(s)
}

// DeductBalance вычитает сумму из баланса пользователя в рамках транзакции.
func (r *Postgres) DeductBalance(ctx context.Context, tx pgx.Tx, userID uuid.UUID, amount decimal.Decimal) error {
	_, err := tx.Exec(ctx,
		"UPDATE balances SET amount = amount - $1::numeric, updated_at = NOW() WHERE user_id = $2",
		amount.String(), userID)
	return err
}

// CreateWithdrawal вставляет новую запись о выводе средств в рамках транзакции.
func (r *Postgres) CreateWithdrawal(ctx context.Context, tx pgx.Tx, w *domain.Withdrawal) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO withdrawals
			(id, user_id, amount, currency, destination, status, idempotency_key, payload_hash, response_body, created_at, updated_at)
		VALUES ($1, $2, $3::numeric, $4, $5, $6, $7, $8, $9, $10, $11)`,
		w.ID, w.UserID, w.Amount.String(), w.Currency, w.Destination, string(w.Status),
		w.IdempotencyKey, w.PayloadHash, w.ResponseBody, w.CreatedAt, w.UpdatedAt)
	return err
}

// CreateLedgerEntry вставляет запись в журнал операций в рамках транзакции.
func (r *Postgres) CreateLedgerEntry(ctx context.Context, tx pgx.Tx, e *domain.LedgerEntry) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO ledger_entries (id, withdrawal_id, user_id, amount, type, created_at)
		VALUES ($1, $2, $3, $4::numeric, $5, $6)`,
		e.ID, e.WithdrawalID, e.UserID, e.Amount.String(), e.Type, e.CreatedAt)
	return err
}

// GetByID возвращает вывод средств по первичному ключу.
func (r *Postgres) GetByID(ctx context.Context, id uuid.UUID) (*domain.Withdrawal, error) {
	return r.scanWithdrawal(r.pool.QueryRow(ctx, `
		SELECT id, user_id, amount::text, currency, destination, status,
		       idempotency_key, payload_hash, response_body, created_at, updated_at
		FROM withdrawals WHERE id = $1`, id))
}

// GetByIDTx возвращает вывод средств по первичному ключу в рамках транзакции.
func (r *Postgres) GetByIDTx(ctx context.Context, tx pgx.Tx, id uuid.UUID) (*domain.Withdrawal, error) {
	return r.scanWithdrawal(tx.QueryRow(ctx, `
		SELECT id, user_id, amount::text, currency, destination, status,
		       idempotency_key, payload_hash, response_body, created_at, updated_at
		FROM withdrawals WHERE id = $1`, id))
}

// GetByIdempotencyKey возвращает вывод средств по ключу идемпотентности.
func (r *Postgres) GetByIdempotencyKey(ctx context.Context, key string) (*domain.Withdrawal, error) {
	return r.scanWithdrawal(r.pool.QueryRow(ctx, `
		SELECT id, user_id, amount::text, currency, destination, status,
		       idempotency_key, payload_hash, response_body, created_at, updated_at
		FROM withdrawals WHERE idempotency_key = $1`, key))
}

// ConfirmWithdrawal переводит вывод из статуса pending в confirmed.
// Возвращает ErrInvalidStatus, если вывод не в статусе pending.
func (r *Postgres) ConfirmWithdrawal(ctx context.Context, id uuid.UUID) error {
	result, err := r.pool.Exec(ctx, `
		UPDATE withdrawals SET status = 'confirmed', updated_at = NOW()
		WHERE id = $1 AND status = 'pending'`, id)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return domain.ErrInvalidStatus
	}
	return nil
}

// ConfirmWithdrawalTx переводит вывод из статуса pending в confirmed в рамках транзакции.
// Возвращает ErrInvalidStatus, если вывод не в статусе pending.
func (r *Postgres) ConfirmWithdrawalTx(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	result, err := tx.Exec(ctx, `
		UPDATE withdrawals SET status = 'confirmed', updated_at = NOW()
		WHERE id = $1 AND status = 'pending'`, id)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return domain.ErrInvalidStatus
	}
	return nil
}

// scanWithdrawal считывает одну строку результата в структуру Withdrawal.
func (r *Postgres) scanWithdrawal(row pgx.Row) (*domain.Withdrawal, error) {
	var w domain.Withdrawal
	var amountStr string
	var status string
	err := row.Scan(
		&w.ID, &w.UserID, &amountStr, &w.Currency, &w.Destination, &status,
		&w.IdempotencyKey, &w.PayloadHash, &w.ResponseBody, &w.CreatedAt, &w.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	w.Status = domain.Status(status)
	w.Amount, err = decimal.NewFromString(amountStr)
	return &w, err
}

// IsUniqueViolation возвращает true, если ошибка вызвана нарушением уникального ограничения PostgreSQL.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
