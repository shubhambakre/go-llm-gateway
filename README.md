# go-llm-gateway

[![CI](https://github.com/shubhambakre/go-llm-gateway/actions/workflows/ci.yml/badge.svg)](https://github.com/shubhambakre/go-llm-gateway/actions/workflows/ci.yml)
[![Go Version](https://img.shields.io/badge/go-1.22%2B-00ADD8?logo=go)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Zero-dependency Go reverse proxy for OpenAI-compatible LLM requests: per-IP token-bucket rate limiting, in-memory response caching, SSE streaming passthrough, atomic USD cost ledger, structured JSON logging, graceful shutdown, and single-hop primary → fallback failover.

Part of the [Production LLM Stack case study](https://shubhambakre.com/case-studies/production-llm-stack.html#gateway) · Design record: [docs/ADR-001.md](docs/ADR-001.md).

---

## The Problem

Calling LLM providers directly from product services scatters API keys across repos, hides real-time token spend across models, and turns transient upstream 503 or timeout spikes into user-facing outages. `go-llm-gateway` centralizes those failure boundaries in one small, auditable static binary using Go's standard library only.

---

## Architecture & Failure-Path Diagram

```mermaid
flowchart LR
    C[Client / Agent] -->|POST /v1/chat/completions| RL[Token-Bucket Rate Limiter<br/>middleware/ratelimit.go]
    RL -->|bucket exhausted| E429[429 Too Many Requests]
    RL -->|allowed| LOG[Structured JSON Logger<br/>middleware/logging.go]
    LOG --> PX[Proxy · Cache + SSE<br/>proxy/proxy.go]
    PX -->|non-stream HIT| CH[In-Memory Cache<br/>X-Cache: HIT]
    PX -->|MISS or stream| P[Primary Upstream<br/>UPSTREAM_TIMEOUT_MS]
    P -->|2xx / 4xx| CT[Atomic Cost Tracker<br/>tracking/cost.go]
    P -->|5xx / timeout| FB[Single-Hop Fallback Upstream<br/>X-Gateway-Failover: true]
    FB -->|2xx / 4xx| CT
    FB -->|5xx / timeout| E502[502 Bad Gateway<br/>safe JSON error]
    CT --> M[GET /metrics<br/>usage + cache stats]
```

**Endpoints:**

| Method | Path | Purpose |
| :--- | :--- | :--- |
| `POST` | `/v1/chat/completions` | OpenAI-compatible proxy (SSE streaming, cached, rate-limited, failover-enabled) |
| `GET` | `/health` | Liveness check |
| `GET` | `/metrics` | Per-model token/USD spend and cache hit/miss stats |

---

## 2-Minute Quickstart

```bash
git clone https://github.com/shubhambakre/go-llm-gateway.git
cd go-llm-gateway
cp .env.example .env   # set PRIMARY_MODEL, PRIMARY_BASE_URL, PRIMARY_API_KEY

# Run race-checked unit, cache, SSE, failover & loopback latency benchmark (no API keys needed)
go vet ./...
go test -race -count=1 -v ./...
./scripts/bench.sh

# Or run the server locally
go run main.go
curl -s http://localhost:8080/health
curl -s http://localhost:8080/metrics
```

---

## Benchmarks & Failure-Mode Table

*Measured locally via `./scripts/bench.sh` (Go 1.22+, `-race` enabled, mock `httptest` upstreams — zero external API keys required).*

| Metric / Failure Case | Scenario | Measured Local Result | Status |
| :--- | :--- | :--- | :---: |
| **Static binary footprint** | `CGO_ENABLED=0 go build -ldflags="-s -w"` (0 external deps) | **~6.5 MB** stripped static binary | Pass |
| **Proxy loopback overhead** | `n=200` requests against local mock upstream (`-race` on) | **<1 ms p99** (`<2.5ms` budget) | Pass |
| **Upstream 503 failover** | Primary returns `503`, fallback serves `200` (`X-Gateway-Failover: true`) | **100% failover**, switchover `<200ms` | Pass |
| **Upstream timeout failover** | Primary hangs past `60ms` `UPSTREAM_TIMEOUT_MS` | **100% failover** to fallback, single hop only | Pass |
| **SSE streaming + cache bypass** | `stream: true` request through proxy | **`X-Cache: BYPASS`**, chunks flushed live | Pass |
| **Unary response cache** | Repeated identical non-stream prompt | **`MISS → HIT`**, upstream hit count stays `1` | Pass |
| **Dual upstream failure** | Primary fails with quotes in model ID, no fallback | Valid JSON **`502 Bad Gateway`** | Pass |
| **Rate-limit burst breach** | 3 immediate calls on `rps=2, burst=2`, plus 2nd IP | **`[200, 200, 429]`**, 2nd IP **`200`** | Pass |
| **Concurrent cost accounting** | 100 goroutines recording token usage simultaneously | **`$0.200000` exact**, zero `-race` warnings | Pass |

---

## Production Guardrails Checklist

- [x] **Secrets hygiene:** `.env` gitignored; `.env.example` documents required vars; caller `Authorization` stripped before forwarding upstream.
- [x] **Timeouts & retry bounds:** Explicit server timeouts, graceful `SIGTERM` drain, configurable `UPSTREAM_TIMEOUT_MS`, max 1 fallback hop.
- [x] **Safe error encoding:** `json.Encoder` serializes all error bodies (prevents malformed JSON on special characters).
- [x] **Header hygiene:** Skips duplicate `Content-Type`/`Content-Length`/`Host` on outbound requests and `Content-Length` on rewritten/cached responses.
- [x] **Graceful degradation:** Optional fallback upstream sets `X-Gateway-Upstream` and `X-Gateway-Failover` headers; streaming sets `X-Cache: BYPASS`.

See [docs/ADR-001.md](docs/ADR-001.md) for trade-offs, known limitations (IP map eviction, Prometheus format), and 10x scale evolution.
