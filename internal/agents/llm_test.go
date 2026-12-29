package agents_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// model is a fake model server. Each request gets the next answer; the last one
// repeats. A number is a status with the text after it as the error.
func model(t *testing.T, answers ...string) (string, *[]map[string]any) {
	var got []map[string]any
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(data, &body); err != nil || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("request to %s: %s", r.URL.Path, data)
		}
		answer := answers[min(len(got), len(answers)-1)]
		got = append(got, body)
		w.Header().Set("Content-Type", "application/json")
		if text, bad := strings.CutPrefix(answer, "400 "); bad {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": text}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{
			map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": answer}}}})
	}))
	t.Cleanup(s.Close)
	return s.URL + "/v1", &got
}

func ask(t *testing.T, url, more string) (agent.Output, error) {
	t.Helper()
	return check(t, "LlmAgent", `{"base_url": "`+url+`", "model": "m", "prompt": "Rate {{ title }}",
		"output_schema": {"score": "integer", "reason": "string"}`+more+`}`, agent.Receive)
}

func TestLLMAnswer(t *testing.T) {
	url, got := model(t, "<think>hm</think>\n```json\n{\"score\": 7, \"reason\": \"fits\"}\n```")
	out, err := ask(t, url, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Events) != 1 || value.Dump(out.Events[0].Payload) != `{"title":"x","ai":{"score":7,"reason":"fits"}}` {
		t.Fatalf("events: %+v", out.Events)
	}
	if _, sent := (*got)[0]["reasoning_effort"]; sent || (*got)[0]["response_format"] == nil {
		t.Errorf("sent %v", (*got)[0])
	}
}

// A wrong answer is asked for once more, then the run fails without an event.
func TestLLMWrongAnswer(t *testing.T) {
	url, got := model(t, `{"score": "high"}`, `{"score": 3, "reason": "r"}`)
	if out, err := ask(t, url, ""); err != nil || len(out.Events) != 1 || len(*got) != 2 {
		t.Errorf("second chance: %v, %d events, %d requests", err, len(out.Events), len(*got))
	}
	url, got = model(t, "I would say seven")
	if out, err := ask(t, url, ""); err == nil || len(out.Events) != 0 || len(*got) != 2 {
		t.Errorf("no good answer: %v, %d events, %d requests", err, len(out.Events), len(*got))
	}
}

func TestLLMReasoningEffort(t *testing.T) {
	good := `{"score": 1, "reason": "r"}`
	url, got := model(t, good)
	if _, err := ask(t, url, `, "reasoning_effort": "none"`); err != nil || (*got)[0]["reasoning_effort"] != "none" {
		t.Errorf("%v, sent %v", err, *got)
	}
	// A server that refuses it is asked without it.
	url, got = model(t, "400 Unknown parameter: reasoning_effort", good)
	if _, err := ask(t, url, `, "reasoning_effort": "none"`); err != nil || len(*got) != 2 || (*got)[1]["reasoning_effort"] != nil {
		t.Errorf("%v, sent %v", err, *got)
	}
	code, _, _ := agent.Lookup("LlmAgent")
	opts := value.NewMap("base_url", "https://ai.example.com/v1", "model", "m", "prompt", "p", "reasoning_effort", "lots")
	if p := code.Validate(opts); len(p) != 1 || p[0].Field != "reasoning_effort" {
		t.Errorf("problems: %v", p)
	}
}
