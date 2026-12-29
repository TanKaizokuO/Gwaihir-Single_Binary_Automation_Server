package scenario

import (
	"reflect"
	"strings"
	"testing"

	_ "github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agents"
)

const sample = `{"schema_version":1,"name":"demo","source_url":false,"guid":"s1","extra":{"b":1.50,"a":1e3},
"exported_at":"2020-01-01T00:00:00Z","agents":[
{"type":"Agents::WebsiteAgent","name":"Site","disabled":false,"guid":"a","options":{"url":"https://example.org/x.json","mode":"on_change","expected_update_period_in_days":2,"spare":2.50,"extract":{"t":{"path":"items.[(@.length-1)].title"}}},"schedule":"5pm","keep_events_for":0,"mine":[10.0,10]},
{"type":"Agents::WeatherAgent","name":"Weather","disabled":false,"guid":"b","options":{"z":1,"a":2},"schedule":"10pm"}
],"links":[{"source":1,"receiver":0}],"control_links":[]}`

func TestRoundTrip(t *testing.T) {
	f, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := Export(f.Scenario, f.Agents, f.Links, f.ControlLinks)
	if err != nil {
		t.Fatal(err)
	}
	norm := func(data []byte) any {
		v, err := decodeKeep(data)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	want := strings.Replace(sample, "2020-01-01T00:00:00Z", "T", 1)
	got := string(out)
	i := strings.Index(got, `"exported_at": "`) + len(`"exported_at": "`)
	got = got[:i] + "T" + got[i+len("2020-01-01T00:00:00Z"):]
	if !reflect.DeepEqual(norm([]byte(want)), norm([]byte(got))) {
		t.Errorf("round trip changed the data:\n%s", got)
	}

	res := Plan(f, Existing{}, Options{Start: true})
	if s := res.Report.Summary(); s != "2 agents: 1 changed, 1 not supported" {
		t.Errorf("summary %q\n%s", s, res.Report.Text())
	}
	var agents []Agent
	for _, a := range res.Agents {
		agents = append(agents, a.Agent)
	}
	out, _, err = Export(res.Scenario, agents, res.Links, res.ControlLinks)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"$.items[-1].title"`, `"spare": 2.50`, `1.50`, `1e3`} {
		if !strings.Contains(string(out), part) {
			t.Errorf("%s is missing:\n%s", part, out)
		}
	}
}
