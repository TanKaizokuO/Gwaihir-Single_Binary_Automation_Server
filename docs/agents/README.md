# Agent types

Gwaihir is early and unreleased. These pages describe what the code does. They
are not a record of testing.

| Type | What it does |
|---|---|
| [WebsiteAgent](WebsiteAgent.md) | Reads web pages, XML, JSON or text and makes events |
| [RssAgent](RssAgent.md) | Reads RSS, Atom and JSON feeds |
| [WebhookAgent](WebhookAgent.md) | Makes events from requests sent to it |
| [TriggerAgent](TriggerAgent.md) | Passes on events that match rules |
| [EventFormattingAgent](EventFormattingAgent.md) | Reshapes events |
| [DeDuplicationAgent](DeDuplicationAgent.md) | Drops events seen before |
| [LlmAgent](LlmAgent.md) | Asks a language model about an event |
| [PostAgent](PostAgent.md) | Sends events to another service over HTTP |
| [EmailAgent](EmailAgent.md) | Sends one mail for each event |
| [EmailDigestAgent](EmailDigestAgent.md) | Collects events and mails them together |
| [DataOutputAgent](DataOutputAgent.md) | Serves received events as an RSS or JSON feed |

## Common to all types

- Options are JSON. Text values are
  [Liquid](https://shopify.github.io/liquid/) templates. In an agent that
  receives events, the fields of the event are variables: `{{ title }}`.
  `{{ agent.type }}` and `{{ created_at }}` tell you about the event's source.
- `{% credential name %}` puts in a credential stored in Gwaihir.
- A yes/no option accepts `true`, `false`, `"true"` and `"false"`.
- An agent with a schedule uses one of: `every_1m`, `every_2m`, `every_5m`,
  `every_10m`, `every_30m`, `every_1h`, `every_2h`, `every_5h`, `every_12h`,
  `every_1d`, `every_2d`, `every_7d`, `midnight`, `noon`, `never`, or a time of
  day from `1am` to `11am` and `1pm` to `11pm`. Times are in the server's time
  zone.
- In a dry run, mail is not sent and every request other than GET and HEAD is
  recorded instead of made.
- Requests go to public addresses only, unless you allow a local address in
  Settings. See [security](../security.md).
