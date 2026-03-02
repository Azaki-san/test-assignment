package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"withdrawal-service/internal/domain"
	"withdrawal-service/internal/repository"
	"withdrawal-service/internal/testutil"
)

func TestGetBalanceForUpdate(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	repo := repository.New(pool)

	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "500")

	tx, err := pool.Begin(context.Background())
	require.NoError(t, err)
	defer tx.Rollback(context.Background())

	balance, err := repo.GetBalanceForUpdate(context.Background(), tx, userID)
	require.NoError(t, err)
	assert.Equal(t, "500", balance.String())
}

func TestGetBalanceForUpdate_NotFound(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	repo := repository.New(pool)

	tx, _ := pool.Begin(context.Background())
	defer tx.Rollback(context.Background())

	_, err := repo.GetBalanceForUpdate(context.Background(), tx, uuid.New())
	assert.ErrorIs(t, err, domain.ErrNotFound)
}

func TestCreateAndGetWithdrawal(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	repo := repository.New(pool)

	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	tx, err := pool.Begin(context.Background())
	require.NoError(t, err)
	defer tx.Rollback(context.Background())

	_, err = repo.GetBalanceForUpdate(context.Background(), tx, userID)
	require.NoError(t, err)
	require.NoError(t, repo.DeductBalance(context.Background(), tx, userID, decimal.RequireFromString("100")))

	w := &domain.Withdrawal{
		ID:             uuid.New(),
		UserID:         userID,
		Amount:         decimal.RequireFromString("100"),
		Currency:       "USDT",
		Destination:    "0xABCDEF",
		Status:         domain.StatusPending,
		IdempotencyKey: "key-1",
		PayloadHash:    "hash-abc",
		ResponseBody:   []byte(`{"id":"test"}`),
		CreatedAt:      time.Now().UTC().Truncate(time.Millisecond),
		UpdatedAt:      time.Now().UTC().Truncate(time.Millisecond),
	}
	require.NoError(t, repo.CreateWithdrawal(context.Background(), tx, w))

	entry := &domain.LedgerEntry{
		ID:           uuid.New(),
		WithdrawalID: w.ID,
		UserID:       userID,
		Amount:       w.Amount,
		Type:         "debit",
		CreatedAt:    time.Now().UTC().Truncate(time.Millisecond),
	}
	require.NoError(t, repo.CreateLedgerEntry(context.Background(), tx, entry))
	require.NoError(t, tx.Commit(context.Background()))

	// GetByID
	got, err := repo.GetByID(context.Background(), w.ID)
	require.NoError(t, err)
	assert.Equal(t, w.ID, got.ID)
	assert.Equal(t, domain.StatusPending, got.Status)
	assert.Equal(t, "100", got.Amount.String())

	// GetByIdempotencyKey
	got2, err := repo.GetByIdempotencyKey(context.Background(), "key-1")
	require.NoError(t, err)
	assert.Equal(t, w.ID, got2.ID)
}

func TestGetByID_NotFound(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	repo := repository.New(pool)

	_, err := repo.GetByID(context.Background(), uuid.New())
	assert.ErrorIs(t, err, domain.ErrNotFound)
}

func TestConfirmWithdrawal(t *testing.T) {
	pool := testutil.SetupTestDB(t)
	repo := repository.New(pool)

	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	tx, _ := pool.Begin(context.Background())
	_, _ = repo.GetBalanceForUpdate(context.Background(), tx, userID)
	_ = repo.DeductBalance(context.Background(), tx, userID, decimal.RequireFromString("100"))

	w := &domain.Withdrawal{
		ID: uuid.New(), UserID: userID,
		Amount: decimal.RequireFromString("100"), Currency: "USDT",
		Destination: "0xABC", Status: domain.StatusPending,
		IdempotencyKey: "key-confirm", PayloadHash: "hash",
		ResponseBody: []byte(`{}`),
		CreatedAt:    time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	_ = repo.CreateWithdrawal(context.Background(), tx, w)
	_ = tx.Commit(context.Background())

	require.NoError(t, repo.ConfirmWithdrawal(context.Background(), w.ID))

	got, _ := repo.GetByID(context.Background(), w.ID)
	assert.Equal(t, domain.StatusConfirmed, got.Status)

	// Confirming again should fail
	err := repo.ConfirmWithdrawal(context.Background(), w.ID)
	assert.ErrorIs(t, err, domain.ErrInvalidStatus)
}
