# Gwaihir

**A self-hosted automation server in one file: it watches things for you and acts when they change.**

> [!WARNING]
> **Early work, no release yet.** Version 1 is written and is still being tried out. Do not rely on it for anything that matters.

Gwaihir is a Go port of the core of [Huginn](https://github.com/huginn/huginn). You connect small steps, called agents, into a chain. One watches a page or a feed, the next filters what it finds, and the last one sends you an email or a phone alert.

An example, job alerts:

1. **Watch** company career pages every hour.
2. **Filter** for new posts that mention the right skills.
3. **Score** each one with an optional AI step, which can use a model on your own machine.
4. **Send** the good ones.

## Why

Huginn is mature and does far more, but it needs a web process, a worker process, and a MySQL or PostgreSQL database. Gwaihir aims for:

- one program and one data folder, with no other service to run
- import of Huginn scenario files, with a clear report of what will and will not work
- one stuck agent never holding up the others
- very fast pages, and one screen that says why an automation did not run

Not every Huginn agent is planned. In a sample of 65 public scenarios, the ten ported agents in version 1 would fully run 27.

## Status

| Phase | What | State |
|---|---|---|
| 0 | Test against Huginn: compatibility, stuck agents, memory | Compatibility and stuck agents measured; memory still to be repeated |
| 1 | The engine | Written and tested; runs a tech news digest on a real laptop |
| 2 | The AI step | Written, tested with a fake server and tried with one small local model |
| 3 | The web pages and commands | Written; pages checked in a browser at phone and desktop widths, light and dark |
| 4 | The remaining agents | Written; the news digest reads real feeds and has sent a real email through Gmail |
| 5 | First release | Guides and build scripts written, nothing released |

The full plan, with its evidence, limits and stop rules, is in [SPEC.md](SPEC.md).

## Try it from source

With Go 1.26.12 or newer:

```sh
make build
./bin/gwaihir serve --data ./data
```

Open the setup link it prints. The guides are in [docs](docs): start with [installing](docs/install.md) or [moving from Huginn](docs/moving-from-huginn.md).

## Licence

[AGPL-3.0](LICENSE). Gwaihir is based on Huginn's source code, which is under the MIT licence; see [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). It is an independent project, not connected to Huginn or its authors.
