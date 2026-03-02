package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Status — статус жизненного цикла заявки на вывод.
type Status string

const (
	StatusPending   Status = "pending"
	StatusConfirmed Status = "confirmed"
	StatusFailed    Status = "failed"
)

// Withdrawal — основная доменная сущность.
type Withdrawal struct {
	ID             uuid.UUID
	UserID         uuid.UUID
	Amount         decimal.Decimal
	Currency       string
	Destination    string
	Status         Status
	IdempotencyKey string
	PayloadHash    string
	ResponseBody   []byte // кешированный JSON-ответ для идемпотентных повторов
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// LedgerEntry — запись изменения баланса для аудита.
type LedgerEntry struct {
	ID           uuid.UUID
	WithdrawalID uuid.UUID
	UserID       uuid.UUID
	Amount       decimal.Decimal
	Type         string // "debit" (дебет) или "credit" (кредит)
	CreatedAt    time.Time
}

// Сентинель-ошибки.
var (
	ErrNotFound            = errors.New("not found")
	ErrInsufficientFunds   = errors.New("insufficient funds")
	ErrIdempotencyConflict = errors.New("idempotency key conflict: payload mismatch")
	ErrInvalidStatus       = errors.New("invalid status transition")
)
