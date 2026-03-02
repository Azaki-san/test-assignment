# Сервис вывода средств

REST API для создания и подтверждения заявок на вывод USDT с гарантиями идемпотентности и защитой от двойного списания при конкурентных запросах.

## Быстрый старт

### Требования
- Docker и Docker Compose
- Go 1.22+ (для запуска тестов локально)

### Запуск через Docker Compose

```bash
docker compose up --build
```

Сервис запускается на `http://localhost:8080`.
Токен по умолчанию: `secret-token`

### Заполнение тестового баланса

```bash
docker compose exec postgres psql -U withdrawal -d withdrawal \
  -c "INSERT INTO balances (user_id, amount) VALUES ('550e8400-e29b-41d4-a716-446655440000', 10000)"
```

## API

Все эндпоинты требуют заголовок `Authorization: Bearer <AUTH_TOKEN>`.

### POST /v1/withdrawals — Создать вывод

**Тело запроса:**
```json
{
  "user_id": "550e8400-e29b-41d4-a716-446655440000",
  "amount": "100.50",
  "currency": "USDT",
  "destination": "0xАдресПолучателя",
  "idempotency_key": "уникальный-идентификатор-запроса"
}
```

**Коды ответа:**

| Код | Значение |
|-----|----------|
| 201 | Вывод создан, статус: `pending` |
| 200 | Повторный идемпотентный запрос — тот же payload, тот же результат |
| 400 | Некорректный ввод (сумма ≤ 0, отсутствуют поля, неподдерживаемая валюта) |
| 401 | Отсутствует или неверный Bearer-токен |
| 409 | Недостаточно средств |
| 422 | Один `idempotency_key` с разным payload — конфликт |

### GET /v1/withdrawals/{id} — Получить вывод

Возвращает объект вывода. `404`, если не найден.

### POST /v1/withdrawals/{id}/confirm — Подтвердить вывод

Переводит вывод из статуса `pending` в `confirmed`. Создаёт кредитовую запись в журнале.

| Код | Значение |
|-----|----------|
| 200 | Подтверждён |
| 400 | Вывод не в статусе `pending` |
| 404 | Не найден |

**Примеры:**
```bash
# Создать
curl -s -X POST http://localhost:8080/v1/withdrawals \
  -H "Authorization: Bearer secret-token" \
  -H "Content-Type: application/json" \
  -d '{"user_id":"550e8400-e29b-41d4-a716-446655440000","amount":"100","currency":"USDT","destination":"0xABC","idempotency_key":"req-001"}' | jq .

# Получить
curl -s http://localhost:8080/v1/withdrawals/<id> \
  -H "Authorization: Bearer secret-token" | jq .

# Подтвердить
curl -s -X POST http://localhost:8080/v1/withdrawals/<id>/confirm \
  -H "Authorization: Bearer secret-token" | jq .
```

## Запуск тестов

Тесты используют **testcontainers-go** для автоматического запуска реального контейнера PostgreSQL. Docker должен быть запущен.

```bash
go test ./... -timeout 180s -race
```

Ожидаемый вывод:
```
ok  withdrawal-service/internal/api        ~23s
ok  withdrawal-service/internal/repository ~11s
ok  withdrawal-service/internal/service    ~14s
```

### Покрытие тестами

| Тест | Тип | Что проверяет |
|------|-----|---------------|
| `TestCreateWithdrawal_Success` | интеграционный | Успешный путь, списание баланса, запись журнала |
| `TestCreateWithdrawal_InsufficientBalance` | интеграционный | 409, без побочных эффектов |
| `TestCreateWithdrawal_Idempotent` | интеграционный | Тот же ключ+payload → 200, одно списание |
| `TestCreateWithdrawal_IdempotencyConflict` | интеграционный | Тот же ключ, другой payload → 422 |
| `TestCreateWithdrawal_Concurrent` | интеграционный | 10 горутин, 1 успех, баланс корректен |
| `TestConfirmWithdrawal_Success` | интеграционный | pending→confirmed, дебет+кредит в журнале |
| `TestPostWithdrawals_*` | HTTP-интеграционный | Полный API-контракт через httptest |
| `TestAuthMiddleware_*` | юнит | Валидация авторизации |

## Переменные окружения

| Переменная | Обязательная | По умолчанию | Описание |
|------------|-------------|--------------|----------|
| `DATABASE_URL` | Да | — | Строка подключения к PostgreSQL |
| `AUTH_TOKEN` | Да | — | Bearer-токен для всех запросов к API |
| `PORT` | Нет | `8080` | Порт HTTP-сервера |

## Архитектура

```
cmd/server/main.go          — точка входа, сборка зависимостей, корректное завершение
internal/
  domain/                   — Withdrawal, LedgerEntry, Status, сентинель-ошибки
  api/                      — HTTP-обработчики, middleware авторизации и логирования
  service/                  — бизнес-логика (идемпотентность, блокировка баланса, журнал)
  repository/               — чистый SQL через pgx v5
migrations/
  001_schema.sql            — таблицы balances, withdrawals, ledger_entries
```

## Ключевые архитектурные решения

### 1. Конкурентность: `SELECT FOR UPDATE` (не мьютексы Go)

Для предотвращения двойного списания при конкурентных запросах:

```sql
BEGIN;
SELECT amount FROM balances WHERE user_id = $1 FOR UPDATE;  -- блокировка строки
-- проверяем amount >= запрошенной суммы
UPDATE balances SET amount = amount - $2 WHERE user_id = $1;
INSERT INTO withdrawals ...;
INSERT INTO ledger_entries ...;
COMMIT;
```

**Почему не `sync.Mutex`?** Мьютексы Go работают только в рамках одного процесса. При горизонтальном масштабировании (несколько инстансов, rolling restart) межпроцессной гарантии не будет — критические инварианты окажутся только в памяти процесса. Блокировка строк PostgreSQL сериализует конкурентные записи из всех инстансов.

**Защита на уровне БД:** Ограничение `CHECK (amount >= 0)` на таблице `balances` служит страховкой от ошибок в коде.

### 2. Идемпотентность: хэш + ограничение UNIQUE

Алгоритм:
1. Вычисляем `payload_hash = SHA-256(user_id | amount | currency | destination)`
2. Ищем существующую запись по `idempotency_key`:
   - **Не найдена** → создаём
   - **Найдена, хэш совпадает** → возвращаем кэшированный `response_body` (200)
   - **Найдена, хэш не совпадает** → 422 конфликт
3. `UNIQUE(idempotency_key)` на уровне БД обрабатывает гонку конкурентных запросов с одинаковым ключом: один побеждает в INSERT, второй получает нарушение уникальности → повторно читает → возвращает кэш

Полное тело ответа вычисляется заранее (до транзакции) и хранится в поле `response_body JSONB`, исключая лишний round-trip к БД.

### 3. Сумма как строка

`amount` передаётся в JSON как **строка** (`"100.50"`) во избежание потери точности при преобразовании JSON-числа в `float64`. Внутри используется `shopspring/decimal`. В PostgreSQL хранится как `NUMERIC(20,8)`.

### 4. Журнал операций

Каждое движение баланса создаёт запись аудита:
- **debit** — записывается внутри транзакции создания (атомарно со списанием баланса)
- **credit** — записывается при подтверждении (атомарно с изменением статуса)

### Сводка решений

| Решение | Выбрано | Альтернатива | Причина |
|---------|---------|-------------|---------|
| Блокировка | `SELECT FOR UPDATE` | Оптимистичная блокировка | Проще, не нужна логика повторов |
| Драйвер БД | pgx v5 (чистый SQL) | GORM / sqlx | Явный SQL, нативные типы PG, лучшая производительность |
| Тестовая БД | testcontainers | Mock / in-memory | Проверяет реальное поведение БД: транзакции, ограничения, FOR UPDATE |
| Тип суммы | `decimal.Decimal` | `float64` | Без потери точности для финансовых значений |
| Авторизация | Фиксированный Bearer-токен | JWT | Соответствует ТЗ; JWT добавляет сложность без пользы в данном объёме |
