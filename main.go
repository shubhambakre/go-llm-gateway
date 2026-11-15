// go-llm-gateway: a production API gateway for LLM requests.
//
// Provides token-bucket rate limiting, per-model cost tracking,
// fast in-memory response caching, real-time SSE streaming passthrough,
// structured JSON logging, and primary/fallback model routing —
// all behind an OpenAI-compatible /v1/chat/completions endpoint.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/shubhambakre/go-llm-gateway/internal/cache"
	"github.com/shubhambakre/go-llm-gateway/internal/config"
	"github.com/shubhambakre/go-llm-gateway/internal/middleware"
	"github.com/shubhambakre/go-llm-gateway/internal/proxy"
	"github.com/shubhambakre/go-llm-gateway/internal/tracking"
)

func main() {
	// ── Config ────────────────────────────────────────────────────────────────
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config error: %v", err)
	}

	// ── Logger ────────────────────────────────────────────────────────────────
	logLevel := slog.LevelInfo
	switch cfg.LogLevel {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel})))

	// ── Cost tracker ─────────────────────────────────────────────────────────
	tracker := tracking.NewTracker()
	tracker.Register(cfg.Primary.Name, cfg.Primary.CostPer1KIn, cfg.Primary.CostPer1KOut)
	if cfg.Fallback != nil {
		tracker.Register(cfg.Fallback.Name, cfg.Fallback.CostPer1KIn, cfg.Fallback.CostPer1KOut)
	}

	// ── Response Cache ────────────────────────────────────────────────────────
	respCache := cache.New(5 * time.Minute)

	// ── Rate limiter ──────────────────────────────────────────────────────────
	rateLimiter := middleware.NewRateLimiter(cfg.RateLimitRPS, cfg.RateLimitBurst)

	// ── Proxy ─────────────────────────────────────────────────────────────────
	llmProxy := proxy.New(cfg.Primary, cfg.Fallback, tracker, respCache)

	// ── Routes ────────────────────────────────────────────────────────────────
	mux := http.NewServeMux()

	// OpenAI-compatible chat completions endpoint
	mux.Handle("POST /v1/chat/completions",
		rateLimiter.RateLimit(
			middleware.RequestLogger(llmProxy),
		),
	)

	// Health check
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status":  "ok",
			"gateway": "go-llm-gateway",
		})
	})

	// Cost, usage, and cache metrics
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"usage": tracker.Summary(),
			"cache": respCache.Stats(),
		})
	})

	// ── Server & Graceful Shutdown ───────────────────────────────────────────
	addr := fmt.Sprintf(":%s", cfg.Port)
	srv := &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	slog.Info("go-llm-gateway starting",
		"addr", addr,
		"primary_model", cfg.Primary.Name,
		"fallback_model", func() string {
			if cfg.Fallback != nil {
				return cfg.Fallback.Name
			}
			return "none"
		}(),
		"rate_limit_rps", cfg.RateLimitRPS,
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("server listener error", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	slog.Info("shutdown signal received, draining active connections...")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("server forced to shutdown", "error", err)
	}

	slog.Info("server exited cleanly")
}
