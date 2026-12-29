# EmailAgent

Sends one mail for each event it receives. The mail server is set in Settings.

| Option | Needed | Meaning |
|---|---|---|
| `subject` | yes | Subject line |
| `expected_receive_period_in_days` | yes | The agent is shown as not working if nothing arrives for this long |
| `recipients` | no | One address or a list. Default: the sender address set in Settings, so mail goes to yourself. There is no separate recipient setting |
| `from` | no | Sender. Default: the sender in Settings |
| `headline` | no | Heading above the content |
| `body` | no | Your own text, in place of the list of fields |
| `content_type` | no | `text/plain` or `text/html` alone. Default: both |

Without `body`, the mail lists the event: a title taken from the first of
`title`, `message`, `text`, `main` or `value`, then each field as
`name: value`.

## Example

```json
{
  "subject": "Price change: {{ name }}",
  "headline": "A watched price changed",
  "body": "{{ name }} now costs {{ price }}.\n{{ url }}",
  "content_type": "text/plain",
  "recipients": "you@example.com",
  "expected_receive_period_in_days": "30"
}
```
