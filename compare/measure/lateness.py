#!/usr/bin/env python3
"""P4: how late did the healthy every_1m agents start?

Reads the test server's request log. Works for Huginn and for Gwaihir, as long
as each healthy agent asks for /healthy/<n>.

An every_1m agent is due at each whole minute. For each agent and each due
minute in the window, the delay is the time from that minute to the agent's
next request. If no request follows before the window closes, the delay is
only known to be at least the time that was left.
"""
import argparse
import json
import math
import statistics


def percentile(values, p):
    ordered = sorted(values)
    return ordered[max(0, math.ceil(p / 100 * len(ordered)) - 1)]


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("log")
    parser.add_argument("--from", dest="start", type=float, required=True, help="Unix time, a whole minute")
    parser.add_argument("--to", dest="end", type=float, required=True, help="Unix time")
    parser.add_argument("--agents", type=int, default=10)
    parser.add_argument("--limit", type=float, default=5.0, help="allowed delay in seconds")
    args = parser.parse_args()

    requests, hangs, waits = {}, 0, []
    with open(args.log, encoding="utf-8") as lines:
        for line in lines:
            entry = json.loads(line)
            if not args.start <= entry["unix"] < args.end:
                continue
            if entry["kind"] == "healthy":
                requests.setdefault(entry["id"], []).append(entry["unix"])
            elif entry["kind"] == "hang":
                hangs += 1
            elif entry["kind"] == "hang_end":
                waits.append(entry["seconds"])

    due = [args.start + 60 * n for n in range(int((args.end - args.start) // 60))]
    delays, open_ended, own_minute = [], 0, 0
    for agent in map(str, range(1, args.agents + 1)):
        times = sorted(requests.get(agent, []))
        for minute in due:
            following = next((t for t in times if t >= minute), None)
            if following is None:
                open_ended += 1
                delays.append(args.end - minute)
            else:
                own_minute += following < minute + 60
                delays.append(following - minute)

    planned = len(delays)
    if not planned:
        raise SystemExit("the window is shorter than one minute")
    in_time = planned - sum(delay > args.limit for delay in delays)
    print(f"planned starts          {planned}")
    print(f"requests that arrived   {sum(map(len, requests.values()))}, from {len(requests)} of {args.agents} agents")
    print(f"started within {args.limit:g} s      {in_time} ({100 * in_time / planned:.1f}%)")
    print(f"started in own minute   {own_minute} ({100 * own_minute / planned:.1f}%)")
    print(f"delay median/p95/max    {statistics.median(delays):.2f} / {percentile(delays, 95):.2f} / {max(delays):.2f} s")
    if open_ended:
        print(f"  {open_ended} planned starts never happened before the test ended; their delays are lower limits")
    held = f", each held for a median of {statistics.median(waits):.1f} s" if waits else ""
    print(f"hanging requests        {hangs}{held}")
    print(f"P4 {'PASS' if in_time == planned else 'FAIL'}: every healthy agent at most {args.limit:g} s late")


if __name__ == "__main__":
    main()
