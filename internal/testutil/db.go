package testutil

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"withdrawal-service/migrations"
)

// SetupTestDB запускает реальный контейнер PostgreSQL для интеграционных тестов.
// Контейнер останавливается по завершении теста.
func SetupTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	req := testcontainers.ContainerRequest{
		Image:        "postgres:14-alpine",
		ExposedPorts: []string{"5432/tcp"},
		Env: map[string]string{
			"POSTGRES_USER":     "test",
			"POSTGRES_PASSWORD": "test",
			"POSTGRES_DB":       "testdb",
		},
		WaitingFor: wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).
			WithStartupTimeout(60 * time.Second),
	}

	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	require.NoError(t, err, "failed to start postgres container")
	t.Cleanup(func() {
		if err := container.Terminate(ctx); err != nil {
			t.Logf("failed to terminate container: %v", err)
		}
	})

	host, err := container.Host(ctx)
	require.NoError(t, err)
	port, err := container.MappedPort(ctx, "5432")
	require.NoError(t, err)

	connStr := fmt.Sprintf("postgres://test:test@%s:%s/testdb?sslmode=disable", host, port.Port())

	pool, err := pgxpool.New(ctx, connStr)
	require.NoError(t, err)
	t.Cleanup(pool.Close)

	// Применяем миграции
	_, err = pool.Exec(ctx, migrations.Schema)
	require.NoError(t, err, "failed to run migrations")

	return pool
}

// SeedBalance добавляет запись баланса для пользователя. amount — строка вида "1000.00".
func SeedBalance(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID, amount string) {
	t.Helper()
	_, err := pool.Exec(context.Background(),
		"INSERT INTO balances (user_id, amount) VALUES ($1, $2::numeric)",
		userID, amount)
	require.NoError(t, err)
}

// GetBalance возвращает текущий баланс пользователя в виде decimal.Decimal.
func GetBalance(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) decimal.Decimal {
	t.Helper()
	var s string
	err := pool.QueryRow(context.Background(),
		"SELECT amount::text FROM balances WHERE user_id = $1", userID).Scan(&s)
	require.NoError(t, err)
	d, err := decimal.NewFromString(s)
	require.NoError(t, err)
	return d
}

// CountWithdrawals возвращает количество выводов средств для пользователя.
func CountWithdrawals(t *testing.T, pool *pgxpool.Pool, userID uuid.UUID) int {
	t.Helper()
	var count int
	pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM withdrawals WHERE user_id = $1", userID).Scan(&count)
	return count
}

// CountLedgerEntries возвращает количество записей журнала для вывода средств.
func CountLedgerEntries(t *testing.T, pool *pgxpool.Pool, withdrawalID uuid.UUID) int {
	t.Helper()
	var count int
	pool.QueryRow(context.Background(),
		"SELECT COUNT(*) FROM ledger_entries WHERE withdrawal_id = $1", withdrawalID).Scan(&count)
	return count
}
