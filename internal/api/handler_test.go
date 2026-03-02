package api_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"withdrawal-service/internal/api"
	"withdrawal-service/internal/repository"
	"withdrawal-service/internal/service"
	"withdrawal-service/internal/testutil"
)

const testToken = "test-secret"

func setupRouter(t *testing.T) (http.Handler, *pgxpool.Pool) {
	t.Helper()
	pool := testutil.SetupTestDB(t)
	repo := repository.New(pool)
	svc := service.New(repo, pool, slog.Default())
	h := api.NewHandler(svc, slog.Default())

	r := chi.NewRouter()
	r.Use(api.LoggingMiddleware(slog.Default()))
	r.Use(api.AuthMiddleware(testToken))
	r.Post("/v1/withdrawals", h.CreateWithdrawal)
	r.Get("/v1/withdrawals/{id}", h.GetWithdrawal)
	r.Post("/v1/withdrawals/{id}/confirm", h.ConfirmWithdrawal)
	return r, pool
}

func authedPost(t *testing.T, router http.Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func authedGet(t *testing.T, router http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestPostWithdrawals_Success(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	body := fmt.Sprintf(`{"user_id":%q,"amount":"100","currency":"USDT","destination":"0xABC","idempotency_key":"k1"}`, userID)
	w := authedPost(t, r, "/v1/withdrawals", body)

	require.Equal(t, 201, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, "pending", resp["status"])
	assert.Equal(t, "100", resp["amount"])
}

func TestPostWithdrawals_InvalidAmount_Zero(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	body := fmt.Sprintf(`{"user_id":%q,"amount":"0","currency":"USDT","destination":"0xABC","idempotency_key":"k-zero"}`, userID)
	w := authedPost(t, r, "/v1/withdrawals", body)
	assert.Equal(t, 400, w.Code)
}

func TestPostWithdrawals_InvalidAmount_Negative(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	body := fmt.Sprintf(`{"user_id":%q,"amount":"-50","currency":"USDT","destination":"0xABC","idempotency_key":"k-neg"}`, userID)
	w := authedPost(t, r, "/v1/withdrawals", body)
	assert.Equal(t, 400, w.Code)
}

func TestPostWithdrawals_InsufficientBalance(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "10")

	body := fmt.Sprintf(`{"user_id":%q,"amount":"100","currency":"USDT","destination":"0xABC","idempotency_key":"k-insuf"}`, userID)
	w := authedPost(t, r, "/v1/withdrawals", body)
	assert.Equal(t, 409, w.Code)
}

func TestPostWithdrawals_Idempotent(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	body := fmt.Sprintf(`{"user_id":%q,"amount":"100","currency":"USDT","destination":"0xABC","idempotency_key":"k-idem"}`, userID)

	w1 := authedPost(t, r, "/v1/withdrawals", body)
	w2 := authedPost(t, r, "/v1/withdrawals", body)
	assert.Equal(t, 201, w1.Code)
	assert.Equal(t, 200, w2.Code)

	var r1, r2 map[string]any
	json.Unmarshal(w1.Body.Bytes(), &r1)
	json.Unmarshal(w2.Body.Bytes(), &r2)
	assert.Equal(t, r1["id"], r2["id"])
}

func TestPostWithdrawals_IdempotencyConflict(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	body1 := fmt.Sprintf(`{"user_id":%q,"amount":"100","currency":"USDT","destination":"0xABC","idempotency_key":"k-conf"}`, userID)
	body2 := fmt.Sprintf(`{"user_id":%q,"amount":"100","currency":"USDT","destination":"0xDEF","idempotency_key":"k-conf"}`, userID)

	w1 := authedPost(t, r, "/v1/withdrawals", body1)
	require.Equal(t, 201, w1.Code)

	w2 := authedPost(t, r, "/v1/withdrawals", body2)
	assert.Equal(t, 422, w2.Code)
}

func TestGetWithdrawal_Success(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	body := fmt.Sprintf(`{"user_id":%q,"amount":"50","currency":"USDT","destination":"0xABC","idempotency_key":"k-get"}`, userID)
	wCreate := authedPost(t, r, "/v1/withdrawals", body)
	require.Equal(t, 201, wCreate.Code)

	var created map[string]any
	json.Unmarshal(wCreate.Body.Bytes(), &created)
	id := created["id"].(string)

	wGet := authedGet(t, r, "/v1/withdrawals/"+id)
	assert.Equal(t, 200, wGet.Code)
}

func TestGetWithdrawal_NotFound(t *testing.T) {
	r, _ := setupRouter(t)
	w := authedGet(t, r, "/v1/withdrawals/"+uuid.New().String())
	assert.Equal(t, 404, w.Code)
}

func TestConfirmWithdrawal_Success(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	body := fmt.Sprintf(`{"user_id":%q,"amount":"100","currency":"USDT","destination":"0xABC","idempotency_key":"k-cfm"}`, userID)
	wCreate := authedPost(t, r, "/v1/withdrawals", body)
	require.Equal(t, 201, wCreate.Code)

	var created map[string]any
	json.Unmarshal(wCreate.Body.Bytes(), &created)
	id := created["id"].(string)

	wConfirm := authedPost(t, r, "/v1/withdrawals/"+id+"/confirm", "")
	require.Equal(t, 200, wConfirm.Code)

	var confirmed map[string]any
	json.Unmarshal(wConfirm.Body.Bytes(), &confirmed)
	assert.Equal(t, "confirmed", confirmed["status"])
}

func TestConfirmWithdrawal_AlreadyConfirmed(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	body := fmt.Sprintf(`{"user_id":%q,"amount":"100","currency":"USDT","destination":"0xABC","idempotency_key":"k-cfm2"}`, userID)
	wCreate := authedPost(t, r, "/v1/withdrawals", body)
	require.Equal(t, 201, wCreate.Code)

	var created map[string]any
	json.Unmarshal(wCreate.Body.Bytes(), &created)
	id := created["id"].(string)

	authedPost(t, r, "/v1/withdrawals/"+id+"/confirm", "")
	w2 := authedPost(t, r, "/v1/withdrawals/"+id+"/confirm", "")
	assert.Equal(t, 400, w2.Code)
}

func TestUnauthorized(t *testing.T) {
	r, _ := setupRouter(t)
	req := httptest.NewRequest("GET", "/v1/withdrawals/"+uuid.New().String(), nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, 401, w.Code)
}

func TestMissingRequiredFields(t *testing.T) {
	r, pool := setupRouter(t)
	userID := uuid.New()
	testutil.SeedBalance(t, pool, userID, "1000")

	// Missing idempotency_key
	body := fmt.Sprintf(`{"user_id":%q,"amount":"100","currency":"USDT","destination":"0xABC"}`, userID)
	w := authedPost(t, r, "/v1/withdrawals", body)
	assert.Equal(t, 400, w.Code)
}
