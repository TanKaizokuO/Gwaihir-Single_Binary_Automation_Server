# Example scenarios

Three starting points. All addresses in them are placeholders, so change them
before you enable the agents. Imported agents start disabled.

| File | What it does | Needs |
|---|---|---|
| `job-alerts.json` | Scores job adverts with a language model and sends the good ones by ntfy and mail | A model server (see [the AI step](../ai-step.md)) allowed in Settings, an ntfy topic and a mail server |
| `price-stock-alert.json` | Alerts you by mail and ntfy when a price is low or a product is in stock | A mail server in Settings and an ntfy topic |
| `tech-news-digest.json` | Mails new feed items once a day | A mail server in Settings |

```sh
gwaihir import job-alerts.json --check
gwaihir import job-alerts.json
```

Then, for each agent: set your own addresses and selectors, try it with a dry
run, and enable it. If the server's data folder is not `./data`, add
`--data FOLDER` to each command.

Mail goes to the sender address set in Settings, unless an agent has
`recipients`. For phone alerts, install the ntfy app, subscribe to a topic and
put its address in `post_url`.

They were tried once with real pages (the python.org job feed,
realpython.github.io/fake-jobs, books.toscrape.com, and the Hacker News and Go
blog feeds), with stand-ins for the model, mail and ntfy servers.

## What to expect

- The first run reports everything on the page or feed. A careers page with 100
  adverts means 100 model requests, and a message for each good one. To be told
  only about what is new from now on, enable the agents that read pages and
  feeds, run each once, then open the scenario and choose "Enable all and skip
  what is waiting".
- The price is read from the first digit on, keeping digits and dots:
  `$1,299.00` and `₹1,29,999` work. A page that writes `1.299,00`, with a comma
  for decimals, needs another `value`.
- The price alert and the stock alert are separate. Both repeat when the name,
  price or stock text of the page changes and their rule still holds, so a
  product that is cheap and in stock sends two messages each time.
- The digest has no phone alert.

`job-alerts.json` holds an LlmAgent, so Huginn cannot import it. The others use
only agent types Huginn also has.

On a public ntfy server, anyone who knows a topic name can read it. Use a long
name that is hard to guess.
