#!/bin/bash
# Turns on Redis's append-only file (synced every second) so a VM crash
# loses about one second of calls, follow-ups and saved positions, not
# everything since the last snapshot. Safe to run on every deploy.
#
#   sudo ./redis-persistence.sh          # turn it on and check it
#   ./redis-persistence.sh --check       # only report; exit 1 if it is off
#
# REDIS_HOST / REDIS_PORT pick another server; REDISCLI_AUTH is its password.
#
# It uses CONFIG SET on the running server, never an edit of redis.conf and
# a restart: Redis started with appendonly newly on reads the (missing)
# append-only file, not the snapshot, and would come up empty.
set -euo pipefail

cli() { redis-cli -h "${REDIS_HOST:-127.0.0.1}" -p "${REDIS_PORT:-6379}" "$@"; }
get() { cli CONFIG GET "$1" | tail -n 1; }
info() { cli INFO persistence | tr -d '\r' | sed -n "s/^$1://p"; }

report() {
  echo "  Redis: appendonly=$(get appendonly) appendfsync=$(get appendfsync) last_write=$(info aof_last_write_status)"
}

ok() {
  [ "$(get appendonly)" = yes ] && [ "$(get appendfsync)" != no ]
}

if [ "${1:-}" = "--check" ]; then
  report
  if ok; then exit 0; fi
  echo "  ⚠️  Redis persistence is weak: run deploy/backend/redis-persistence.sh" >&2
  exit 1
fi

[ "$(get appendfsync)" != no ] || cli CONFIG SET appendfsync everysec >/dev/null
[ "$(get appendonly)" = yes ] || cli CONFIG SET appendonly yes >/dev/null

# The first append-only file is written in the background.
for _ in $(seq 1 60); do
  if [ "$(info aof_rewrite_in_progress)" = 0 ] && [ "$(info aof_rewrite_scheduled)" = 0 ]; then break; fi
  sleep 1
done
if ! ok || [ "$(info aof_last_bgrewrite_status)" != ok ]; then
  report
  echo "  ❌ Redis append-only file is not on" >&2
  exit 1
fi

# Keep it after a Redis restart. Only once the file is complete.
if [ "$(cli CONFIG REWRITE 2>&1)" != OK ]; then
  report
  echo "  ❌ on now, but not saved to redis.conf: a Redis restart would turn it off" >&2
  exit 1
fi
report
