#!/usr/bin/env bash
# Measures Gwaihir with the scenarios and tools that p0.sh uses for Huginn.
#
#   gwaihir.sh p1 [idle minutes]           memory with 50 idle agents (default 10)
#   gwaihir.sh p3 [runs]                   start to first successful GET / with 100,000 events (default 3)
#   gwaihir.sh p4 [minutes] [scenario]     lateness of healthy agents (default 15)
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
out="$here/out"
mkdir -p "$out"
listen=127.0.0.1:3398
work=$(mktemp -d)
pids=()
finish() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
  wait 2>/dev/null || true
  rm -rf "$work"
}
trap finish EXIT

(cd "$root/.." && CGO_ENABLED=0 go build -trimpath -o "$work/gwaihir" ./spike/cmd/gwaihir-spike)
stamp=$(date -u +%Y%m%dT%H%M%SZ)
load() { "$work/gwaihir" import --data "$work/data" --start "$root/scenarios/$1.json" >&2; }

cmd=${1:-}
shift || true
case "$cmd" in
  p1)
    minutes=${1:-10}
    load p1-idle-50
    "$work/gwaihir" serve --data "$work/data" --listen "$listen" --allow-private >/dev/null 2>"$work/log" &
    pid=$!
    pids+=("$pid")
    sleep $((minutes * 60 + 2))
    awk -v minutes="$minutes" '
      $1 == "Pss:" { pss = $2 } $1 == "SwapPss:" { swap = $2 }
      END { printf "P1 gwaihir: %.1f MiB Pss (and %.1f MiB swapped out) in 1 process after %d idle minutes\n", pss / 1024, swap / 1024, minutes }
    ' "/proc/$pid/smaps_rollup" | tee "$out/p1-gwaihir-$stamp.txt"
    ;;

  p3)
    runs=${1:-3}
    load p1-idle-50
    # The same 100,000 events as setup_agents.rb stores for Huginn.
    python3 - "$work/data/gwaihir-spike.db" <<'PY'
import json, sqlite3, sys, time
db = sqlite3.connect(sys.argv[1])
agent, = db.execute("SELECT id FROM agents WHERE type LIKE '%WebsiteAgent' ORDER BY id LIMIT 1").fetchone()
now, second = time.time_ns(), 10**9
db.executemany("INSERT INTO events (agent_id, payload, hops, created_at, expires_at) VALUES (?, ?, 0, ?, ?)", (
    (agent, json.dumps({"served": str(n), "title": f"Stored event {n}", "text": "x" * 200}), now - n * second, now + 30 * 86400 * second)
    for n in range(1, 100_001)))
db.commit()
print("events:", db.execute("SELECT count(*) FROM events").fetchone()[0], file=sys.stderr)
PY
    for run in $(seq "$runs"); do
      seconds=$("$here/first_get.py" "http://$listen/" bash -c 'echo $$ >"$0/pid"; exec "$0/gwaihir" serve --data "$0/data" --listen "$1"' "$work" "$listen")
      echo "P3 gwaihir run $run: $seconds s from process start to a successful GET /" | tee -a "$out/p3-gwaihir-$stamp.txt"
      pid=$(cat "$work/pid")
      kill "$pid"
      tail --pid="$pid" -f /dev/null
    done
    ;;

  p4)
    minutes=${1:-15}
    scenario=${2:-p4-hanging}
    name="$scenario-gwaihir-$stamp"
    (cd "$root/testserver" && CGO_ENABLED=0 go build -o "$work/testserver" .)
    load "$scenario"
    "$work/testserver" -log "$out/$name.jsonl" 2>"$work/testserver.log" &
    pids+=("$!")
    "$work/gwaihir" serve --data "$work/data" --listen "$listen" --allow-private >/dev/null 2>"$work/log" &
    pids+=("$!")
    from=$((($(date +%s) / 60 + 2) * 60))
    to=$((from + minutes * 60))
    sleep $((to - $(date +%s) + 1))
    "$here/lateness.py" "$out/$name.jsonl" --from "$from" --to "$to" | tee "$out/$name.txt"
    ;;

  *)
    sed -n '2,6p' "$0" | sed 's/^# \{0,1\}//'
    exit 2
    ;;
esac
