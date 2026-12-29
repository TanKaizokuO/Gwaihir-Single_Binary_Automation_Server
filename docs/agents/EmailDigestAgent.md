# EmailDigestAgent

Collects the events it receives and mails them together on a schedule
(default `5am`). If there are none, no mail is sent. If sending fails, the
events are kept for the next run.

| Option | Needed | Meaning |
|---|---|---|
| `subject` | yes | Subject line |
| `expected_receive_period_in_days` | yes | The agent is shown as not working if nothing arrives for this long |
| `headline` | no | Heading above the content |
| `recipients` | no | One address or a list. Default: the recipient in Settings |
| `from` | no | Sender. Default: the sender in Settings |
| `content_type` | no | `text/plain` or `text/html` alone. Default: both |

The digest lists the fields of each event. To control what is shown, shape the
events first with an [EventFormattingAgent](EventFormattingAgent.md).

Events that wait for a digest must still exist when it is sent, so give the
agent that makes them a keep time longer than the time between two digests.

## Example

```json
{
  "subject": "Daily news",
  "headline": "New since yesterday",
  "recipients": ["you@example.com"],
  "expected_receive_period_in_days": "7"
}
```
