#!/usr/bin/env python3
"""P3: run a command and time how long until a GET succeeds.

usage: first_get.py URL COMMAND [ARGUMENT ...]

The clock starts just before the command. The page is requested every 50 ms
until it answers with a 2xx status. The command may keep running (a server) or
end at once (docker compose up -d). Prints the seconds.
"""
import subprocess
import sys
import time
import urllib.error
import urllib.request

LIMIT = 300  # seconds


def main():
    if len(sys.argv) < 3:
        raise SystemExit(__doc__)
    url, command = sys.argv[1], sys.argv[2:]
    start = time.monotonic()
    subprocess.Popen(command, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    while (elapsed := time.monotonic() - start) < LIMIT:
        try:
            with urllib.request.urlopen(url, timeout=10):
                print(f"{time.monotonic() - start:.2f}")
                return
        except (urllib.error.URLError, OSError):
            time.sleep(0.05)
    raise SystemExit(f"no answer after {elapsed:.0f} seconds")


if __name__ == "__main__":
    main()
