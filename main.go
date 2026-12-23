// go-llm-gateway: a production API gateway for LLM requests.
//
// Provides token-bucket rate limiting, per-model cost tracking,
// structured JSON logging, and primary/fallback model routing —
// all behind an OpenAI-compatible /v1/chat/completions endpoint.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"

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

	// ── Rate limiter ──────────────────────────────────────────────────────────
	rateLimiter := middleware.NewRateLimiter(cfg.RateLimitRPS, cfg.RateLimitBurst)

	// ── Proxy ─────────────────────────────────────────────────────────────────
	llmProxy := proxy.NewWithTimeout(cfg.Primary, cfg.Fallback, tracker, cfg.UpstreamTimeout)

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
		json.NewEncoder(w).Encode(map[string]string{"status": "ok", "gateway": "go-llm-gateway"})
	})

	// Cost and usage summary
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(tracker.Summary())
	})

	// ── Server ────────────────────────────────────────────────────────────────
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

	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("server error: %v", err)
	}
}
