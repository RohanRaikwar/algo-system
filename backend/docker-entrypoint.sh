#!/usr/bin/env bash
# Starts all backend services (tgsignal only with TG_API_ID). If any one exits, stop the rest and
# exit non-zero so the platform restarts the container.
set -uo pipefail
cd /app

# Railway injects PORT for the public service; the gateway must listen on it.
if [ -n "${PORT:-}" ]; then
  export GATEWAY_ADDR=":${PORT}"
fi
export GATEWAY_ADDR="${GATEWAY_ADDR:-:9090}"
# mdengine's metrics default is :9090, which collides with the gateway.
export METRICS_ADDR="${METRICS_ADDR:-:9091}"

pids=()
start() {
  echo "[entrypoint] starting $1"
  "/app/bin/$1" &
  pids+=("$!")
}

shutdown() {
  echo "[entrypoint] stopping services"
  kill -TERM "${pids[@]}" 2>/dev/null
  wait
}
trap 'shutdown; exit 0' TERM INT

# A fresh volume (new Railway account, lost disk) is refilled from MEGA
# before anything opens the databases. No-op when local data exists;
# never blocks startup for long or on failure.
timeout 300 /app/bin/archiver -restore || echo "[entrypoint] restore did not finish; continuing"
# Fill missing 1m index candles (BACKFILL_DAYS, every UNDERLYINGS index)
# from Angel before stratengine warms up; never blocks startup for long.
timeout 180 /app/bin/backfill || echo "[entrypoint] backfill did not finish; continuing"

start mdengine
sleep 2
start indengine
start stratengine
start analyst
# exitwatch: shadow-only exit advice (WATCH_* signals); never places orders.
start exitwatch
# archiver: after the close, uploads finished days to MEGA and prunes
# local SQLite (ARCHIVE_ENABLED=true). Never exits on its own errors.
start archiver
start api_gateway
# tgsignal: Telegram group calls (TELEGRAM_SIGNAL, paper unless named in
# STRAT_LIVE_STRATEGIES). Only with TG_API_ID. It runs in its own retry
# loop, so a cancelled Telegram session or a bad LLM key never takes the
# trading services down through wait -n. The session is seeded from
# TG_SESSION_B64 on a fresh volume (/app/data/tg.session) and reused after.
# llmreader owns the LLM keys and queue. tgsignal reads by itself while it is
# down, so it runs in the same kind of retry loop.
run_retrying() {
  echo "[entrypoint] starting $1 (retry loop)"
  (
    trap 'kill -TERM "$child" 2>/dev/null; wait "$child"; exit 0' TERM INT
    # Restart fast (2s), doubling to 60s while it keeps failing, so one
    # crash costs seconds of signals, not a minute; a run of 5+ minutes
    # resets the delay.
    delay=2
    while true; do
      started=$(date +%s)
      "/app/bin/$1" &
      child=$!
      wait "$child"
      code=$?
      if [ $(( $(date +%s) - started )) -ge 300 ]; then delay=2; fi
      echo "[entrypoint] $1 exited with code ${code}; retrying in ${delay}s"
      sleep "$delay" &
      wait $!
      delay=$(( delay * 2 )); if [ "$delay" -gt 60 ]; then delay=60; fi
    done
  ) &
  pids+=("$!")
}

if [ -n "${TG_API_ID:-}" ]; then
  run_retrying llmreader
  run_retrying tgsignal
else
  echo "[entrypoint] TG_API_ID not set; tgsignal not started"
fi

wait -n
code=$?
echo "[entrypoint] a service exited with code ${code}; shutting down"
shutdown
exit "${code:-1}"
