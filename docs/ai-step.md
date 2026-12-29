# The AI step

[LlmAgent](agents/LlmAgent.md) sends an event to a language model and adds the
answer to the event. The rest of the pipeline uses that answer like any other
field: a [TriggerAgent](agents/TriggerAgent.md) can pass on only adverts with a
high score, for instance.

It speaks the OpenAI-compatible chat completions API. Gwaihir brings no model
and needs none unless you use this agent.

## A model on your own machine

With a local server, event text does not leave your machine. These are the
usual default addresses of some servers. Only Ollama has been tried with
Gwaihir, with the model `qwen3:4b`.

| Server | `base_url` |
|---|---|
| Ollama | `http://localhost:11434/v1` |
| llama.cpp server | `http://localhost:8080/v1` |
| LM Studio | `http://localhost:1234/v1` |
| vLLM | `http://localhost:8000/v1` |

Gwaihir blocks local addresses until you allow them. In Settings, add the host
and port to the allowed addresses, for example `localhost:11434`. An allowed
address is allowed for all agents, not only this one.

In a container, `localhost` means the container itself. Use the address under
which the container reaches your model server, and allow that one.

## A hosted service

Set `base_url` to the service's API address, store its key as a credential and
name it in `credential`. The text of your events goes to that service, under its
terms and at its price.

## Getting answers you can use

Give an `output_schema`:

```json
{ "score": "integer", "reason": "string" }
```

Gwaihir asks the server to keep to it and checks the answer. A wrong answer is
asked for once more; then the run fails and the log holds the raw answer. A
server that does not know the schema setting is asked without it.

## Cost and time

- `each` mode makes one request per event. `batch` mode makes one request for
  all waiting events.
- A dry run does not call the model unless `dry_run_calls_model` is on. It logs
  the prompt instead.
- Some models think at length before they answer. On a laptop without a graphics
  card, `qwen3:4b` needed 80 seconds or more for one job advert, and passed the
  limit below on two of three. With `reasoning_effort` set to `none` it took 5 to
  16 seconds, and its scores for ordinary invented adverts were sensible.
- A run has a limit of 120 seconds. A slow local model may need a smaller model
  or less text. `{{ description | truncate: 3000 }}` cuts long text.

## Untrusted text

Web pages and feeds can contain text written to steer a model. Gwaihir marks the
event data in the prompt and tells the model to treat it as data, the model gets
no tools, and redirects are not followed. This lowers the risk but does not
remove it: a model can still be talked into a high score or a false reason. We tried
`qwen3:4b` with adverts for a tax lawyer that carried hidden orders. A plain order
to give 10 points sometimes worked, and a ready-made answer in the text worked every
time. Do
not let an answer alone decide something that matters.
