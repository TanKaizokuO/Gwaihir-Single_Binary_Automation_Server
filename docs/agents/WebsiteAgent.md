# WebsiteAgent

Reads web pages, XML, JSON or text and makes an event for each match.

Runs on a schedule (default `every_12h`). It can also receive events.

| Option | Needed | Meaning |
|---|---|---|
| `url` | one of the three | Address, or a list of addresses |
| `url_from_event` | one of the three | Template that gives the address from a received event |
| `data_from_event` | one of the three | Template that gives the text to read from a received event, without a request |
| `mode` | yes | `on_change` (only new results), `all`, or `merge` (add the results to the received event) |
| `expected_update_period_in_days` | yes | The agent is shown as not working if it makes no event for this long |
| `type` | no | `html`, `xml`, `json` or `text`. Guessed from the address if missing; `html` otherwise |
| `extract` | yes, except `json` | What to take out. Without it, a JSON document becomes the event as it is |
| `template` | no | Fields to add or change in each event |
| `headers`, `user_agent`, `basic_auth` | no | Sent with the request. `basic_auth` is `"user:password"` or `["user", "password"]` |
| `http_success_codes` | no | Extra status codes to treat as success |
| `disable_redirect_follow`, `disable_ssl_verification` | no | |
| `disable_url_encoding` | no | Leave the query of the address as written; spaces are still encoded |
| `force_encoding` | no | Character set to use instead of the one the server names |
| `unzip` | no | `gzip` for a compressed file |
| `use_namespaces` | no | Keep XML namespaces in selectors |
| `uniqueness_look_back` | no | How many old events `on_change` compares with |

## `extract`

Each key is a field of the event. How it is written depends on `type`:

- `html` and `xml`: `css` or `xpath` picks the nodes. `value` is an XPath
  expression run on each node; use `@href` for an attribute and
  `normalize-space(.)` for the text. Without `value` you get the whole element
  with its tags. `raw` keeps numbers and lists as they are, `single_array`
  keeps a single match as a list, `hidden` leaves the field out of the event.
- `json`: `path` is a JSONPath (RFC 9535).
- `text`: `regexp` and `index` (a number or a group name).

All fields must find the same number of matches, except those with
`"repeat": true`, which are repeated on every event.

In `template`, `{{ _url_ }}` is the address read and `{{ _response_.status }}`
the status.

## Example

```json
{
  "expected_update_period_in_days": "7",
  "url": "https://example.com/jobs",
  "type": "html",
  "mode": "on_change",
  "extract": {
    "title": { "css": "li.job a", "value": "normalize-space(.)" },
    "link": { "css": "li.job a", "value": "@href" }
  }
}
```

## Limits

A page may be up to 10 MB, a request may take 60 seconds, and one run makes at
most 10,000 events. A page that fails is written to the agent's log and the run
goes on. Pages are read as the server sends them: no JavaScript runs.

The import check still marks `unzip` as "Needs you", although the agent reads
it.
