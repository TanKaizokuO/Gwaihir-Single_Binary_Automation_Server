# web

The screens, webhooks and feeds. Go renders finished HTML; there is no front-end framework. Main actions are plain forms and must work without JavaScript.

## See the screens without the real server

```sh
go run ./internal/web/webdev/serve            # sample data, 127.0.0.1:3010
go run ./internal/web/webdev/serve -setup     # the first-start page
go run ./internal/web/webdev/serve -empty     # the empty screens
go run ./internal/web/webdev/serve -events 100000
```

It prints the address and the sample account.

## Where things are

| File | Holds |
|---|---|
| `backend.go` | The contract with the store and the engine, for all screens |
| `server.go` | Routes, security headers, error pages |
| `render.go` | Templates, compression, template functions |
| `session.go` | Login, setup, cookies, form errors, messages after an action |
| `public.go` | Webhooks and feeds |
| `edit.go` | The agent editor and the dry run beside it |
| `scenarios.go`, `import.go`, `diagram.go` | Scenarios, the import report, the flow diagram |
| `credentials.go`, `settings.go` | Those two screens |
| `ts/` | Script sources; `go run ./internal/tools/assets` builds them into `static/` |
| `templates/_*.html` | Shared pieces; every other file there is one page |
| `static/` | Embedded, compressed at start, served under a hashed name for a year |
| `webdev/` | A backend in memory with invented data |

## Add a screen

1. Write `templates/NAME.html` with `{{define "content"}}`. Your data is `.Data`.
2. Write a handler `func(w, r) error` and route it with `in(...)`, which requires a login.
3. End a GET with `s.render(w, r, "NAME", &page{Title: ..., Section: "scenarios", Data: v})`.
4. End a POST with `s.done(w, r, url, "What happened.")`, or render the form again with status 422 and `errorsOf(formError.Problems)`.

Return errors as they are. `ErrNotFound` becomes a 404, a `*UserError` a message on the page the user came from, anything else a 500 with a reference to the log.

A page that needs JavaScript names its file: `page{Scripts: []string{"dryrun.js"}}`. Write it as `ts/NAME.ts`, run `go run ./internal/tools/assets` and commit the result too. Inline scripts, inline styles and `style=""` are blocked by the content policy.

## Shared pieces

Call them with `{{template "name" ...}}`; build arguments with `dict "Key" value`.

| Piece | Takes |
|---|---|
| `field` | `Name`, `Label`, `Value`, `Error`; optional `Type`, `Help`, `Required`, `Autocomplete`, `Rows` (text area), `Options` (list of `Schedule`, makes a select) |
| `formError` | The message for the whole form, or "" |
| `action` | `To`, `Label`; optional `Class` (`primary`, `danger`), `Name` and `Value` |
| `state`, `runState` | An `AgentRow`, a `RunRow`: mark and words |
| `agentTable`, `runTable` | A list of rows |
| `eventList` | `Rows`, and `Agent` true to show who made them |
| `dryResult` | A `DryRunResult`; put `failure` above it for the error |
| `failure` | `Error`, `Fix` |
| `log` | `[]LogLine` |
| `empty` | `Title`, `Text`; optional `To`, `Label` |
| `pager` | A `pager` from `pagerFor` |

For something that cannot be undone, use `s.confirm(...)`.

Functions: `ago`, `exact`, `clock`, `second` (times), `took`, `span` (durations), `plural`, `number`, `bytes`, `cut`, `mark` (`ok`, `bad`, `warn`, `off`, `wait`, `active`), `schedule`, `trigger`, `kind`, `matches`, `tree` (a decoded value), `jsonTree` (JSON text), `isLink`, `asset`, `dict`, `list`.

`table class="cards"` turns rows into blocks on phones; give each `td` a `data-label`. Never show a mark without words beside it.
