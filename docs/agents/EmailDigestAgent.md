# EmailDigestAgent

Collects the events it receives and mails them together on a schedule
(default `5am`). If there are none, no mail is sent. If sending fails, the
events are kept for the next scheduled time, a day later for a daily digest.
Press **Run now** to send sooner.

| Option | Needed | Meaning |
|---|---|---|
| `subject` | yes | Subject line |
| `expected_receive_period_in_days` | yes | The agent is shown as not working if nothing arrives for this long |
| `headline` | no | Heading above the content |
| `recipients` | no | One address or a list. Default: the sender address set in Settings, so mail goes to yourself |
| `from` | no | Sender. Default: the sender in Settings |
| `content_type` | no | `text/plain` or `text/html` alone. Default: both |

The digest lists the fields of each event. To control what is shown, shape the
events first with an [EventFormattingAgent](EventFormattingAgent.md).

Events that wait for a digest must still exist when it is sent, so give the
agent that makes them a keep time of several times the gap between two digests,
such as a week for a daily one, so that a failed send loses nothing.

The HTML part treats a title as HTML, as Huginn does: a word in angle brackets,
such as `<dialog>`, shows only in the plain text part.

## Example

```json
{
  "subject": "Daily news",
  "headline": "New since yesterday",
  "recipients": ["you@example.com"],
  "expected_receive_period_in_days": "7"
}
```
