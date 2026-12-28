# Comparison with Huginn

The reference side of Phase 0 (`SPEC.md`, section 10). It holds input cases, the answers real Huginn gives to them, and the tools that measure Huginn.

| Path | What it is |
|---|---|
| `cases/<kind>/<id>.json` | One input case. Kinds: `liquid`, `website`, `trigger` |
| `cases/docs/` | Documents that the website cases read, stored as raw bytes. Some are not UTF-8 on purpose |
| `golden/<kind>/<id>.json` | Huginn's answer to the case with the same name. Never edited by hand |
| `golden/SOURCE.json` | Image digest, versions, clock and time zones behind the answers |
| `huginn/` | Ruby that runs inside a Huginn container |
| `scenarios/` | Huginn scenario files for the measurements. Gwaihir imports the same files |
| `testserver/` | Serves the documents, a healthy page and pages that never answer |
| `measure/` | Scripts for P1, P3 and P4 |

All cases, documents and scenarios were written for this repository.

## Case format

```json
{
  "id": "same as the file name",
  "kind": "liquid | website | trigger",
  "note": "what the case is about",
  "options": {},
  "events": [{}],
  "context": {},
  "template": "",
  "document": {"file": "docs/x.html", "content_type": "text/html", "status": 200},
  "memory": {}
}
```

Fields that a kind does not need are left out.

**liquid.** `template` is rendered for an event whose payload is `context`. `options` is optional: `options.credentials` holds stored credentials (name to value), and any other key is an option of the running agent, which is called "Case agent". `output` is the rendered text, or a JSON value when the template uses `as_object`.

**website.** `options` are the options of a WebsiteAgent.
- With `events`, the agent receives them, in order. Without, it runs a scheduled check.
- `document` is what the web server answers at `http://127.0.0.2:8099/case/<id>/<file name>`. The options or events name that address.
- `memory.events` are payloads that this agent emitted earlier, oldest first. Modes such as `on_change` compare with them.
- `output` is the list of new event payloads, in order.

**trigger.** `options` are the options of a TriggerAgent, which receives all `events` in one call. `output` is the list of new event payloads.

## Golden format

`{"id": ..., "output": ..., "error": null or text}`

- `error` is the first exception or the first error in the agent's log: first line only, cut at 200 characters, with memory addresses removed. Compare whether there *is* an error, not its wording.
- `output` can hold events and `error` be set at the same time: an agent keeps the events it made before it failed.
- Key order in `output` is the order Huginn stored, which is meaningful for templates that print a hash.
- Liquid cases that fail have `output: null`.
- The clock stands still at the time given in `golden/SOURCE.json`. The operating system runs in UTC; Rails uses Huginn's default zone, US Pacific.

## Make the golden files again

Needs Docker, Go and `curl`. From this folder:

```sh
measure/p0.sh up          # database and web process, first run takes a few minutes
huginn/golden.sh          # runs every case, writes golden/
```

The image is pinned by digest in `measure/compose.yml`. Every container, network and volume is called `gwaihir-p0-...`, and the web port is published on 127.0.0.1 only.
