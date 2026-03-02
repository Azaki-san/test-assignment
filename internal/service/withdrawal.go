package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"

	"withdrawal-service/internal/domain"
	"withdrawal-service/internal/repository"
)

// CreateRequest содержит валидированные входные данные для создания вывода средств.
type CreateRequest struct {
	UserID         uuid.UUID
	Amount         decimal.Decimal
	Currency       string
	Destination    string
	IdempotencyKey string
}

// WithdrawalResponse — форма JSON-ответа, возвращаемого клиентам.
type WithdrawalResponse struct {
	ID          string `json:"id"`
	UserID      string `json:"user_id"`
	Amount      string `json:"amount"`
	Currency    string `json:"currency"`
	Destination string `json:"destination"`
	Status      string `json:"status"`
	CreatedAt   string `json:"created_at"`
}

// WithdrawalService содержит бизнес-логику сервиса.
type WithdrawalService struct {
	repo   *repository.Postgres
	pool   *pgxpool.Pool
	logger *slog.Logger
}

// New создаёт WithdrawalService.
func New(repo *repository.Postgres, pool *pgxpool.Pool, logger *slog.Logger) *WithdrawalService {
	return &WithdrawalService{repo: repo, pool: pool, logger: logger}
}

// CreateWithdrawal создаёт новый вывод средств с поддержкой идемпотентности и блокировки баланса.
// Возвращает: вывод, isNew (true=201 / false=200 кэш), ошибку.
func (s *WithdrawalService) CreateWithdrawal(ctx context.Context, req CreateRequest) (*domain.Withdrawal, bool, error) {
	hash := payloadHash(req.UserID.String(), req.Amount.String(), req.Currency, req.Destination)

	// 1. Проверка идемпотентности (до открытия транзакции)
	existing, err := s.repo.GetByIdempotencyKey(ctx, req.IdempotencyKey)
	if err == nil {
		if existing.PayloadHash != hash {
			return nil, false, domain.ErrIdempotencyConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return nil, false, fmt.Errorf("idempotency check: %w", err)
	}

	// 2. Формируем объект вывода заранее для предварительного вычисления response_body
	now := time.Now().UTC()
	w := &domain.Withdrawal{
		ID:             uuid.New(),
		UserID:         req.UserID,
		Amount:         req.Amount,
		Currency:       req.Currency,
		Destination:    req.Destination,
		Status:         domain.StatusPending,
		IdempotencyKey: req.IdempotencyKey,
		PayloadHash:    hash,
		CreatedAt:      now,
		UpdatedAt:      now,
	}

	// Предварительно вычисляем тело ответа для кэша идемпотентности
	respBody, _ := json.Marshal(ToResponse(w))
	w.ResponseBody = respBody

	// 3. Транзакция: блокировка баланса -> списание -> вставка вывода -> вставка записи журнала
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	balance, err := s.repo.GetBalanceForUpdate(ctx, tx, req.UserID)
	if err != nil {
		return nil, false, fmt.Errorf("get balance: %w", err)
	}

	if balance.LessThan(req.Amount) {
		return nil, false, domain.ErrInsufficientFunds
	}

	if err := s.repo.DeductBalance(ctx, tx, req.UserID, req.Amount); err != nil {
		return nil, false, fmt.Errorf("deduct balance: %w", err)
	}

	if err := s.repo.CreateWithdrawal(ctx, tx, w); err != nil {
		// Обработка гонки: конкурирующий запрос с тем же ключом идемпотентности выиграл INSERT
		if repository.IsUniqueViolation(err) {
			tx.Rollback(ctx)
			existing, err2 := s.repo.GetByIdempotencyKey(ctx, req.IdempotencyKey)
			if err2 != nil {
				return nil, false, fmt.Errorf("re-read after race: %w", err2)
			}
			if existing.PayloadHash != hash {
				return nil, false, domain.ErrIdempotencyConflict
			}
			return existing, false, nil
		}
		return nil, false, fmt.Errorf("create withdrawal: %w", err)
	}

	entry := &domain.LedgerEntry{
		ID:           uuid.New(),
		WithdrawalID: w.ID,
		UserID:       req.UserID,
		Amount:       req.Amount,
		Type:         "debit",
		CreatedAt:    now,
	}
	if err := s.repo.CreateLedgerEntry(ctx, tx, entry); err != nil {
		return nil, false, fmt.Errorf("create ledger entry: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("commit: %w", err)
	}

	s.logger.InfoContext(ctx, "withdrawal created",
		slog.String("withdrawal_id", w.ID.String()),
		slog.String("user_id", w.UserID.String()),
		slog.String("amount", w.Amount.String()))

	return w, true, nil
}

// GetWithdrawal возвращает вывод средств по идентификатору.
func (s *WithdrawalService) GetWithdrawal(ctx context.Context, id uuid.UUID) (*domain.Withdrawal, error) {
	return s.repo.GetByID(ctx, id)
}

// ConfirmWithdrawal атомарно переводит вывод в статус confirmed и создаёт кредитовую запись в журнале.
func (s *WithdrawalService) ConfirmWithdrawal(ctx context.Context, id uuid.UUID) (*domain.Withdrawal, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin confirm tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if err := s.repo.ConfirmWithdrawalTx(ctx, tx, id); err != nil {
		return nil, fmt.Errorf("confirm withdrawal: %w", err)
	}

	// Читаем в рамках транзакции, чтобы видеть обновлённую строку для записи журнала.
	w, err := s.repo.GetByIDTx(ctx, tx, id)
	if err != nil {
		return nil, fmt.Errorf("get confirmed withdrawal: %w", err)
	}

	entry := &domain.LedgerEntry{
		ID:           uuid.New(),
		WithdrawalID: w.ID,
		UserID:       w.UserID,
		Amount:       w.Amount,
		Type:         "credit",
		CreatedAt:    time.Now().UTC(),
	}
	if err := s.repo.CreateLedgerEntry(ctx, tx, entry); err != nil {
		return nil, fmt.Errorf("create credit ledger entry: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit confirm: %w", err)
	}

	s.logger.InfoContext(ctx, "withdrawal confirmed",
		slog.String("withdrawal_id", w.ID.String()),
		slog.String("user_id", w.UserID.String()))

	return w, nil
}

// ToResponse преобразует Withdrawal в форму HTTP-ответа.
func ToResponse(w *domain.Withdrawal) WithdrawalResponse {
	return WithdrawalResponse{
		ID:          w.ID.String(),
		UserID:      w.UserID.String(),
		Amount:      w.Amount.String(),
		Currency:    w.Currency,
		Destination: w.Destination,
		Status:      string(w.Status),
		CreatedAt:   w.CreatedAt.Format(time.RFC3339),
	}
}

// payloadHash вычисляет детерминированный хэш полей запроса на создание.
func payloadHash(userID, amount, currency, destination string) string {
	data := fmt.Sprintf("%s|%s|%s|%s", userID, amount, currency, destination)
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}
