#!/bin/bash
# ═══════════════════════════════════════════════════════
#  PRODUCTION runner — called by Air (.air.production.toml)
#  Services: mdengine, api_gateway, stratengine, analyst
#  Uses the real Angel One feed
# ═══════════════════════════════════════════════════════

# Load env vars from repo root: base .env first, then .env.prod overrides
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
if [ -f "$REPO_ROOT/.env" ]; then
  set -a
  source "$REPO_ROOT/.env"
  set +a
fi
if [ -f "$REPO_ROOT/.env.prod" ]; then
  set -a
  source "$REPO_ROOT/.env.prod"
  set +a
fi

trap 'kill $(jobs -p) 2>/dev/null; exit 0' SIGINT SIGTERM

echo "╔═══════════════════════════════════════════════════╗"
echo "║  PRODUCTION MODE                                  ║"
echo "║  Services: mdengine + api_gateway + stratengine   ║"
echo "║            + analyst + indengine + exitwatch      ║"
echo "║  Strategy: NIFTY50_SR (paper)                     ║"
echo "║  Data: Angel One Live Feed                        ║"
echo "╚═══════════════════════════════════════════════════╝"

./tmp/mdengine    2>&1 | sed 's/^/[mdengine]    /' &
./tmp/indengine   2>&1 | sed 's/^/[indengine]   /' &
./tmp/api_gateway  2>&1 | sed 's/^/[api_gateway]  /' &
./tmp/stratengine 2>&1 | sed 's/^/[stratengine] /' &
./tmp/analyst     2>&1 | sed 's/^/[analyst]     /' &
./tmp/exitwatch   2>&1 | sed 's/^/[exitwatch]   /' &
./tmp/archiver    2>&1 | sed 's/^/[archiver]    /' &
# Telegram group calls (TELEGRAM_SIGNAL): only once TG_API_ID is set and
# the session exists (go run ./cmd/tools/tglogin).
if [ -n "${TG_API_ID:-}" ]; then
  # llmreader: asks the LLM companies set up on the dashboard; tgsignal reads
  # by itself without it.
  ./tmp/llmreader 2>&1 | sed 's/^/[llmreader]   /' &
  ./tmp/tgsignal  2>&1 | sed 's/^/[tgsignal]    /' &
fi

wait
