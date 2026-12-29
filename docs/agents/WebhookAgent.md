# WebhookAgent

Makes events from HTTP requests that other services send to it.

It has no schedule. Its address is
`/users/1/web_requests/<agent number>/<secret>`, shown on the agent's page.
The address changes when you import a scenario, so give the new one to the
service that calls it.

| Option | Needed | Meaning |
|---|---|---|
| `secret` | yes | Last part of the address. Use a long random value |
| `expected_receive_period_in_days` | yes | The agent is shown as not working if nothing arrives for this long |
| `payload_path` | no | JSONPath of the part that becomes the event (default `$`). A list makes one event per entry |
| `verbs` | no | Accepted methods, comma separated (default `post`) |
| `code` | no | Status of the answer (default 201) |
| `response` | no | Body of the answer (default `Event Created`). A template over the request fields; an object is sent as JSON. With `code` 301 or 302 it is the target address |
| `response_headers` | no | Extra headers of the answer |
| `event_headers` | no | Request headers to copy into the event |
| `event_headers_key` | no | Field that holds them. Without it no header is copied |
| `event_headers_style` | no | `capitalized`, `downcased`, `snakecased` or `raw` |

JSON and form bodies are read, together with the query string. `Authorization`,
`Cookie` and `Referer` never reach an event. reCAPTCHA is not supported: an
agent with `recaptcha_secret` refuses requests.

## Answers

| Status | When |
|---|---|
| the value of `code` | The event was made |
| 401 | The method is not in `verbs` |
| 404 | Wrong secret, unknown agent or disabled agent; the three look the same |
| 413 | The body is larger than 1 MB |
| 429 | Too many requests |

## Example

```json
{
  "secret": "replace-with-a-long-random-value",
  "expected_receive_period_in_days": "7",
  "payload_path": "$.items",
  "verbs": "post"
}
```

```sh
curl -X POST http://127.0.0.1:3000/users/1/web_requests/1/replace-with-a-long-random-value \
  -H 'Content-Type: application/json' \
  -d '{"items": [{"title": "Hello"}]}'
```
