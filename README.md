# go-llm-gateway

[![CI](https://github.com/shubhambakre/go-llm-gateway/actions/workflows/ci.yml/badge.svg)](https://github.com/shubhambakre/go-llm-gateway/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/go-1.22%2B-00ADD8?logo=go)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A production API gateway for LLM requests, written in Go. Drop it in front of any OpenAI-compatible endpoint to get rate limiting, cost tracking, structured logging, and automatic model failover — with zero external dependencies.

---

## What it does

```
Client Request
      │
      ▼
┌─────────────────────────────┐
│  Rate Limiter               │  token-bucket, per-IP
│  (middleware/ratelimit.go)  │  configurable RPS + burst
└─────────────┬───────────────┘
              │
              ▼
┌─────────────────────────────┐
│  Request Logger             │  structured JSON to stdout
│  (middleware/logging.go)    │  model, tokens, cost, latency
└─────────────┬───────────────┘
              │
              ▼
┌─────────────────────────────┐
│  Proxy                      │  rewrites model field
│  (proxy/proxy.go)           │  forwards to primary upstream
└─────────────┬───────────────┘
              │         │ 5xx / timeout
              │         ▼
              │  ┌──────────────────┐
              │  │  Fallback Model  │  automatic retry
              │  └──────────────────┘
              ▼
┌─────────────────────────────┐
│  Cost Tracker               │  atomic counters, running USD total
│  (tracking/cost.go)         │  exposed at GET /metrics
└─────────────────────────────┘
```

**Endpoints:**

| Method | Path | Description |
|--------|------|-------------|
| `POST` | `/v1/chat/completions` | OpenAI-compatible proxy (streaming SSE, cached, rate-limited) |
| `GET`  | `/health` | Health check |
| `GET`  | `/metrics` | Per-model token counts, estimated USD spend, and cache hit/miss stats |

---

## Design

**Zero external dependencies.** The entire gateway uses only Go's standard library — `net/http`, `log/slog`, `sync`, `encoding/json`. No framework, no vendor bloat. `go build` produces a single static binary.

**OpenAI-compatible.** The gateway speaks the OpenAI chat completions wire format and rewrites the `model` field before forwarding, so the caller never needs to know which backend is in use. Works with OpenAI, Azure OpenAI, Anthropic (via compatible proxy), local Ollama, and any other OpenAI-API-compatible provider.

**Token-bucket rate limiting.** Per-IP, refilled at a configurable rate with configurable burst. Returns `429 Too Many Requests` with a JSON error body on breach.

**Structured logging.** Every request is written as a JSON log line including model name, prompt tokens, completion tokens, estimated cost, status code, and end-to-end latency (ms). Pipe to any log aggregator.

**Primary/fallback routing.** When the primary upstream returns a 5xx or times out, the gateway automatically retries against a configured fallback model. Fallback is optional — if not configured, failures return `502 Bad Gateway`.

**Cost tracking.** Token counts from every response are accumulated atomically per model. `GET /metrics` returns running totals and estimated USD spend based on configured per-1K-token prices.

---

## Quick Start

```bash
git clone https://github.com/shubhambakre/go-llm-gateway.git
cd go-llm-gateway
cp .env.example .env   # fill in your API keys
go run main.go
```

Send a request:

```bash
curl http://localhost:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{"model":"gpt-4o","messages":[{"role":"user","content":"Hello"}]}'
```

Check cost and usage:

```bash
curl http://localhost:8080/metrics
# {
#   "models": [{"model":"gpt-4o","requests":12,"input_tokens":1840,
#               "output_tokens":610,"total_cost_usd":"0.018350"}],
#   "total_cost_usd": "0.018350"
# }
```

---

## Configuration

All config via environment variables (or `.env` file):

| Variable | Required | Default | Description |
|----------|----------|---------|-------------|
| `PRIMARY_MODEL` | ✅ | — | Model name sent to upstream |
| `PRIMARY_BASE_URL` | ✅ | — | Upstream base URL |
| `PRIMARY_API_KEY` | ✅ | — | API key for primary |
| `FALLBACK_MODEL` | — | — | Fallback model name |
| `FALLBACK_BASE_URL` | — | — | Fallback upstream URL |
| `FALLBACK_API_KEY` | — | — | API key for fallback |
| `PORT` | — | `8080` | Gateway listen port |
| `RATE_LIMIT_RPS` | — | `10` | Requests per second per IP |
| `RATE_LIMIT_BURST` | — | `20` | Burst capacity |
| `PRIMARY_COST_IN` | — | `0.005` | USD per 1K input tokens |
| `PRIMARY_COST_OUT` | — | `0.015` | USD per 1K output tokens |
| `LOG_LEVEL` | — | `info` | `debug`/`info`/`warn`/`error` |

---

## Project Structure

```
go-llm-gateway/
├── main.go                       # Server setup, routes, startup
├── go.mod
├── Makefile
├── .env.example
└── internal/
    ├── config/config.go          # Env-based config loading
    ├── middleware/
    │   ├── ratelimit.go          # Token-bucket rate limiter
    │   └── logging.go            # Structured request/response logger
    ├── proxy/proxy.go            # Upstream forwarding + fallback logic
    └── tracking/cost.go          # Atomic per-model usage and cost counters
```

---

## Build & Test

```bash
make build   # produces bin/gateway
make test    # go test ./... -race
make lint    # go vet ./...
```

---

*Stack: Go · net/http · log/slog · zero external dependencies*
