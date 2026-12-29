# RssAgent

Reads RSS, Atom and JSON feeds and makes an event for each new item.

Runs on a schedule (default `every_1d`).

| Option | Needed | Meaning |
|---|---|---|
| `url` | yes | Feed address, or a list of addresses |
| `expected_update_period_in_days` | yes | The agent is shown as not working if it makes no event for this long |
| `clean` | no | Remove unsafe HTML from descriptions and content |
| `remembered_id_count` | no | How many item ids are remembered (default 500) |
| `max_events_per_run` | no | Items beyond this number count as seen and make no event |
| `include_feed_info` | no | Add information about the feed to each event |
| `include_sort_info` | no | Add the position of the item to each event |
| `events_order` | no | How events are sorted, as a list of `[template, "string"/"number"/"time", descending]`. Default: by publish date, then update date |
| `headers`, `user_agent`, `basic_auth` | no | Sent with the request |
| `disable_redirect_follow`, `disable_ssl_verification` | no | |
| `disable_url_encoding` | no | Leave the query of the address as written; spaces are still encoded |
| `force_encoding`, `unzip` | no | As in [WebsiteAgent](WebsiteAgent.md) |

Events have the fields `id`, `url`, `urls`, `links`, `title`, `description`,
`content`, `image`, `enclosure`, `authors`, `categories`, `date_published` and
`last_updated`. A feed that fails is written to the log and the others are
still read.

## Example

```json
{
  "expected_update_period_in_days": "3",
  "clean": "true",
  "url": [
    "https://example.com/news.rss",
    "https://example.org/atom.xml"
  ]
}
```
