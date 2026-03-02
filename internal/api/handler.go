package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"withdrawal-service/internal/domain"
	"withdrawal-service/internal/service"
)

// Handler содержит HTTP-обработчики для эндпоинтов вывода средств.
type Handler struct {
	svc    *service.WithdrawalService
	logger *slog.Logger
}

// NewHandler создаёт Handler.
func NewHandler(svc *service.WithdrawalService, logger *slog.Logger) *Handler {
	return &Handler{svc: svc, logger: logger}
}

type createRequest struct {
	UserID         string `json:"user_id"`
	Amount         string `json:"amount"`
	Currency       string `json:"currency"`
	Destination    string `json:"destination"`
	IdempotencyKey string `json:"idempotency_key"`
}

// CreateWithdrawal обрабатывает POST /v1/withdrawals
func (h *Handler) CreateWithdrawal(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.UserID == "" || req.Currency == "" || req.Destination == "" || req.IdempotencyKey == "" {
		writeError(w, http.StatusBadRequest, "user_id, currency, destination, and idempotency_key are required")
		return
	}

	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		writeError(w, http.StatusBadRequest, "user_id must be a valid UUID")
		return
	}

	amount, err := decimal.NewFromString(req.Amount)
	if err != nil || amount.LessThanOrEqual(decimal.Zero) {
		writeError(w, http.StatusBadRequest, "amount must be a positive number")
		return
	}

	if req.Currency != "USDT" {
		writeError(w, http.StatusBadRequest, "only USDT currency is supported")
		return
	}

	withdrawal, isNew, err := h.svc.CreateWithdrawal(r.Context(), service.CreateRequest{
		UserID:         userID,
		Amount:         amount,
		Currency:       req.Currency,
		Destination:    req.Destination,
		IdempotencyKey: req.IdempotencyKey,
	})
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInsufficientFunds):
			writeError(w, http.StatusConflict, "insufficient balance")
		case errors.Is(err, domain.ErrIdempotencyConflict):
			writeError(w, http.StatusUnprocessableEntity, "idempotency key reused with different payload")
		case errors.Is(err, domain.ErrNotFound):
			writeError(w, http.StatusConflict, "user balance not found")
		default:
			h.logger.ErrorContext(r.Context(), "create withdrawal failed", slog.String("error", err.Error()))
			writeError(w, http.StatusInternalServerError, "internal server error")
		}
		return
	}

	if isNew {
		writeJSON(w, http.StatusCreated, service.ToResponse(withdrawal))
	} else {
		// Возвращаем кэшированный ответ
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write(withdrawal.ResponseBody)
	}
}

// GetWithdrawal обрабатывает GET /v1/withdrawals/{id}
func (h *Handler) GetWithdrawal(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid withdrawal id")
		return
	}

	withdrawal, err := h.svc.GetWithdrawal(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, "withdrawal not found")
			return
		}
		h.logger.ErrorContext(r.Context(), "get withdrawal failed", slog.String("error", err.Error()))
		writeError(w, http.StatusInternalServerError, "internal server error")
		return
	}

	writeJSON(w, http.StatusOK, service.ToResponse(withdrawal))
}

// ConfirmWithdrawal обрабатывает POST /v1/withdrawals/{id}/confirm
func (h *Handler) ConfirmWithdrawal(w http.ResponseWriter, r *http.Request) {
	idStr := chi.URLParam(r, "id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid withdrawal id")
		return
	}

	withdrawal, err := h.svc.ConfirmWithdrawal(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrNotFound):
			writeError(w, http.StatusNotFound, "withdrawal not found")
		case errors.Is(err, domain.ErrInvalidStatus):
			writeError(w, http.StatusBadRequest, "withdrawal is not in pending state")
		default:
			h.logger.ErrorContext(r.Context(), "confirm withdrawal failed", slog.String("error", err.Error()))
			writeError(w, http.StatusInternalServerError, "internal server error")
		}
		return
	}

	writeJSON(w, http.StatusOK, service.ToResponse(withdrawal))
}
