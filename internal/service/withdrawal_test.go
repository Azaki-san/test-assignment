package service_test

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"withdrawal-service/internal/domain"
	"withdrawal-service/internal/repository"
	"withdrawal-service/internal/service"
	"withdrawal-service/internal/testutil"
)

func setup(t *testing.T) (*service.WithdrawalService, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	repo := repository.New(pool)
	svc := service.New(repo, pool, slog.Default())
	return svc, pool
}

// --- Create ---

func TestCreateWithdrawal_Success(t *testing.T) {
	svc, pool := setup(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	req := service.CreateRequest{
		UserID:         userID,
		Amount:         decimal.RequireFromString("100"),
		Currency:       "USDT",
		Destination:    "0xABCDEF",
		IdempotencyKey: "key-success",
	}

	w, isNew, err := svc.CreateWithdrawal(context.Background(), req)
	require.NoError(t, err)
	assert.True(t, isNew)
	assert.Equal(t, domain.StatusPending, w.Status)
	assert.Equal(t, "100", w.Amount.String())

	remaining := testutil.GetBalance(t, pool, userID)
	assert.Equal(t, "900", remaining.String())

	assert.Equal(t, 1, testutil.CountLedgerEntries(t, pool, w.ID))
}

func TestCreateWithdrawal_InsufficientBalance(t *testing.T) {
	svc, pool := setup(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "50")

	_, _, err := svc.CreateWithdrawal(context.Background(), service.CreateRequest{
		UserID: userID, Amount: decimal.RequireFromString("100"),
		Currency: "USDT", Destination: "0xABC", IdempotencyKey: "key-insuf",
	})
	assert.ErrorIs(t, err, domain.ErrInsufficientFunds)

	assert.Equal(t, "50", testutil.GetBalance(t, pool, userID).String())

	assert.Equal(t, 0, testutil.CountWithdrawals(t, pool, userID))
}

func TestCreateWithdrawal_Idempotent(t *testing.T) {
	svc, pool := setup(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	req := service.CreateRequest{
		UserID: userID, Amount: decimal.RequireFromString("100"),
		Currency: "USDT", Destination: "0xABC", IdempotencyKey: "key-idem",
	}

	w1, isNew1, err := svc.CreateWithdrawal(context.Background(), req)
	require.NoError(t, err)
	assert.True(t, isNew1)

	w2, isNew2, err := svc.CreateWithdrawal(context.Background(), req)
	require.NoError(t, err)
	assert.False(t, isNew2)
	assert.Equal(t, w1.ID, w2.ID)

	assert.Equal(t, 1, testutil.CountWithdrawals(t, pool, userID))
	assert.Equal(t, "900", testutil.GetBalance(t, pool, userID).String())
}

func TestCreateWithdrawal_IdempotencyConflict(t *testing.T) {
	svc, pool := setup(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	req1 := service.CreateRequest{
		UserID: userID, Amount: decimal.RequireFromString("100"),
		Currency: "USDT", Destination: "0xABC", IdempotencyKey: "key-conflict",
	}
	_, _, err := svc.CreateWithdrawal(context.Background(), req1)
	require.NoError(t, err)

	req2 := req1
	req2.Destination = "0xDEF"
	_, _, err = svc.CreateWithdrawal(context.Background(), req2)
	assert.ErrorIs(t, err, domain.ErrIdempotencyConflict)
}

func TestCreateWithdrawal_Concurrent(t *testing.T) {
	svc, pool := setup(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "100") // exactly 100

	const goroutines = 10
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		success int
	)

	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, err := svc.CreateWithdrawal(context.Background(), service.CreateRequest{
				UserID:         userID,
				Amount:         decimal.RequireFromString("100"),
				Currency:       "USDT",
				Destination:    "0xABC",
				IdempotencyKey: fmt.Sprintf("concurrent-key-%d", i), // unique keys
			})
			if err == nil {
				mu.Lock()
				success++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	assert.Equal(t, 1, success, "exactly one concurrent request should succeed")
	assert.Equal(t, "0", testutil.GetBalance(t, pool, userID).String())
	assert.Equal(t, 1, testutil.CountWithdrawals(t, pool, userID))
}

func TestCreateWithdrawal_ConcurrentSameIdempotencyKey(t *testing.T) {
	svc, pool := setup(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	req := service.CreateRequest{
		UserID:         userID,
		Amount:         decimal.RequireFromString("100"),
		Currency:       "USDT",
		Destination:    "0xABC",
		IdempotencyKey: "concurrent-same-key",
	}

	const goroutines = 10
	type result struct {
		w   *domain.Withdrawal
		err error
	}
	results := make([]result, goroutines)

	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w, _, err := svc.CreateWithdrawal(context.Background(), req)
			results[i] = result{w, err}
		}(i)
	}
	wg.Wait()

	// Все запросы должны завершиться без ошибок
	for i, r := range results {
		require.NoError(t, r.err, "goroutine %d should not error", i)
	}

	// Все должны вернуть один и тот же ID
	firstID := results[0].w.ID
	for i, r := range results {
		assert.Equal(t, firstID, r.w.ID, "goroutine %d should return the same withdrawal ID", i)
	}

	// В БД должна быть ровно одна запись и одно списание
	assert.Equal(t, 1, testutil.CountWithdrawals(t, pool, userID))
	assert.Equal(t, "900", testutil.GetBalance(t, pool, userID).String())
}

// --- Confirm ---

func TestConfirmWithdrawal_Success(t *testing.T) {
	svc, pool := setup(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	w, _, err := svc.CreateWithdrawal(context.Background(), service.CreateRequest{
		UserID: userID, Amount: decimal.RequireFromString("200"),
		Currency: "USDT", Destination: "0xABC", IdempotencyKey: "key-confirm",
	})
	require.NoError(t, err)

	confirmed, err := svc.ConfirmWithdrawal(context.Background(), w.ID)
	require.NoError(t, err)
	assert.Equal(t, domain.StatusConfirmed, confirmed.Status)

	assert.Equal(t, 2, testutil.CountLedgerEntries(t, pool, w.ID))
}

func TestConfirmWithdrawal_AlreadyConfirmed(t *testing.T) {
	svc, pool := setup(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	w, _, _ := svc.CreateWithdrawal(context.Background(), service.CreateRequest{
		UserID: userID, Amount: decimal.RequireFromString("100"),
		Currency: "USDT", Destination: "0xABC", IdempotencyKey: "key-double-confirm",
	})
	_, _ = svc.ConfirmWithdrawal(context.Background(), w.ID)

	_, err := svc.ConfirmWithdrawal(context.Background(), w.ID)
	assert.ErrorIs(t, err, domain.ErrInvalidStatus)
}
