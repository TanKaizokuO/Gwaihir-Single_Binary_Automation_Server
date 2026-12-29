# Moving from Huginn

Gwaihir is early and unreleased. It has not been tried as a replacement for a
running Huginn. Keep your Huginn until your agents have done their work in
Gwaihir for some days. Commands below follow the project plan and may differ
in your version.

## 1. Export

In Huginn, put the agents you want into a Scenario. Open the scenario, use its
share and export function, and save the JSON file. Huginn does not put
credential values in the file, so write down their names and values yourself.

The file can still hold secrets written into options, such as passwords and
webhook secrets. Keep it private.

## 2. Check

```sh
gwaihir import scenario.json --check
```

This changes nothing. It lists every agent with one of these states:

| State | Meaning |
|---|---|
| Works | The options pass the checks |
| Changed | Gwaihir rewrote something; the old and new value are shown |
| Needs you | Something is missing or cannot run here |
| Not supported | The agent type does not exist in Gwaihir |

The check reads the options. It does not fetch any page, so a passing agent can
still find something different from what Huginn found. Values that are built
with templates cannot be checked before a run.

The command ends with status 3 if some agents would not work, and 2 if the file
is not a scenario.

## 3. Add credentials, then import

Add each credential under the same name in Gwaihir (the screen for this is not
built yet at the time of writing), then:

```sh
gwaihir import scenario.json
```

Imported agents start **disabled**, because they may send mail or call other
services. `--start` turns on those that have nothing left to fix.

Importing a file again matches agents by their `guid`. The check report lists
the fields that differ. Picking a side for each is planned for the web import.

## 4. Try and enable

For each agent, run a dry run and compare the result with what Huginn made:

```sh
gwaihir run "Agent name" --dry
```

A dry run sends no mail and makes only GET and HEAD requests. Then enable the
agent, and disable it in Huginn so that you do not get everything twice.

A new Gwaihir has no memory of what Huginn already saw, so on its first run an
agent can report old items again. To avoid a flood of mail, enable the sources
first and let them run once. Then enable the agents that send, and choose to
skip the events that arrived while they were off.

## What changes

- **Webhook and feed addresses.** They hold an agent number, which changes.
  Give the new address to every service that calls a
  [WebhookAgent](agents/WebhookAgent.md) and every reader of a
  [DataOutputAgent](agents/DataOutputAgent.md) feed.
- **Time zone.** Schedules run in the server's time zone. The file carries no
  zone, and Huginn's default is US Pacific. Check the zone in Settings, or set
  `GWAIHIR_ZONE`, and check the times of daily agents.
- **JSONPath** is read as RFC 9535. Old forms are rewritten on import where
  that is safe; others are marked "Needs you".
- **Outgoing requests** reach public addresses only. Allow local services in
  Settings.
- **Regular expressions** are read as Ruby reads them where Gwaihir can; one it
  cannot run is marked in the check.
- **Mail** is sent through the one mail server set in Settings.
- **Events and history** are not moved. Only agents and links are.

## What is not supported

Eleven agent types exist: [the list](agents/README.md). Any other type is
imported as a placeholder: it is shown, does nothing, and is exported
unchanged.

LlmAgent is new in Gwaihir. A file that holds one cannot be imported by Huginn.

Also not supported: Ruby code of any kind, JavaScript agents, and reCAPTCHA on
webhooks.

The import check currently also marks `unzip`, `disable_url_encoding`, and
PostAgent's `content_type` `xml`, `event_headers` and `event_headers_style` as
"Needs you", although the agents read these options.

## Going back

```sh
gwaihir export "Scenario name" -o scenario.json
```

The file is in Huginn's format.
