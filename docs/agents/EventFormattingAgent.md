# EventFormattingAgent

Makes a new event from each received one, with the fields you write.

| Option | Needed | Meaning |
|---|---|---|
| `instructions` | yes | The fields of the new event, each a template |
| `mode` | yes | `clean` (only these fields) or `merge` (add them to the received event) |
| `matchers` | no | A list of regular expressions to run first. Each has `path` (a template, not a JSONPath), `regexp`, and optionally `to` (a name for the groups) |

Groups found by a matcher are variables: `{{ name }}`, or `{{ to.name }}` when
`to` is set.

## Example

```json
{
  "mode": "clean",
  "matchers": [
    { "path": "{{ title }}", "regexp": "(?<company>.+?): (?<role>.+)", "to": "job" }
  ],
  "instructions": {
    "message": "{{ job.role }} at {{ job.company }}",
    "url": "{{ url }}",
    "seen_at": "{{ created_at }}"
  }
}
```
