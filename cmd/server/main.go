package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"withdrawal-service/internal/api"
	"withdrawal-service/internal/repository"
	"withdrawal-service/internal/service"
	"withdrawal-service/migrations"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	// Конфигурация из переменных окружения
	dbURL := mustEnv("DATABASE_URL")
	authToken := mustEnv("AUTH_TOKEN")
	port := getEnv("PORT", "8080")

	// База данных
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		logger.Error("failed to connect to database", slog.String("error", err.Error()))
		os.Exit(1)
	}
	defer pool.Close()

	if err := pool.Ping(context.Background()); err != nil {
		logger.Error("database ping failed", slog.String("error", err.Error()))
		os.Exit(1)
	}
	logger.Info("connected to database")

	// Применяем миграции
	if _, err := pool.Exec(context.Background(), migrations.Schema); err != nil {
		logger.Error("failed to run migrations", slog.String("error", err.Error()))
		os.Exit(1)
	}
	logger.Info("migrations applied")

	// Сборка слоёв приложения
	repo := repository.New(pool)
	svc := service.New(repo, pool, logger)
	h := api.NewHandler(svc, logger)

	// Роутер
	r := chi.NewRouter()
	r.Use(api.LoggingMiddleware(logger))
	r.Use(api.AuthMiddleware(authToken))

	r.Post("/v1/withdrawals", h.CreateWithdrawal)
	r.Get("/v1/withdrawals/{id}", h.GetWithdrawal)
	r.Post("/v1/withdrawals/{id}/confirm", h.ConfirmWithdrawal)

	// HTTP-сервер с корректным завершением
	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      r,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		logger.Info("server starting", slog.String("port", port))
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("server error", slog.String("error", err.Error()))
			os.Exit(1)
		}
	}()

	<-quit
	logger.Info("shutting down")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		logger.Error("shutdown error", slog.String("error", err.Error()))
	}
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		slog.Error("required environment variable not set", slog.String("key", key))
		os.Exit(1)
	}
	return v
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
