# TriggerAgent

Looks at each event it receives and makes an event when the rules match.

| Option | Needed | Meaning |
|---|---|---|
| `rules` | yes | A list of rules. All must match, unless `must_match` says otherwise |
| `expected_receive_period_in_days` | yes | The agent is shown as not working if nothing arrives for this long |
| `message` | unless `keep_event` | Text of the new event, in its `message` field |
| `keep_event` | no | Pass the received event on. If `message` is set too, it is added |
| `must_match` | no | How many rules must match |

A rule is `{"type": ..., "path": ..., "value": ...}`. `path` is a JSONPath
(RFC 9535) into the event. `value` may be a list: the rule matches if any entry
does, and for `not in` if none does.

| `type` | Matches when the field |
|---|---|
| `regex`, `!regex` | matches, or does not match, the regular expression |
| `field<value`, `field<=value` | is less than (or equal to) the number |
| `field>value`, `field>=value` | is greater than (or equal to) the number |
| `field==value`, `field!=value` | equals, or does not equal, the value |
| `not in` | is none of the values |

A rule may also be a text: it matches when it renders as `true`.

## Example

```json
{
  "expected_receive_period_in_days": "7",
  "keep_event": "true",
  "rules": [
    { "type": "regex", "path": "$.title", "value": "(?i)intern|graduate" },
    { "type": "!regex", "path": "$.title", "value": "(?i)senior" }
  ]
}
```
