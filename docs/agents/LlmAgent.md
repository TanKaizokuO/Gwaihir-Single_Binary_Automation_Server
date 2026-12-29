# LlmAgent

Sends each received event to a language model and adds the answer to it. It
speaks the OpenAI-compatible chat API. Huginn has no such agent, so it cannot
import a scenario that holds one. See [the AI step](../ai-step.md).

| Option | Needed | Meaning |
|---|---|---|
| `base_url` | yes | API address, such as `http://localhost:11434/v1`. `/chat/completions` is added if missing |
| `model` | yes | Model name, as the server knows it |
| `prompt` | yes | What to ask. A template |
| `system` | no | System message |
| `credential` | no | Name of a stored credential, sent as a Bearer token |
| `output_schema` | no | The fields the answer must have |
| `mode` | no | `each` (default): one request per event. `batch`: one request for all waiting events, with `{{ events }}` in the prompt |
| `merge` | no | Add the answer to the received event (default yes) |
| `result_key` | no | Field that holds the answer (default `ai`) |
| `max_tokens` | no | Default 2048 |
| `temperature` | no | 0 to 2 |
| `reasoning_effort` | no | How long a thinking model thinks first: `none`, `minimal`, `low`, `medium` or `high`. Default: the server decides. A server that refuses it is asked without it |
| `dry_run_calls_model` | no | Call the model in a dry run too (default no: the prompt is only logged) |

`base_url`, `model` and the other connection options are rendered without event
data, so an event cannot change where the request goes.

In `batch` mode the agent makes one event that holds only the answer.

## `output_schema`

Either a short form, field name to type (`string`, `number`, `integer`,
`boolean`, `array`, `object`), or a JSON Schema object using `type`,
`description`, `enum`, `minimum`, `maximum`, `required`, `properties` and
`items`. Other keywords are refused, and the depth is at most 10.
`additionalProperties` is ignored.

## Example

```json
{
  "base_url": "http://localhost:11434/v1",
  "model": "your-model-name",
  "system": "You rate job adverts.",
  "prompt": "Rate from 0 to 10 how well this advert fits a junior developer.\n\n{{ title }}\n{{ description }}",
  "output_schema": { "score": "integer", "reason": "string" }
}
```

The event then has `{{ ai.score }}` and `{{ ai.reason }}`.
