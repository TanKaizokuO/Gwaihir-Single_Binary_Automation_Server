# Example scenarios

Three starting points. All addresses in them are placeholders, so change them
before you enable the agents. Imported agents start disabled.

| File | What it does | Needs |
|---|---|---|
| `job-alerts.json` | Scores job adverts with a language model and pushes the good ones through ntfy | A model server (see [the AI step](../ai-step.md)) allowed in Settings, and an ntfy topic |
| `price-stock-alert.json` | Mails you when a price is low or a product is in stock | A mail server in Settings |
| `tech-news-digest.json` | Mails new feed items once a day | A mail server in Settings |

```sh
gwaihir import job-alerts.json --check
gwaihir import job-alerts.json
```

Then, for each agent: set your own addresses and selectors, try it with a dry
run, and enable it.

The files pass Gwaihir's own parse and option checks. They have not been run
against real sites.

`job-alerts.json` holds an LlmAgent, so Huginn cannot import it. The others use
only agent types Huginn also has.

On a public ntfy server, anyone who knows a topic name can read it. Use a long
name that is hard to guess.
