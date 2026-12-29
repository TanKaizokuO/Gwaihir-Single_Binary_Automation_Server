#!/usr/bin/env bash
# Measures Huginn for Phase 0. See measure/README.md.
#
#   p0.sh up                                   start database and web process
#   p0.sh p1 threaded|master [idle minutes]    memory with 50 idle agents (default 10)
#   p0.sh p3 [runs]                            start to first successful GET / (default 3)
#   p0.sh p4 threaded|master [minutes] [scenario]   lateness of healthy agents (default 15)
#   p0.sh stop                                 stop the containers, keep everything
#   p0.sh remove                               delete the containers, network and volume
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
set -a
source "$here/images.env"
set +a
port=${P0_PORT:-3399}
url="http://127.0.0.1:$port/"
out="$here/out"
mkdir -p "$out"

compose() { docker compose -f "$here/compose.yml" --profile threaded --profile master "$@"; }
note() { echo "p0: $*" >&2; }

# curl itself tries again once a second.
wait_web() {
  curl -fsS -o /dev/null --retry 300 --retry-delay 1 --retry-all-errors --max-time 10 "$url" 2>/dev/null
}

runner_services() {
  case "$1" in
    threaded) echo threaded ;;
    master) echo scheduler master ;;
    *) note "the runner must be threaded or master"; return 2 ;;
  esac
}

# The container in which agents run, so the one that needs the test server.
job_container() { if [ "$1" = threaded ]; then echo gwaihir-p0-threaded; else echo gwaihir-p0-master; fi; }

stop_jobs() {
  docker rm -f gwaihir-p0-testserver >/dev/null 2>&1 || true
  compose stop threaded scheduler master >/dev/null 2>&1
}

load() {
  docker exec gwaihir-p0-web bash -c 'cd /app && bundle exec rails runner /compare/huginn/setup_agents.rb "$@"' - "$@"
}

# One line per process: container, pid, name, Pss and SwapPss in kB. Pss leaves
# out what the kernel has moved to swap, so both are needed. The exec is privileged
# because reading another user's smaps_rollup needs CAP_SYS_PTRACE.
pss() {
  local c
  for c in "$@"; do
    docker exec --privileged -u 0 -e C="$c" "$c" bash -c '
      for d in /proc/[0-9]*; do
        pid=${d#/proc/}
        [ "$pid" = $$ ] && continue
        mem= swap=
        while read -r key value _; do
          case "$key" in Pss:) mem=$value ;; SwapPss:) swap=$value ;; esac
        done 2>/dev/null <"$d/smaps_rollup"
        [ -n "$mem" ] && { read -r name <"$d/comm"; echo "$C $pid ${name// /_} $mem ${swap:-0}"; }
      done
      true' 2>/dev/null
  done
}

cmd=${1:-}
shift || true
case "$cmd" in
  up)
    compose up -d mysql web
    wait_web
    note "web is ready on $url"
    ;;

  p1)
    runner=${1:?threaded or master}
    minutes=${2:-10}
    services=$(runner_services "$runner")
    stop_jobs
    compose up -d mysql web
    wait_web
    load /compare/scenarios/p1-idle-50.json
    # Start every process fresh, so that the import leaves no trace in memory.
    compose restart mysql web >/dev/null 2>&1
    # shellcheck disable=SC2086
    compose up -d $services
    wait_web
    note "idle for $minutes minutes"
    sleep $((minutes * 60))
    containers="gwaihir-p0-mysql gwaihir-p0-web"
    for s in $services; do containers="$containers gwaihir-p0-$s"; done
    file="$out/p1-$runner-$(date -u +%Y%m%dT%H%M%SZ).txt"
    # shellcheck disable=SC2086
    pss $containers | tee "$file"
    summary=$(awk -v runner="$runner" -v minutes="$minutes" '
      { sum[$1] += $4; total += $4; swap += $5; n++ }
      END {
        if (!n) { print "no process could be read"; exit 1 }
        for (c in sum) printf "%-24s %8.1f MiB\n", c, sum[c] / 1024
        printf "P1 %s: %.1f MiB Pss (and %.1f MiB swapped out) over %d processes after %d idle minutes\n", runner, total / 1024, swap / 1024, n, minutes
      }' "$file")
    echo "$summary" | tee -a "$file"
    stop_jobs
    ;;

  p3)
    runs=${1:-3}
    stop_jobs
    compose up -d mysql web
    wait_web
    load /compare/scenarios/p1-idle-50.json 100000
    file="$out/p3-$(date -u +%Y%m%dT%H%M%SZ).txt"
    for run in $(seq "$runs"); do
      compose stop >/dev/null 2>&1
      seconds=$("$here/first_get.py" "$url" docker compose -f "$here/compose.yml" --profile threaded up -d)
      echo "P3 run $run: $seconds s from 'docker compose up' to a successful GET /" | tee -a "$file"
    done
    stop_jobs
    ;;

  p4)
    runner=${1:?threaded or master}
    minutes=${2:-15}
    scenario=${3:-p4-hanging}
    services=$(runner_services "$runner")
    (cd "$root/testserver" && CGO_ENABLED=0 go build -o testserver .)
    stop_jobs
    compose up -d mysql web
    wait_web
    load "/compare/scenarios/$scenario.json"
    name="$scenario-$runner-$(date -u +%Y%m%dT%H%M%SZ)"
    # shellcheck disable=SC2086
    compose up -d $services
    # The test server joins the network of the container that runs the jobs, so
    # both see the same loopback addresses. It is up long before Rails is.
    docker run -d --name gwaihir-p0-testserver --user "$(id -u):$(id -g)" \
      --network "container:$(job_container "$runner")" \
      -v "$root/testserver/testserver:/testserver:ro" -v "$out:/out" \
      "ghcr.io/huginn/huginn-single-process@$HUGINN_DIGEST" /testserver -log "/out/$name.jsonl" >/dev/null
    # Rails needs time to start, so count from the third whole minute after now.
    from=$((($(date +%s) / 60 + 3) * 60))
    to=$((from + minutes * 60))
    note "measuring $minutes minutes, until $(date -d "@$to" +%T)"
    sleep $((to - $(date +%s) + 1))
    "$here/lateness.py" "$out/$name.jsonl" --from "$from" --to "$to" | tee "$out/$name.txt"
    stop_jobs
    ;;

  stop)
    docker rm -f gwaihir-p0-testserver >/dev/null 2>&1 || true
    compose stop
    ;;

  remove)
    docker rm -f gwaihir-p0-testserver gwaihir-p0-golden >/dev/null 2>&1 || true
    compose down -v
    ;;

  *)
    sed -n '2,9p' "$0" | sed 's/^# \{0,1\}//'
    exit 2
    ;;
esac
