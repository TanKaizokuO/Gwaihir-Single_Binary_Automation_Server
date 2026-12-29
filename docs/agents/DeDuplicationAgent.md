# DeDuplicationAgent

Passes on an event only if it has not seen it before.

| Option | Needed | Meaning |
|---|---|---|
| `lookback` | yes | How many keys it remembers. `0` remembers all |
| `expected_update_period_in_days` | yes | The agent is shown as not working if it passes nothing for this long |
| `property` | no | Template for the key, for example `{{ url }}`. Without it the whole event is compared |

If `property` renders as empty, the event is passed on. Keys longer than 10
characters are stored as a CRC32 sum, so two different keys can, rarely, count
as the same.

## Example

```json
{
  "property": "{{ url }}",
  "lookback": "500",
  "expected_update_period_in_days": "7"
}
```
