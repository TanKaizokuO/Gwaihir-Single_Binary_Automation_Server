# DataOutputAgent

Serves the events it receives as an RSS or JSON feed.

It has no schedule. The feed is at
`/users/1/web_requests/<agent number>/<secret>.xml` or `.json`. Anyone with the
address can read it.

| Option | Needed | Meaning |
|---|---|---|
| `secrets` | yes | List of secrets that open the feed. No `/` or `.` |
| `expected_receive_period_in_days` | yes | The agent is shown as not working if nothing arrives for this long |
| `template` | yes | `title`, `description`, `link`, `icon`, `self`, and `item`: the fields of each entry |
| `events_to_show` | no | Default 40, at most 10,000 |
| `events_order` | no | How the events are sorted |
| `events_list_order` | no | Order of the list in the feed (default newest first) |
| `ttl` | no | Default 60 |
| `ns_dc`, `ns_media`, `ns_itunes` | no | Add these XML namespaces |
| `push_hubs` | no | List of WebSub hubs |
| `rss_content_type` | no | Default `application/rss+xml` |
| `response_headers` | no | Extra headers |

In `template.item` the fields of one event are variables. Without them the
entry's `guid` is the event number and `pubDate` the time of the event.

## Example

```json
{
  "secrets": ["replace-with-a-long-random-value"],
  "expected_receive_period_in_days": "7",
  "template": {
    "title": "My news",
    "description": "Collected items",
    "item": {
      "title": "{{ title }}",
      "description": "{{ description }}",
      "link": "{{ url }}"
    }
  }
}
```
