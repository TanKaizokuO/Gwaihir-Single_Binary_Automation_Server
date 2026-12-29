package agents_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// The digest example turns a feed item into a linked title, its site, and a
// summary only if there is a real one.
func TestDigestExample(t *testing.T) {
	data, err := os.ReadFile("../../docs/examples/tech-news-digest.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Agents []struct {
			Name    string
			Options json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	options := func(name string) *value.Map {
		for _, a := range file.Agents {
			if a.Name == name {
				m := value.NewMap()
				if err := m.UnmarshalJSON(a.Options); err != nil {
					t.Fatal(err)
				}
				return m
			}
		}
		t.Fatalf("the example has no agent %q", name)
		return nil
	}
	items := []*value.Map{
		value.NewMap("title", `Tom &amp; "Jerry's" <dialog>`, "url", "https://news.example.com/a?x=1&y=2", "description", `<a href="https://c.example.com">Comments</a>`),
		value.NewMap("title", "Second", "url", "https://go.example.dev/blog/b", "description", "<p>A real summary &amp; more</p>"),
	}
	in := agent.Input{Trigger: agent.Receive, Options: options("Title and link"), Env: agent.Env{Scope: &liquid.Scope{Now: time.Now}}}
	for i, p := range items {
		in.Events = append(in.Events, agent.Event{ID: int64(i + 1), Payload: p, CreatedAt: time.Now()})
	}
	code, _, _ := agent.Lookup("EventFormattingAgent")
	out, err := code.Run(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	var stories []agent.Event
	for i, e := range out.Events {
		stories = append(stories, agent.Event{ID: int64(i + 10), Payload: e.Payload, CreatedAt: time.Now()})
	}
	var sent []agent.Mail
	env := agent.Env{Scope: &liquid.Scope{Now: time.Now},
		Send:   func(_ context.Context, m agent.Mail) error { sent = append(sent, m); return nil },
		Events: func(context.Context, []int64) ([]agent.Event, error) { return stories, nil }}
	digest, _, _ := agent.Lookup("EmailDigestAgent")
	got, err := digest.Run(context.Background(), agent.Input{Trigger: agent.Receive, Options: options("Morning mail"), Events: stories, Env: env})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := digest.Run(context.Background(), agent.Input{Trigger: agent.Check, Options: options("Morning mail"), Memory: got.Memory, Env: env}); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("%d mails, want 1", len(sent))
	}
	html := sent[0].HTML
	for _, want := range []string{
		`<a href="https://news.example.com/a?x=1&amp;y=2"><strong>Tom &amp; `, `&lt;dialog&gt;</strong></a> <small>news.example.com</small></div>`,
		`<a href="https://go.example.dev/blog/b"><strong>Second</strong></a> <small>go.example.dev</small><br`, `A real summary &amp; more`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the mail lacks %s\n%s", want, html)
		}
	}
	if strings.Contains(html, "Comments") || sent[0].Text != "" {
		t.Errorf("the mail has an empty summary or a text part:\n%s\n%s", html, sent[0].Text)
	}
}
