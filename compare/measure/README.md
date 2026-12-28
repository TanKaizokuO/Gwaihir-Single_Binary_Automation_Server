# Measuring Huginn

`p0.sh` sets up Huginn in Docker and takes the P1, P3 and P4 figures of `SPEC.md` section 8. Results go to `measure/out/`, which is not committed.

```sh
measure/p0.sh p1 threaded        # also: p1 master
measure/p0.sh p3                 # three starts
measure/p0.sh p4 threaded        # also: p4 master
measure/p0.sh p4 threaded 15 p4-healthy-only   # control without hanging agents
measure/p0.sh stop
```

Every command starts what it needs and stops the job runners at the end. Take the figures on a quiet machine, three times each. `p1` with its default waits 10 minutes and `p4` measures for 15, so run them in the background.

## The set-up

`compose.yml` uses the services and commands of Huginn's own single-process compose file, with the images pinned in `images.env`.

| Runner | Processes | Why |
|---|---|---|
| `threaded` | web, `bin/threaded.rb`, MySQL | Huginn's default |
| `master` | web, `bin/agent_runner.rb`, `delayed_job_master`, MySQL | Opt-in, with separate worker processes and the watchdog. Two workers, as in Huginn's `Procfile`; set `DELAYED_JOB_WORKERS` to change it |

All other Huginn settings keep their defaults.

## What each figure means

- **P1** loads `p1-idle-50.json`, restarts every process, waits, then adds up `Pss` from `/proc/PID/smaps_rollup` over all processes in the web, job and database containers. The files are read from inside the containers.
- **P3** stores 100,000 events, stops all containers, and measures from `docker compose up` to the first successful `GET /`. It asks every 50 ms. The containers exist already, and the operating system may still have files cached.
- **P4** loads `p4-hanging.json`: 20 agents that fetch addresses which never answer (127.0.0.2 to 127.0.0.21) and 10 healthy ones, all `every_1m`. The test server shares the network of the container that runs the jobs. `lateness.py` reads its log.

The delay in P4 is the time from a whole minute to the arrival of the agent's next request. It includes the time Huginn's worker waits between two looks at its queue (10 seconds by default), so the control run shows the delay without any hanging agent.

## For Gwaihir

`gwaihir.sh` runs the same scenarios and tools on the Phase 0 spike, without Docker:

```sh
measure/gwaihir.sh p1            # memory after 10 idle minutes
measure/gwaihir.sh p3            # three starts with 100,000 stored events
measure/gwaihir.sh p4            # 15 minutes with 20 hanging agents
measure/gwaihir.sh p4 15 p4-healthy-only
```
