#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
mkdir -p bin

echo "==> Building static binary (stripped)"
CGO_ENABLED=0 go build -ldflags="-s -w" -o bin/gateway .
ls -lh bin/gateway

echo "==> Running race-checked unit & failover tests + loopback latency bench"
go test -race -count=1 -v ./...
