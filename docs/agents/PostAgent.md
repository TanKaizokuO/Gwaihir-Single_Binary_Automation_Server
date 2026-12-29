# PostAgent

Sends events to another service over HTTP.

It sends one request for each event it receives. It can also run on a schedule
and send its `payload` (default schedule `never`).

| Option | Needed | Meaning |
|---|---|---|
| `post_url` | yes | Address to send to |
| `method` | no | `post` (default), `get`, `put`, `delete` or `patch`. `get` and `delete` put the data in the query |
| `content_type` | no | `form` (default), `json`, `xml`, or a MIME type, which sends a text payload as it is |
| `payload` | no | Data to send. The received event is merged into it |
| `no_merge` | no | Send only `payload` (default no) |
| `headers` | no | Request headers. They win over `user_agent` and `basic_auth` |
| `user_agent`, `basic_auth` | no | |
| `emit_events` | no | Make an event from the answer, with `body`, `status` and `headers` |
| `parse_body` | no | Read a JSON answer into `body` |
| `output_mode` | no | `clean` (default) or `merge`: add the answer to the received event |
| `event_headers`, `event_headers_key`, `event_headers_style` | no | Which answer headers to keep, the field that holds them (default `headers`), and how to write their names |
| `xml_root` | no | Root element for `xml` (default `post`) |
| `disable_url_encoding` | no | Do not encode the query |
| `disable_redirect_follow`, `disable_ssl_verification` | no | |
| `unzip`, `force_encoding` | no | For reading the answer |
| `expected_receive_period_in_days` | no | |

Without `emit_events`, an answer of 400 or higher fails the run. A received
event is then tried again after 30 seconds, 2 minutes and 10 minutes, so a push
message is not lost without a word. With `emit_events`, no status is an error:
it is in the event as `status`. Huginn never checks the status. When a redirect goes to another host, the
headers are dropped and a request with a body is not sent again.

## Example: a push message with ntfy

```json
{
  "post_url": "https://ntfy.example.com/my-topic",
  "method": "post",
  "content_type": "text/plain",
  "no_merge": "true",
  "payload": "{{ title }}\n{{ url }}",
  "headers": { "Title": "New item" }
}
```
