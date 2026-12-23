// Package config loads gateway configuration from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// ModelConfig holds upstream settings for a single LLM model.
type ModelConfig struct {
	Name        string
	BaseURL     string
	APIKey      string
	CostPer1KIn  float64 // USD per 1K input tokens
	CostPer1KOut float64 // USD per 1K output tokens
}

// Config is the top-level gateway configuration.
type Config struct {
	// Server
	Port            string
	ReadTimeout     time.Duration
	WriteTimeout    time.Duration

	// Primary model + optional fallback
	Primary  ModelConfig
	Fallback *ModelConfig // nil = no fallback

	// Rate limiting (token bucket)
	RateLimitRPS    int // requests per second
	RateLimitBurst  int // burst capacity
	UpstreamTimeout time.Duration

	// Logging
	LogLevel string // "debug" | "info" | "warn" | "error"
	LogFile  string // "" = stdout
}

// Load reads configuration from environment variables.
//
// Required:
//
//	PRIMARY_MODEL          e.g. gpt-4o
//	PRIMARY_BASE_URL       e.g. https://api.openai.com/v1
//	PRIMARY_API_KEY        your API key
//
// Optional:
//
//	FALLBACK_MODEL / FALLBACK_BASE_URL / FALLBACK_API_KEY
//	PORT                   (default 8080)
//	RATE_LIMIT_RPS         (default 10)
//	RATE_LIMIT_BURST       (default 20)
//	PRIMARY_COST_IN        USD per 1K input tokens  (default 0.005)
//	PRIMARY_COST_OUT       USD per 1K output tokens (default 0.015)
//	LOG_LEVEL              (default info)
func Load() (*Config, error) {
	primaryName := os.Getenv("PRIMARY_MODEL")
	primaryURL := os.Getenv("PRIMARY_BASE_URL")
	primaryKey := os.Getenv("PRIMARY_API_KEY")

	if primaryName == "" || primaryURL == "" || primaryKey == "" {
		return nil, fmt.Errorf(
			"missing required env vars: PRIMARY_MODEL, PRIMARY_BASE_URL, PRIMARY_API_KEY",
		)
	}

	cfg := &Config{
		Port:            getEnv("PORT", "8080"),
		ReadTimeout:     30 * time.Second,
		WriteTimeout:    120 * time.Second,
		RateLimitRPS:    getEnvInt("RATE_LIMIT_RPS", 10),
		RateLimitBurst:  getEnvInt("RATE_LIMIT_BURST", 20),
		UpstreamTimeout: time.Duration(getEnvInt("UPSTREAM_TIMEOUT_MS", 30000)) * time.Millisecond,
		LogLevel:        strings.ToLower(getEnv("LOG_LEVEL", "info")),
		LogFile:        os.Getenv("LOG_FILE"),
		Primary: ModelConfig{
			Name:         primaryName,
			BaseURL:      strings.TrimRight(primaryURL, "/"),
			APIKey:       primaryKey,
			CostPer1KIn:  getEnvFloat("PRIMARY_COST_IN", 0.005),
			CostPer1KOut: getEnvFloat("PRIMARY_COST_OUT", 0.015),
		},
	}

	// Optional fallback model
	fbName := os.Getenv("FALLBACK_MODEL")
	fbURL := os.Getenv("FALLBACK_BASE_URL")
	fbKey := os.Getenv("FALLBACK_API_KEY")
	if fbName != "" && fbURL != "" && fbKey != "" {
		cfg.Fallback = &ModelConfig{
			Name:         fbName,
			BaseURL:      strings.TrimRight(fbURL, "/"),
			APIKey:       fbKey,
			CostPer1KIn:  getEnvFloat("FALLBACK_COST_IN", 0.001),
			CostPer1KOut: getEnvFloat("FALLBACK_COST_OUT", 0.002),
		}
	}

	return cfg, nil
}

func getEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getEnvInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func getEnvFloat(key string, def float64) float64 {
	if v := os.Getenv(key); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return def
}
