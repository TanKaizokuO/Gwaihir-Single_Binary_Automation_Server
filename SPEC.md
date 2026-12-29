# Gwaihir: specification

Status: draft for Phase 0. Written 2026-12-28. The owner's decisions are in section 13. "Upstream" means Huginn, <https://github.com/huginn/huginn>, read at commit `9f08167`.

Every claim about a benefit carries one of these labels:

- **[measured]**: we ran it or counted it; the method is given.
- **[upstream docs]**: Huginn's own docs, code or published images say so.
- **[expected]**: we think so, but nobody has tested it. Not a fact.

## 1. Summary

Gwaihir is a self-hosted automation server. It watches web pages, feeds and webhooks, turns what it finds into events, passes the events through filters and formatters, and sends the result by email, HTTP or a feed. It is a Go port of the core of Huginn and can import Huginn scenario files. It adds one thing Huginn does not have built in the same way: an optional AI step that can use a model running on the same machine.

It is for one person, or one household, who runs small automations on a cheap server, a NAS or a Raspberry Pi and does not want to look after Ruby, MySQL or PostgreSQL, and several processes.

The gain we are after: **one file to install, one folder to back up, and an answer to "why did my automation not run?" on one screen.** The install gain is close to certain. Isolation of hanging agents is expected and must be proven in Phase 0 before anything else is built. Lower memory use is expected too; Phase 0 measures it.

## 2. Why port

### Evidence for

| # | Point | Label |
|---|---|---|
| E1 | Huginn needs MySQL or PostgreSQL, a web process and a job process. The compose file for the smaller image runs three containers. | [upstream docs] |
| E2 | Huginn's docs ask for at least 0.5 GB RAM plus 0.5 GB swap, recommend 2 GB, and add about 300 MB per extra worker. | [upstream docs] |
| E3 | Compressed amd64 image sizes: all-in-one `huginn/huginn` 1,141 MB (includes MySQL); `huginn-single-process` 565 MB (database not included). arm64 is about the same. | [measured] from registry manifests, 2026-12-28 |
| E4 | A throwaway Go program linking the main candidate libraries built to a static 21.7 MB stripped binary with `CGO_ENABLED=0`. It is not Gwaihir: no UI, no login, no real agents. | [measured] |
| E5 | The same source cross-compiled to linux/arm64, linux/arm, windows/amd64, darwin/arm64 and freebsd/amd64 (20.5 to 22.0 MB). Those were built, not run. | [measured] |
| E6 | That program was ready in 19 ms and used 15.9 MB RSS at start. With 200 simulated agents (fetch a local page, parse 45 KB of HTML, write 10 events each, 16 at a time) peak RSS was 40.3 MB. | [measured], one run on a 16-thread laptop |
| E7 | Huginn "does not run on Windows". A Go binary can. | [upstream docs] / [expected] |
| E8 | Each Huginn worker runs one check at a time, so a slow agent delays the others on that worker. | [upstream docs]; size of the delay not measured |
| E9 | Huginn stores credentials as plain text in its database, and leaves outbound requests unrestricted unless a proxy is set up. Its SECURITY.md is open about this trust model. | [upstream docs] |
| E10 | An upstream dry run skips database writes, but Post and Email agents still really send. | [upstream docs], read from the code |

### Evidence against, or weaker than it looks

- **We have not measured Huginn's RAM, CPU or startup time.** E2 is advice in its docs, not a measurement. Any "uses N times less memory" claim is off limits until Phase 0 has a number.
- **Issue #3525, "Agents get stuck and block the queue", is not proof of a current fault.** It is still open, but the reports came from an old image (Ruby 2.5). Since then Huginn added network timeouts (#3745), a worker mode with separate processes (#3744), a watchdog that kills stalled workers (#3755) and removal of duplicate queued checks (#3715, #3767). The new worker mode and watchdog are opt-in; the default setup still uses the threaded runner. The issue shows no re-test on a current release.
- **The memory leak reports in #978 date from 2015** and Ruby 2.x. Do not use them.
- **"Huginn does not run on a Pi" is out of date.** Its images have been multi-arch (amd64 and arm64) since March 2026.
- **Huginn already starts with one Docker command.** For someone who has Docker, the install gain is smaller.
- **Huginn is improving fast**: 317 commits between 2026-09-01 and 2026-12-28, against 27 in the six months to 2026-03-01 [measured, GitHub API]. Its images were made smaller two days before this was written (#3891).
- **"A single Go binary" alone does not guarantee users.** `m9m`, a Go rewrite of n8n with that pitch, has 35 stars.

So the case rests on install, backup, clarity when things fail, and safer defaults. Speed is a bonus.

## 3. Goals and non-goals

### Goals for v1

1. One static binary and one data folder. No other service needed.
2. Import a Huginn scenario file, say exactly what will and will not work, and lose nothing on re-export.
3. One slow or broken agent never stops the others, within the limits in section 7.
4. For any agent, one screen shows the last runs, what each fetched, what it emitted, and the error in plain words.
5. Safe defaults: local-only listening, private networks blocked, credentials encrypted, dry runs that never send.

### Non-goals for v1

- All of Huginn's 74 agent files. v1 has ten of them, plus one new AI agent.
- Several users, public scenario sharing, or user roles.
- Running user code: no JavaScript agent and no shell agent.
- Reading a Huginn database directly. Import is by scenario file, so old events and agent memory do not move.
- Clustering, MySQL or PostgreSQL support, or a drag-and-drop flow editor (the diagram is read-only).

## 4. Alternatives

Stars and dates from the GitHub API on 2026-12-28.

| Project | What it offers | Why someone would still want Gwaihir |
|---|---|---|
| Huginn (50,935 stars, MIT, Ruby) | The original: 74 agent files, active, documented | Lighter install, no database server, clearer failures |
| changedetection.io (36,718, Apache-2.0, Python) | Very good at the most common job: tell me when a page changes | Gwaihir chains steps: combine, filter, reformat, post, publish a feed |
| n8n (215,834, Sustainable Use Licence, Node) | Large visual workflow tool with many integrations | Licence is not open source; no Huginn import that we know of |
| Node-RED (24,042, Apache-2.0, Node) | Mature flow editor, strong for home and IoT | Different model: flows wired by hand in an editor, no Huginn import that we know of |
| Beehive (6,476, AGPL-3.0, Go) | A Go agent system in the same spirit | Last commit 2021; a code search for "huginn" in it finds nothing, so it has no Huginn import |
| m9m (35, MIT, Go) | n8n workflows in one Go binary | Imports n8n files, not Huginn files |
| alrik11es/muninn (13, PHP) | An earlier Huginn port in PHP | Last push January 2023 |

We found no Go port of Huginn and no other importer of its scenario files, but only did one web search plus GitHub searches, so treat that as "none found".

**What would make this project pointless:**

1. Huginn ships SQLite support and a small single-container image, with the watchdog on by default.
2. Phase 0 shows that Huginn's scenarios cannot be reproduced closely enough to trust.
3. The people who would use it only watch pages. They should use changedetection.io.
4. The owner has no real automations to run on it. Without daily use, quality will drift.

## 5. Compatibility with upstream

### Which agents, and why

We counted agents in public scenario files found by GitHub code search: 65 unique scenarios from 20 repositories, 451 agents [measured]. The sample is small, old and skewed (two repositories supply 25 of the 65), so it is a guide, not a survey.

| v1 agent | Uses in sample (of 451) | Role |
|---|---|---|
| WebsiteAgent | 104 | Scrape HTML, XML, JSON or text |
| RssAgent | 79 | Read feeds |
| EmailAgent | 44 | Send now |
| EventFormattingAgent | 38 | Reshape events |
| TriggerAgent | 29 | Pass events that match rules |
| DataOutputAgent | 23 | Publish events as RSS or JSON |
| PostAgent | 22 | Call an HTTP API |
| EmailDigestAgent | 17 | Send a daily summary |
| WebhookAgent | 5 | Let other systems push events in |
| DeDuplicationAgent | not counted separately | Drop events already seen, for example one job posted on several sites |

The first eight are the eight most used. WebhookAgent ranks lower, but without it nothing outside can push events in. **Honest limit:** the first nine cover 80% of agents (361 of 451) but let only 24 of 65 scenarios run complete, because one missing agent is enough to break a scenario. With DeDuplicationAgent it is **27 of 65 (42%)**.

Huginn's default scenario has seven agents. Six are in v1. The seventh, WeatherAgent, needs an API key from Pirate Weather and is imported as a placeholder.

### In v1

- **Scenario files, schema version 1**: import and export, matched by `guid`. Agent `type`, `name`, `disabled`, `options`, `schedule`, `keep_events_for`, `propagate_immediately`, links and control links all survive a round trip. Unknown fields are kept too.
- **Unsupported agent types** become *placeholders*: visible, inert, original JSON kept, exported unchanged.
- **Schedules**: every value upstream allows (`every_1m` to `every_7d`, `midnight` to `11pm`, `never`), at the same clock times (`every_1d` is midnight, `every_7d` is Monday midnight, `every_5h` is 00:00, 05:00 and so on).
- **Liquid**: standard filters and tags, plus Huginn's own (`credential`, `line_break`, `uuidv4`, `regex_replace` blocks, `to_xpath`, `uri_expand`, `as_object`, `hmac_sha256`, `group_by` and the rest of `liquid_interpolatable.rb`).
- **JSONPath**: RFC 9535, upstream's default since September 2026. On import, simple old-style paths are rewritten: `a.b` to `$.a.b`, `$.[0]` to `$[0]`, `[(@.length-1)]` to `[-1]`. This matters: 66 of 89 paths in the sample are not valid RFC 9535 [measured]. What cannot be rewritten safely is listed for the user to fix, never guessed.
- **WebsiteAgent**: `css`, `xpath` with `value`, `path`, `regexp` with `index`; `repeat`, `hidden`, `raw`, `single_array`; modes `on_change`, `merge`, `all`; `template`, `url_from_event`, `data_from_event`; `_response_`.

### New in Gwaihir: the AI step (`LlmAgent`)

Not a Huginn agent. It takes an event, asks a language model about it, and emits the event with the answer added. Uses: score a job post against a profile, or summarise the day's news.

- Works with any OpenAI-compatible chat endpoint, so a local model server is enough. There is no default endpoint and no bundled key.
- Options: `base_url`, `model`, `credential`, `prompt` (Liquid), `output_schema` (the JSON fields expected back), `mode` (`each` event, or `batch` for one answer over many) and `max_tokens`.
- The answer must be valid JSON that fits `output_schema`. If not, one retry, then the run fails with the raw answer in the log. A bad answer is never passed on as if it were good.
- It is an ordinary agent: the same time limit, retries and dry run. A dry run shows the finished prompt and does not call the model unless the user asks.
- Export to a scenario file works, but Huginn does not know this type. The export screen says so.

### Different on purpose

| Upstream | Gwaihir | Why |
|---|---|---|
| New events reach receivers on a one-minute scan unless `propagate_immediately` is set | Always straight after the event is saved | Faster and simpler; the flag is kept for export |
| Default time zone is US Pacific | The server's own zone, shown in the UI | Scenario files carry no zone, so the import page says which one applies |
| Dry run really sends mail and POSTs | Dry run shows what it *would* send | Safer |
| Any address can be fetched | Private and local addresses blocked unless allowed | Section 11 |
| A post that the other server refuses counts as sent | HTTP 400 and above fails the run, which is tried again, unless the agent turns the answer into an event | A phone alert would get lost without a word |
| Requests name Huginn as their user agent | They name Gwaihir | Sites should know who asks |

### Known differences we must handle

- **HTML parsing.** Go's own HTML5 parser repairs broken pages differently from libxml2, which Huginn uses, and inserts `<tbody>` into tables [measured]. We use `helium`, a Go port of libxml2's parser. On the comparison cases, including the broken pages, its results match Huginn's [measured].
- **XML namespaces.** Upstream strips namespaces when an extractor uses XPath, unless `use_namespaces` is set. The Go library does not (`//thumb` misses `media:thumb` [measured]), so we need a strip step.
- **CSS.** jQuery-style selectors such as `li:first` and `li:gt(0)` are rejected by the Go library [measured]. Report them on import.
- **Regular expressions.** Ruby's `\h`, `\K`, `\p{Alpha}` and `\g<n>` are rejected by the Go library [measured]. Translate `\h`; report the rest. In Ruby `^` and `$` always match at line ends and `m` means "dot matches newline".
- **Liquid.** The chosen library treats an empty string as false in `{% if %}`; Ruby treats it as true. It also prints hashes in sorted key order [both measured on the Go side]. Huginn on MySQL does not use insertion order either: MySQL's `JSON` columns sort object keys by length, then by bytes, and turn whole numbers above 64 bits into floats [measured in Phase 0 on MySQL 8.4.13; Huginn on PostgreSQL is untested]. The first can change what an automation does, so Phase 0 must either correct it in our wrapper or make the import report flag it.

### Later

ManualEvent, Scheduler and Commander (with working control links), Weather, JavaScript in a sandbox, DigestAgent, ChangeDetector, JsonParse. Order to be set by what real imports ask for.

### Never

Reading or sharing Huginn's database; Ruby agent gems; the old JSONPath dialect as a full second engine; a ShellCommandAgent that is on by default (if it ever comes, only behind an explicit server flag).

## 6. Behaviour

### Commands

| Command | Does | Errors |
|---|---|---|
| `gwaihir serve [--data DIR] [--listen ADDR]` | Runs the server. Defaults: `./data`, `127.0.0.1:3000` | Exit 1 if the folder is in use by another process, not writable, or from a newer version |
| `gwaihir import FILE [--check] [--start]` | Imports a scenario with its agents disabled; `--start` turns them on. `--check` prints the report and changes nothing | Exit 2 if the file is not a scenario; exit 3 from `--check` if some agents would not work |
| `gwaihir export SCENARIO [-o FILE]` | Writes scenario JSON | Exit 2 if not found |
| `gwaihir run AGENT --dry [--event FILE]` | One dry run; prints events, log and what would be sent | Exit 1 if the run failed |
| `gwaihir backup FILE` | Consistent copy of the database while the server runs. Does **not** include the key file, and says so | Exit 1 if the file exists |
| `gwaihir reset-password` | Sets a new admin password from a prompt | |
| `gwaihir version` | Version, commit, Go version | |

Exit code 0 is success. Messages go to stderr, data to stdout. `import`, `export` and `run` work whether or not the server is running: if it is, they talk to it over a socket in the data folder; if not, they open the database. Only `serve` makes a data folder; the other commands stop if there is none (`import` alone also starts a database in an existing, empty folder).

Settings come from flags, then `GWAIHIR_*` environment variables, then the Settings screen, in that order.

### Screens

1. **First start.** With no admin yet, the server prints a one-time setup link to the terminal. Without that token nobody can create the admin account, even on an open network.
2. **Home.** A headline says how things are. Below it, a map of all agents: an icon for each type, links as thick as the events they carried in 24 hours, a broken line where the source fails, a dotted one where an end is off, and an eagle on the link of the latest event. Then the latest events, what needs attention (failing agents, agents that found nothing for unusually long, placeholders, missing credentials) and what runs next. The map holds at most 18 agents, whole chains, failing ones first; the rest are on the diagram page. On a phone the map is a list of chains. Without agents, Home leads to import and to the first agent.
3. **Agents.** Name, type, state in words ("Working", "Failing since 09:00", "Disabled", "Not supported"), last run, next run, events in the last 24 hours, and a strip of its runs in that time: a bar for each half hour, up for new events, low for a run without one, below the line for a failure. Grouped by scenario; an agent in several stands under the first and names the others. Filter by name, scenario and state.
4. **Agent page.** What feeds the agent and what it feeds, its last run in words and its runs of the last 24 hours. Tabs: Runs, Events, Options, Links. Each run shows start, duration, trigger, HTTP status, matches per extractor, events created and the error with a suggested fix. Buttons: Run now, Dry run, Disable, Duplicate, Clear memory.
5. **Edit agent.** A form for common options and a JSON view of all of them. **Dry run sits beside the form**: fetch once, change a selector, see the new result without fetching again. Unsaved edits are not lost if validation fails.
6. **Events.** Newest first, by day, payload as a readable tree, the whole payload as a file, "re-emit", and a trail of which event led to which.
7. **Scenarios.** A card for each with a small flow of its agents, their states and the last run. The page of a scenario has export, enable or disable all, its agents on a map and the same strips as the agents list. The diagram shows all agents on one map, each chain on its own part. A colour chosen for a scenario shows as a dot before its name; Huginn's default blue counts as not chosen.
8. **Credentials.** Names and where each is used. Values can be replaced but are never shown again.
9. **Settings.** Mail server with a "send test" button, time zone, allowed private addresses, retention, backup.

**Look.** The mountains of the name, seen from the side in the head of a page and from above as the contour lines of the map. Home has the scene in full, other pages a slim strip. Colours, type and shared parts are in one stylesheet, with a light and a dark value for each colour.

All screens work by keyboard, at phone width, in light and dark, and without outside fonts or scripts. The main actions work without JavaScript.

**Speed comes before decoration.** Go renders finished HTML with `html/template`. Two places get a small TypeScript module, loaded only on that page: the side-by-side dry run and the flow diagram. There is no front-end framework and no client-side router. One stylesheet, system fonts, files served compressed with long cache times. Targets P7 to P9 in section 8 are the budget; a change that breaks one is a bug.

### Import, step by step

1. Upload a file, paste text, or give a URL (5 MB and 10 seconds at most, as upstream).
2. **Report before any change.** For each agent: *Works*, *Changed* (old and new value shown, for instance a rewritten JSONPath), *Needs you* (missing credential, selector we cannot run) or *Not supported* (placeholder). Totals first, for example "7 agents: 5 work, 1 changed, 1 not supported".
3. If an agent with the same `guid` exists, show a field-by-field difference and let the user pick a side. The report names every link the import will add, also one between agents that stay as they are.
4. Imported agents start **disabled** unless the user ticks "start now", because they may send mail or call APIs.
5. Webhook and feed addresses contain an agent number, so they change on import. The result page lists the new ones.

### Rules every agent follows

- **At most one run at a time per agent.** A scheduled check that comes due while the agent is running is skipped and noted once, not queued up.
- **Time limit** 120 seconds per run (upstream's default job limit is 2 minutes), 10 seconds to connect.
- **A failed run saves nothing but its error.** Events, memory and position are saved together or not at all.
- **Retries.** A failed scheduled check waits for its next time. A failed receive is retried after 30 seconds, 2 minutes and 10 minutes. Later events for that agent wait meanwhile, so order is kept; other agents are not affected. Then the run is marked failed, keeps its event list for a Retry button, and the agent moves on.
- **Sending is "at least once".** If the server dies after a mail left but before the run was saved, the retry sends it again. Email and Post agents therefore handle one event per run, so at most one item per agent repeats.
- **After downtime**, a missed schedule runs once, not once per missed slot.
- **New links** only pass events created after the link was made, as upstream.
- **Loops** of agents are allowed, but an event more than 50 steps from its origin is stopped with an error that names the loop.

### Edge cases to get right

| Case | Result |
|---|---|
| Selectors return different counts (3 titles, 2 links) | Run fails: "title matched 3, url matched 2"; no events |
| Selector matches nothing | Run succeeds with 0 events and a warning; Home shows it if it keeps happening |
| HTTP 404, 429, 500 | Only 2xx and `http_success_codes` count as success. `Retry-After` is honoured |
| Page larger than 10 MB after unzipping | Stops reading; error states the limit |
| Wrong or missing charset | Header, then meta tag, then guess; `force_encoding` wins |
| Credential named in options is missing | Run fails before any request; error names the credential |
| Template error | Run fails; error gives the option name and position |
| Disk full | Runs stop, server stays up, Home says why |
| Clock changes for daylight saving | A daily time that does not exist runs at the next valid minute; one that occurs twice runs once |
| Webhook with a wrong secret, unknown agent or disabled agent | The same 404 for all three |

## 7. Architecture

One process. Packages under `internal/`:

| Package | Job |
|---|---|
| `store` | SQLite access, migrations, all SQL. Nothing else writes SQL |
| `agent` | The `Agent` interface, registry, shared option parsing |
| `agents/*` | One package per agent type |
| `engine` | Scheduler, run queue, run lifecycle, propagation, retention |
| `liquid` | Wrapper around the template library plus Huginn's filters and tags |
| `extract` | CSS, XPath, JSONPath and regex over fetched documents |
| `fetch` | The only outbound HTTP client: limits, address checks, redirects |
| `scenario` | Import, report, difference, export |
| `secret` | Credential encryption and password hashing |
| `web` | Screens, webhooks, feeds, sessions |
| `app` | Joins the parts: settings, the screens' backend, the server, the control socket of the commands |

### Data flow

```
clock ----> scheduler --\                              /--> events + memory + position
webhook ---------------- > runs table -> worker pool -> one transaction
event saved -> receivers /   (durable)   (Agent.Run)   \--> run record; then wake receivers
```

### Key types

```go
type Agent interface {
    Validate(opts Options) []Problem              // called on save and on import
    Run(ctx context.Context, in Input) (Output, error)
}

type Input struct {
    Trigger Trigger           // Check, Receive or Web
    Events  []Event           // for Receive
    Request *WebRequest       // for Web
    Options Options           // raw; agents render them per event through Env
    Memory  json.RawMessage
    Env     Env               // Fetch, Render, Credential, Send, Log, Now
}

type Output struct {
    Events   []NewEvent
    Memory   json.RawMessage  // nil means unchanged
    Touch    []EventID        // extend expiry (on_change found the same content)
    Response *WebResponse
}
```

Agents never touch the database or the network directly; they only return an `Output` and use `Env`. That is what makes dry runs safe: a dry run passes an `Env` whose `Send` records instead of sending, and drops the `Output`. `Fetch` with GET or HEAD is real in a dry run; any other method is recorded.

### Storage

Tables: `agents`, `links`, `control_links`, `scenarios`, `scenario_agents`, `events`, `runs`, `run_logs`, `credentials`, `settings`, `sessions`. An agent keeps `position`, the last event id it handled. `position` moves in the same transaction that saves the run's output, or when a run is given up after its last retry. Options and payloads are stored as the original JSON text, so key order and number spelling survive. Migrations are numbered SQL files built into the binary. Before an upgrade the database is copied, one copy per version upgraded from. Foreign keys are off while a migration runs and are checked before it commits.

**Decision: pure-Go SQLite (`modernc.org/sqlite`), not the cgo driver (`mattn/go-sqlite3`).** With `CGO_ENABLED=0` one machine builds static binaries for every target with no C compiler, which E5 shows works. The cgo driver would need a C toolchain per target and extra care to link statically. The price is slower queries in general [expected]. It is fast enough here: 5,000 one-row commits took 295 ms [measured]. WAL mode, one writer connection, several readers.

### Concurrency

- One scheduler goroutine finds due agents and inserts a `runs` row. A unique index allows one waiting check per agent.
- A pool of 64 runs at once, and at most 4 at once per remote host. Waiting on the network is cheap in Go, so the pool is large. HTML parsing is limited to the number of CPUs.
- Every run has a context deadline. Code that ignores its context is a bug and is tested for.
- A panic in an agent is caught, recorded as a failed run with its stack, and does not stop the server.
- **Limit of the isolation:** if more than 64 agents hang at the same moment, the rest wait up to the time limit.
- On start, runs marked "running" are left over from a crash and are treated as failed, so receives are retried.
- On shutdown: stop starting runs, wait up to 20 seconds, cancel the rest.

### Libraries

Versions and licences checked on 2026-12-28. Use Go 1.26.12 or later: `go-mail` 0.8.2 needs 1.26.10, and 1.26.12 fixes known vulnerabilities in the standard library.

| Library | Version | Licence | Reason |
|---|---|---|---|
| modernc.org/sqlite | v1.64.0 | BSD-3-Clause | Database without cgo. Keep `modernc.org/libc` at the version its `go.mod` names |
| github.com/Notifuse/liquidgo/v5 | v5.14.8 | MIT | Liquid port that follows Shopify 5.14, with output limits and cancellation. See below |
| github.com/lestrrat-go/helium | v0.12.0 | MIT | HTML parsed as libxml2 does it, see section 5. CSS selectors are translated to XPath by our own code, as Nokogiri does |
| github.com/antchfx/xpath | v1.4.1 | MIT | XPath. Every XPath in the sample compiled [measured] |
| github.com/theory/jsonpath | v0.20.0 | MIT | RFC 9535 |
| github.com/dlclark/regexp2/v2 | v2.18.0 | MIT | Look-behind and other syntax Go's `regexp` lacks; has a match timeout |
| github.com/mmcdole/gofeed | v1.7.0 | MIT | RSS, Atom and JSON feeds |
| github.com/microcosm-cc/bluemonday | v1.0.27 | BSD-3-Clause | Cleans feed HTML. Last release July 2024, so watch it |
| github.com/wneessen/go-mail | v0.8.2 | MIT | SMTP with TLS and MIME |
| golang.org/x/crypto, x/net | v0.62.0, v0.65.0 | BSD-3-Clause | Argon2id, XChaCha20-Poly1305, HTML parser, charsets |
| github.com/evanw/esbuild | v0.28.2 | MIT | Bundles the TypeScript modules from a Go tool at build time, so no Node is needed to build. Not linked into the server. It does not check types; pick a type checker for CI in Phase 3 |

The standard library covers routing, templates (`html/template`), logging (`log/slog`), feed output and cross-site request checks (`http.CrossOriginProtection`). Schedules are a fixed list, so v1 needs no cron library.

**Why liquidgo.** `osteele/liquid` v1.9.2 failed our probe: `2.5 | divided_by: 2` gave 1 instead of 1.25, hashes printed as Go maps, and several tags and filters were missing [measured]. liquidgo gave the Shopify result for those and stopped a 100-million-step loop at its size limit [measured, 16 templates]. The risk: one contributor, 19 stars, started November 2025. Keep it behind `internal/liquid` and be ready to vendor a fork. `tobi/liquid-go` scores well in liquidgo's own comparison but declares no licence, so we cannot use it. Huginn's `regex_replace` block with its `{% with %}` part looks possible from liquidgo's source (its `case` tag works the same way) but is untested.

**For a later JavaScript agent**, prefer `fastschema/qjs` (v0.0.9, MIT, QuickJS in WebAssembly, no cgo) over `goja`: it documents memory and time limits, while `goja` documents no memory limit. Switch off qjs's default file access.

## 8. Performance targets

These are **targets, not results**. Same machine, same work, three runs, report the median and the spread.

| # | Target | How to measure Gwaihir | How to measure Huginn |
|---|---|---|---|
| P1 | Idle memory with 50 agents: 60 MB or less, and at most 25% of Huginn's | Sum of `Pss` in `/proc/PID/smaps_rollup` after 10 idle minutes | Same sum over every process of web, worker **and** database |
| P2 | Peak memory with 200 agents on `every_1m`: 150 MB or less | Sample P1's figure each second for 15 minutes | Same |
| P3 | Start to first successful `GET /`: 1 second or less, with 100,000 events stored | Loop `curl` from process start | `docker compose up` on an already set-up database until `GET /` succeeds |
| P4 | With 20 agents hanging, 10 healthy `every_1m` agents start at most 5 seconds late | A test server on 20 loopback addresses accepts and never answers; compare planned and real run times | Same scenario on the threaded runner **and** on `delayed_job_master` |
| P5 | Webhook to a finished PostAgent call: under 1 second at the 95th percentile | 1,000 webhooks at 10 per second; compare timestamps at both ends | Same, with `propagate_immediately` on |
| P6 | Release binary: 40 MB or less, static | `ls -l`, and `file` says "statically linked" | Image size, stated as a different kind of thing |
| P7 | Any page with 100,000 events stored: HTML ready in 10 ms or less at the 95th percentile | 1,000 requests per page on loopback; server timing header | Same pages, same method |
| P8 | JavaScript per page: 30 KB or less compressed; most pages none | Build step fails above the limit | Browser network panel |
| P9 | Largest contentful paint: 300 ms or less on loopback with 4x CPU slowdown | Lighthouse or a browser trace, 5 runs | Same |

Huginn's version, image digest and settings go in the report. Use its documented settings and do not cripple it. If Huginn does well on something, the report says so.

## 9. Testing

1. **Comparison with upstream.** A small Ruby script, run inside a Huginn checkout or container, feeds inputs to real Huginn code and writes the results as JSON. Those files are committed and Go tests compare against them, so normal test runs need no Ruby. Each file records the upstream commit. Sets:
   - Liquid: every custom filter, tag and block, and the standard filters seen in the sample (`date`, `split`, `default`, `replace`, `strip`, `round` and others), including unknown filters and wrong types.
   - WebsiteAgent: HTML (tables without `tbody`, broken markup, other charsets), XML with namespaces, JSON and text.
   - RssAgent: Huginn's feed fixtures in `spec/data_fixtures`.
   - TriggerAgent rules, EventFormattingAgent modes, DataOutputAgent feeds, and next-run times for every schedule.
   - A difference is allowed only if it is on a list with a reason. The list is published in the docs.
2. **Round trip.** Import then export each test scenario; only `exported_at` may differ. Include placeholders.
3. **Standard suites.** The JSONPath compliance suite and `golden-liquid` (MIT), with known failures listed.
4. **Crash tests.** Kill the process at random points under load; no event may be lost or saved twice.
5. **Hang tests.** Servers that never answer, answer one byte a second, or send endless data.
6. **Security tests.** Section 11, one test per row. Fuzz the importer, the webhook and the extractors.
7. **Screens.** Browser tests for the main paths: set up, import, fix an agent, dry run, see an error.
8. **Every change**: `go vet`, `go test -race ./...`, `govulncheck`, and builds for all release targets. Run the binary, not only build it, on linux/amd64, linux/arm64 and windows/amd64.

Do not commit scenarios found on GitHub; many have no licence. Write our own that use the same features.

## 10. Phases

### Phase 0: prove the gain (throwaway code allowed)

Build: a spike with WebsiteAgent, TriggerAgent, PostAgent, SQLite, the scheduler and the worker pool. No UI. Read real scenario files. Write the comparison script and measure Huginn for the first time.

Deliverable: a results page with P1, P3 and P4 for Gwaihir and Huginn, and the comparison pass rate.

**Go only if both hold:**

1. **Compatibility:** at least 90% of 60 or more WebsiteAgent, TriggerAgent and Liquid comparison cases match exactly, and each remaining difference has a known fix or can be flagged on import.
2. **Isolation:** P4 holds for Gwaihir.

**Memory is reported, not a stop rule** (owner, 2026-12-28). P1 is measured and published whatever it shows. If Gwaihir is above 25% of Huginn, no memory claim is made and the pitch is the simple install.

**No-go** if either fails after one honest attempt to fix it. Then stop, publish the numbers, and consider sending fixes to Huginn instead (for example, making the watchdog the default).

If Huginn also passes P4 in its default setup, the project may still go ahead, but must drop "one slow agent does not block the rest" as a selling point.

### Phase 1: the engine

Deliverable: `serve`, `import`, `export`, `run --dry`, `backup`, with WebsiteAgent, TriggerAgent, EventFormattingAgent, PostAgent. `fetch` with address checks and encrypted credentials are in from the start.
**Done when:** the round-trip, crash and hang tests pass, and one of our own test scenarios runs for 72 hours with no missed run and no memory growth beyond P2.

### Phase 2: the AI step

Deliverable: `LlmAgent`, tested against a fake endpoint and one local model.
**Done when:** a job post goes in and a score with a reason comes out, invalid answers fail cleanly, hidden instructions in a scraped page cannot change where anything is sent, and it works with no paid service.

### Phase 3: the screens

Deliverable: login, Home, agents, runs, events, edit with side-by-side dry run, import report, credentials.
**Done when:** the browser tests pass, and P7 to P9 hold, and someone who has never seen it can import a scenario and fix a broken selector without help.

### Phase 4: the rest of v1

Deliverable: RssAgent, EmailAgent, EmailDigestAgent, DataOutputAgent, WebhookAgent, DeDuplicationAgent, diagram, settings.
**Done when:** Huginn's default scenario imports with six agents working and WeatherAgent as a placeholder, and every ported agent has comparison files with all differences explained, and the owner's three automations (section 13) run daily on it.

### Phase 5: release

Deliverable: signed checksums, binaries for all targets, a systemd unit, a small container image, a "moving from Huginn" guide, and the P1 to P6 results.
**Done when:** a clean Linux machine goes from download to a first event using only the guide, an upgrade from the previous version keeps all data, and the security table in section 11 has a passing test for each row.

### Phase 6: more agents

Deliverable: ManualEvent and Scheduler first, then whatever real import reports ask for.
**Done when**, per agent: comparison files pass and it is in the docs.

## 11. Risks

### Security

This program fetches addresses, accepts requests from outside and holds passwords. Treat page content, feeds, webhooks and imported scenarios as hostile.

| Risk | What we do | Honest limit |
|---|---|---|
| A URL (from a scenario, event or redirect) reaches a router, cloud metadata or another local service | Check the real IP at connect time for every connection and redirect. Block loopback, private, link-local and similar ranges, IPv4 and IPv6, unless listed in Settings. Ignore proxy variables unless set on purpose | An allowed address is allowed for all agents |
| Someone guesses or leaks a webhook address | Random secret of at least 128 bits for new agents, compared in constant time, body limit 1 MB, rate limit per agent, secrets masked in logs. Short imported secrets get a warning | The secret is in the URL, as upstream, so proxies may log it |
| Database or backup is stolen | Credentials and the mail password are encrypted (XChaCha20-Poly1305) with a key file outside the database, mode 0600. A sealed check value tells whether the key file is the database's own; with another one the server does not start | No help if the whole machine or data folder is taken. Losing the key loses the credentials |
| Secrets typed straight into agent options | Import and edit screens spot likely secrets and offer to turn them into credentials. Export warns before writing them | Detection is a guess |
| A scraped page or webhook response attacks the admin's browser | Escape all output, strict content policy, sandboxed policy on agent responses, no HTML preview | |
| An imported scenario sends data out | Imported agents start disabled; the report lists every outside host and every credential used | The user can still say yes |
| Another site makes the admin's browser act | Same-site cookies plus `http.CrossOriginProtection` | |
| Password guessing | Argon2id, slowed attempts, sessions stored hashed | No two-factor login in v1 |
| Huge pages, endless templates, slow regexes, XML or zip bombs | Limits on size after unzipping, template output, regex time and nesting | A run may still use its full 120 seconds |
| A scraped page carries hidden instructions for the AI step | The model has no tools and cannot choose addresses, agents or credentials. Its answer is checked against a schema and treated as untrusted text | It can still give a wrong score |
| The AI step sends private text to someone else's server | No default endpoint. The import report and the agent page name the host. Local addresses must be allowed in Settings like any other | The user chooses the endpoint, and a hosted one may cost money |
| Exposed by accident | Listens on 127.0.0.1. Another address needs `--listen`. The docs show a reverse proxy with TLS | |

### Project

| Risk | What we do |
|---|---|
| The gain turns out small | Phase 0 stops the project if compatibility or isolation fails, and only measured gains are claimed |
| Huginn moves faster than we do | Pin one upstream commit per release; import tolerates unknown fields |
| Only 42% of sampled scenarios run complete | Say so in the README; the import report shows it before the user commits |
| Pages parse differently, so an automation breaks silently | Comparison files, `tbody` handling, "matched nothing" warnings on Home |
| liquidgo is abandoned | Wrapper package, own test files, permission to fork (MIT) |
| The name comes from Tolkien, and the rights holder could object | No Tolkien artwork, quotes or logos. Keep the name in few places so a rename stays cheap |
| One maintainer | Small scope, few libraries, no plugin system in v1 |

## 12. Licence and attribution

- Huginn is MIT, "Copyright (c) 2013, Andrew Cantino (Iteration Labs, LLC)". The MIT licence lets us port and redistribute it if that copyright line and the licence text stay with copies or substantial parts.
- A port written while reading the Ruby code, and any fixtures or texts copied from it, should carry that notice. Put it in a `THIRD_PARTY_NOTICES` file, inside release archives, and behind `gwaihir version --licences`.
- Include the notices of all linked libraries as well. They are MIT, BSD, Apache-2.0 or public domain, all of which fit AGPL-3.0. `packaging/notices` writes the list and CI checks it.
- **This repository is AGPL-3.0** (owner, 2026-12-28). MIT code may be included in an AGPL-3.0 project as long as its notice stays. Whoever runs a changed version for others over a network must offer them its source, so the web pages carry a source link.
- Code from here cannot be sent to Huginn as it is, because Huginn is MIT. A fix meant for Huginn must be offered under MIT by its author.
- Do not copy code from `tobi/liquid-go` (no licence declared).
- Do not use Huginn's logo. State that this is an independent project.

## 13. Owner decisions

Settled on 2026-12-28.

| Topic | Decision |
|---|---|
| Purpose | A portfolio piece that shows backend, full-stack, systems and AI work |
| Name | Gwaihir. Naming risk noted in section 11 |
| Daily automations | Job and internship alerts, price and stock alerts, a tech news digest |
| Alerts | Email for the digest; phone push through [ntfy](https://ntfy.sh) with PostAgent |
| Runs on | The owner's laptop first. Checks missed during sleep run once after waking |
| AI | One AI step after the engine and before the first release, able to use a local model |
| Web UI | Speed first: Go-rendered pages with small TypeScript modules, no framework |
| Memory rule | Measured and published, not a reason to stop |
| Licence | AGPL-3.0 |
| Repository | Public from the start |
| Huginn for comparison | Run in Docker for Phase 0, then remove only what the test created |
| Order of work | Changed on 2026-12-29: write the code of all v1 phases first, then test and fix. The engine was started before the Phase 0 results were final, so the go or no-go rule did not gate it. The results are still to be published, whatever they show |

Defaults chosen without a separate question: one admin user; the server's own time zone, shown clearly on import; DeDuplicationAgent in v1.

Still open: whether to ask Huginn users for feedback before Phase 1. Recommendation: yes, once Phase 0 has numbers to show.

## 14. Sources

**Upstream**: `huginn/huginn` at `9f081676314b1c3d89d536b6901e31a1f711c347` (2026-12-27). Files read:

- Core: `app/models/agent.rb`, `event.rb`, `agent_log.rb`, `user_credential.rb`; `app/jobs/agent_check_job.rb`, `agent_receive_job.rb`; `lib/huginn_scheduler.rb`; `config/initializers/delayed_job.rb`; `bin/threaded.rb`
- Scenarios: `lib/agents_exporter.rb`, `app/importers/scenario_import.rb`, `data/default_scenario.json`
- Options: `app/concerns/liquid_interpolatable.rb`, `working_helpers.rb`, `dry_runnable.rb`; `lib/jsonpath_*.rb`
- Agents: `app/models/agents/` for the ported v1 agents and the "Later" candidates
- Web: `app/controllers/web_requests_controller.rb`
- Docs: `README.md`, `SECURITY.md`, `UPGRADING.md`, `CHANGES.md`, `LICENSE`, `doc/manual/requirements.md`, `docker/single-process/`
- Issues and pull requests: [#3525](https://github.com/huginn/huginn/issues/3525), [#978](https://github.com/huginn/huginn/issues/978), #3715, #3744, #3745, #3755, #3767, #3891

**Alternatives**: [changedetection.io](https://github.com/dgtlmoon/changedetection.io), [n8n](https://github.com/n8n-io/n8n), [Node-RED](https://github.com/node-red/node-red), [Beehive](https://github.com/muesli/beehive), [m9m](https://github.com/neul-labs/m9m), [alrik11es/muninn](https://github.com/alrik11es/muninn)

**Libraries**: module versions from <https://proxy.golang.org>, licences and activity from each repository. liquidgo's [comparison](https://github.com/Notifuse/liquidgo/blob/main/docs/library-comparison.md) and [differences](https://github.com/Notifuse/liquidgo/blob/main/docs/differences-from-shopify.md) are its own claims.

**Standards and test suites**: [RFC 9535](https://www.rfc-editor.org/rfc/rfc9535), [JSONPath compliance suite](https://github.com/jsonpath-standard/jsonpath-compliance-test-suite), [golden-liquid](https://github.com/jg-rp/golden-liquid)

**Our own measurements** (2026-12-28, Go 1.26.5, Linux, 16-thread laptop): registry manifest sizes, the scenario sample, and a throwaway probe program. The probe is not in this repository, and each figure is from a single run.

**Not verified**: Huginn's memory, CPU and start time; whether #3525 still happens; output of our Go libraries next to real Huginn output; any binary other than linux/amd64; the `tbody` fix; the `regex_replace` block in liquidgo.
