package agents_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	_ "github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agents"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// serve answers every request with status and body, and remembers the last one.
func serve(t *testing.T, status int, contentType, body string) (*httptest.Server, *http.Request) {
	last := new(http.Request)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		*last = *r.Clone(context.Background())
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	return s, last
}

// check runs one agent once, against local servers.
func check(t *testing.T, kind string, options string, trigger agent.Trigger) (agent.Output, error) {
	t.Helper()
	code, _, ok := agent.Lookup(kind)
	if !ok {
		t.Fatalf("no agent type %s", kind)
	}
	opts := value.NewMap()
	if err := opts.UnmarshalJSON([]byte(options)); err != nil {
		t.Fatal(err)
	}
	in := agent.Input{Trigger: trigger, Options: opts, Env: agent.Env{
		Scope: &liquid.Scope{Now: time.Now},
		Fetch: fetch.New(true).Do,
		Made:  func(context.Context, int) ([]agent.Event, error) { return nil, nil },
	}}
	if trigger == agent.Receive {
		in.Events = []agent.Event{{ID: 1, Payload: value.NewMap("title", "x"), CreatedAt: time.Now()}}
	}
	return code.Run(context.Background(), in)
}

// A push message that the server refuses must not count as sent.
func TestPostRefused(t *testing.T) {
	for _, status := range []int{404, 429, 500} {
		s, _ := serve(t, status, "text/plain", "no")
		options := `{"post_url":"` + s.URL + `","content_type":"text/plain","no_merge":"true","payload":"{{ title }}"}`
		if _, err := check(t, "PostAgent", options, agent.Receive); err == nil {
			t.Errorf("HTTP %d: no error", status)
		}
		// With emit_events the status is the event's, for a later agent to judge.
		out, err := check(t, "PostAgent", strings.Replace(options, "{", `{"emit_events":"true",`, 1), agent.Receive)
		if err != nil || len(out.Events) != 1 || value.ToS(out.Events[0].Payload.Get("status")) != value.ToS(status) {
			t.Errorf("HTTP %d with emit_events: %v, %d events", status, err, len(out.Events))
		}
	}
}

func TestFeedNameAndQuotes(t *testing.T) {
	feed := `<?xml version="1.0"?><rss version="2.0"><channel><title>t</title><item><guid>1</guid>` +
		`<description>&lt;p class="a &amp;quot;b"&gt;Go's "new" tool &amp;amp;#39;&lt;/p&gt;</description></item></channel></rss>`
	s, last := serve(t, 200, "application/rss+xml", feed)
	out, err := check(t, "RssAgent", `{"url":"`+s.URL+`","clean":"true"}`, agent.Check)
	if err != nil || len(out.Events) != 1 {
		t.Fatalf("%v, %d events", err, len(out.Events))
	}
	want := `<p class="a &#34;b">Go's "new" tool &amp;#39;</p>`
	if got := out.Events[0].Payload.Get("description"); got != want {
		t.Errorf("description = %q, want %q", got, want)
	}
	if ua := last.Header.Get("User-Agent"); !strings.HasPrefix(ua, "Gwaihir") {
		t.Errorf("User-Agent = %q", ua)
	}
}

type scenarioFile struct {
	Agents []struct {
		Type, Name string
		Options    json.RawMessage
	}
	Links []struct{ Source, Receiver int }
}

func example(t *testing.T, name string) scenarioFile {
	t.Helper()
	raw, err := os.ReadFile("../../docs/examples/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var f scenarioFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestExamplesAreValid(t *testing.T) {
	for _, name := range []string{"job-alerts", "price-stock-alert", "tech-news-digest"} {
		f := example(t, name)
		for _, a := range f.Agents {
			code, _, ok := agent.Lookup(a.Type)
			opts := value.NewMap()
			if !ok || opts.UnmarshalJSON(a.Options) != nil {
				t.Fatalf("%s: cannot read %q", name, a.Name)
			}
			if problems := code.Validate(opts); len(problems) > 0 {
				t.Errorf("%s, %q: %v", name, a.Name, problems)
			}
		}
		for _, l := range f.Links {
			if l.Source >= len(f.Agents) || l.Receiver >= len(f.Agents) {
				t.Errorf("%s: a link points at no agent", name)
			}
		}
	}
}

// The example's price has to be a bare number: anything else reads as 0, which
// is below every limit.
func TestExamplePrice(t *testing.T) {
	options := example(t, "price-stock-alert").Agents[0].Options
	for text, want := range map[string]string{
		"£51.77": "51.77", "$1,299.00": "1299.00", "₹1,29,999": "129999",
		"Rs. 1,299": "1299", "Price: 45.50 €": "45.50", "500": "500",
	} {
		s, _ := serve(t, 200, "text/html; charset=utf-8",
			`<h1>x</h1><p class="price">`+text+`</p><p class="availability">In stock</p>`)
		var o map[string]any
		if err := json.Unmarshal(options, &o); err != nil {
			t.Fatal(err)
		}
		o["url"] = s.URL
		changed, _ := json.Marshal(o)
		out, err := check(t, "WebsiteAgent", string(changed), agent.Check)
		if err != nil || len(out.Events) != 1 {
			t.Fatalf("%q: %v, %d events", text, err, len(out.Events))
		}
		if got := out.Events[0].Payload.Get("price"); got != want {
			t.Errorf("%q: price = %q, want %q", text, got, want)
		}
	}
}
