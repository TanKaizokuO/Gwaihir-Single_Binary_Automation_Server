package webdev

import (
	"fmt"
	"slices"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// sampleInfo describes the types without needing the real agents.
func sampleInfo(kind string) agent.TypeInfo {
	i := agent.TypeInfo{Name: kind, Schedule: true, Creates: true}
	switch kind {
	case "WebsiteAgent":
		i.Summary, i.Receives = "Reads a page and makes an event for each thing it finds.", true
	case "RssAgent":
		i.Summary = "Reads feeds and makes an event for each new entry."
	case "TriggerAgent":
		i.Summary, i.Receives, i.Schedule = "Passes on the events that match its rules.", true, false
	case "EventFormattingAgent":
		i.Summary, i.Receives, i.Schedule = "Makes a new event out of each event it receives.", true, false
	case "DeDuplicationAgent":
		i.Summary, i.Receives, i.Schedule = "Drops events that it has seen before.", true, false
	case "PostAgent":
		i.Summary, i.Receives, i.Creates, i.OneByOne = "Sends each event to a web address.", true, false, true
	case "EmailDigestAgent":
		i.Summary, i.Receives, i.Creates = "Collects events and sends them as one email.", true, false
	case "WebhookAgent":
		i.Summary, i.Schedule, i.Web = "Makes an event from each request to its address.", false, true
	case "LlmAgent":
		i.Summary, i.Receives, i.Schedule, i.Foreign = "Asks a language model about each event.", true, false, true
	default:
		return agent.TypeInfo{}
	}
	return i
}

func (b *Backend) add(name, kind, schedule string, state web.AgentState, options string, sources ...*sampleAgent) *sampleAgent {
	now := time.Now()
	a := &sampleAgent{}
	a.ID, a.Name, a.Type, a.Schedule, a.State = b.nextID(), name, kind, schedule, state
	a.Info = sampleInfo(kind)
	a.Options, a.KeepEvents = options, 30*24*time.Hour
	a.Created, a.Updated = now.Add(-60*24*time.Hour), now.Add(-9*24*time.Hour)
	for _, s := range sources {
		a.sources = append(a.sources, s.ID)
	}
	b.agents[a.ID] = a
	return a
}

func (b *Backend) emit(from, run int64, at time.Time, p *value.Map, causes ...int64) *sampleEvent {
	e := &sampleEvent{id: b.nextID(), agent: from, run: run, at: at, payload: p, causes: causes}
	b.events = append(b.events, e)
	for _, id := range causes {
		if c, err := b.event(id); err == nil {
			c.effects = append(c.effects, e.id)
		}
	}
	if a := b.agents[from]; a != nil && time.Since(at) < 24*time.Hour {
		a.Events24h++
	}
	if r := b.runs[run]; r != nil {
		r.made = append(r.made, e.id)
		r.Created++
	}
	return e
}

// ran records a finished run.
func (b *Backend) ran(a *sampleAgent, at time.Time, took time.Duration, inputs ...int64) *sampleRun {
	r := &sampleRun{inputs: inputs}
	trigger := "check"
	if len(inputs) > 0 {
		trigger = "receive"
	}
	r.RunRow = web.RunRow{
		ID: b.nextID(), Agent: web.Ref{ID: a.ID, Name: a.Name}, Kind: a.Type, Status: web.RunOK, Trigger: trigger,
		Queued: at, Started: at, Took: took, Received: len(inputs),
	}
	r.Attempt = 1
	b.runs[r.ID] = r
	a.runs = append(a.runs, r.ID)
	a.LastRun = at
	return r
}

func (r *sampleRun) log(after time.Duration, l agent.Level, text string) {
	r.Log = append(r.Log, web.LogLine{At: r.Started.Add(after), Level: l, Text: text})
}

var jobTitles = []string{
	"Backend intern, payments team", "Junior Go developer", "Software engineering internship, summer",
	"Site reliability intern", "Working student, data platform", "Graduate engineer, developer tools",
	"Platform engineer (entry level)", "Internship: distributed storage",
}

var companies = []string{"Northwind Labs", "Bluebird Freight", "Tall Pines Software", "Harbour Analytics", "Quiet River Games"}
var cities = []string{"Lisbon", "Remote", "Rotterdam", "Leeds", "Tallinn"}

func jobPayload(i int) *value.Map {
	return value.NewMap(
		"title", jobTitles[i%len(jobTitles)],
		"company", companies[i%len(companies)],
		"location", cities[(i*3)%len(cities)],
		"url", fmt.Sprintf("https://jobs.example.com/internships/%d", 4100+i),
		"posted", "2 days ago",
		"tags", []any{"go", "backend", "internship"},
		"details", value.NewMap("hours", 40, "paid", true, "salary", nil,
			"text", "You will join a team of five and own a small service from the first design to its first users. "+
				"We review every change, write tests for what matters and release on most days. "+
				"You should be at ease with one language, curious about databases and networks, and ready to ask questions. "+
				"The internship lasts three to six months. We answer every application within two weeks, also when the answer is no."),
	)
}

var headlines = []string{
	"A small database engine written over one winter", "Why our queue got slower when we added workers",
	"Release notes: the 3.2 series", "Reading old floppy disks with a logic analyser",
	"What we learned from a year of canary releases", "The case for boring deployment scripts",
	"Measuring tail latency without fooling yourself", "A field guide to time zones",
}

func storyPayload(i int) *value.Map {
	return value.NewMap("title", headlines[i%len(headlines)], "url", fmt.Sprintf("https://news.example.org/stories/%d", 880+i),
		"author", []string{"R. Ortega", "", "M. Lind"}[i%3], "date_published", "2026-12-28T06:30:00Z")
}

func pricePayload(price string) *value.Map {
	return value.NewMap("title", "Two-person tent", "price", price, "in_stock", true, "url", "https://shop.example.com/tents/2p")
}

const (
	jobOptions = `{
  "url": "https://jobs.example.com/internships",
  "type": "html",
  "mode": "on_change",
  "expected_update_period_in_days": "3",
  "extract": {
    "title": { "css": "li.job h3", "value": "string(.)" },
    "url": { "css": "li.job a", "value": "@href" },
    "company": { "css": "li.job .company", "value": "string(.)" }
  }
}`
	priceOptions = `{
  "url": "https://shop.example.com/tents/2p",
  "type": "html",
  "mode": "all",
  "extract": {
    "title": { "css": "h1", "value": "string(.)" },
    "price": { "css": ".price", "value": "string(.)" }
  }
}`
	scoreOptions = `{
  "base_url": "http://127.0.0.1:11434/v1",
  "model": "local-model",
  "mode": "each",
  "prompt": "Score this job from 0 to 10 for a student who likes Go and databases.\n\n{{ title }} at {{ company }}\n{{ details.text }}",
  "output_schema": { "score": "integer", "reason": "string" }
}`
	pushOptions = `{
  "post_url": "https://push.example.com/alerts",
  "method": "post",
  "content_type": "json",
  "headers": { "Authorization": "Bearer {% credential ntfy_token %}" },
  "payload": { "title": "{{ title }}", "message": "{{ message | default: title }}" }
}`
	digestOptions = `{ "subject": "Your morning digest", "headline": "What happened since yesterday", "expected_receive_period_in_days": "2" }`
)

// fill invents three small automations and their history.
func (b *Backend) fill(old int) {
	now := time.Now()
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	b.creds["shop_key"] = ago(40 * 24 * time.Hour)
	b.creds["mail_archive"] = ago(3 * 24 * time.Hour)

	jobs := b.add("Internship board", "WebsiteAgent", "every_30m", web.Working, jobOptions)
	seen := b.add("New jobs only", "DeDuplicationAgent", "", web.Working, `{ "property": "{{ url }}", "lookback": 200 }`, jobs)
	score := b.add("Score against my profile", "LlmAgent", "", web.Working, scoreOptions, seen)
	good := b.add("Good matches", "TriggerAgent", "", web.Working,
		`{ "rules": [ { "type": "field>=value", "path": "$.score", "value": "7" } ], "keep_event": "true", "message": "{{ title }}: {{ reason }}" }`, score)
	tent := b.add("Tent price", "WebsiteAgent", "every_12h", web.Working, priceOptions)
	drop := b.add("Price under 150", "TriggerAgent", "", web.Working,
		`{ "rules": [ { "type": "field<value", "path": "$.price", "value": "150" } ], "message": "{{ title }} is now {{ price }}" }`, tent)
	kettle := b.add("Kettle back in stock", "WebsiteAgent", "every_1h", web.Failing, priceOptions)
	push := b.add("Push to phone", "PostAgent", "", web.Working, pushOptions, good, drop, kettle)
	news := b.add("Tech news", "RssAgent", "every_1h", web.Working, `{ "url": [ "https://news.example.org/feed.xml", "https://blog.example.net/atom.xml" ], "clean": "true" }`)
	digest := b.add("Morning digest", "EmailDigestAgent", "7am", web.Working, digestOptions, news, score)
	conf := b.add("Conference deadlines", "WebsiteAgent", "every_1d", web.Working, jobOptions)
	b.add("Deploy finished", "WebhookAgent", "", web.Waiting, `{ "secret": "sample-secret", "expected_receive_period_in_days": 7, "payload_path": "$" }`)
	b.add("Library book reminders", "WebsiteAgent", "8am", web.Disabled, jobOptions)
	b.add("Rain today?", "WeatherAgent", "midnight", web.Unsupported, `{ "type": "Agents::WeatherAgent", "name": "Rain today?", "options": { "location": "42.36,-71.05", "api_key": "put-your-key-here" }, "schedule": "midnight" }`)

	for _, a := range b.agents {
		if a.Type == "WebhookAgent" {
			a.Address = fmt.Sprintf("/users/1/web_requests/%d/7f3a9c51d2e84b06a1c7", a.ID)
		}
	}
	jobs.MemorySize, seen.MemorySize, news.MemorySize = 2310, 9400, 18200
	jobs.Hosts, push.Hosts, score.Hosts = []string{"jobs.example.com"}, []string{"push.example.com"}, []string{"127.0.0.1:11434"}
	jobs.NextRun, tent.NextRun, kettle.NextRun = now.Add(11*time.Minute), now.Add(5*time.Hour), now.Add(37*time.Minute)
	news.NextRun, digest.NextRun, conf.NextRun = now.Add(24*time.Minute), now.Add(16*time.Hour), now.Add(9*time.Hour)

	scenario := func(name, text string, members ...*sampleAgent) {
		id := b.nextID()
		b.scenarios[id] = &web.ScenarioView{GUID: fmt.Sprintf("sample-%d", id),
			ScenarioRow: web.ScenarioRow{ID: id, Name: name, Description: text, Created: ago(60 * 24 * time.Hour), Updated: ago(9 * 24 * time.Hour)}}
		for _, a := range members {
			a.Scenarios = append(a.Scenarios, web.Ref{ID: id, Name: name})
		}
	}
	scenario("Job alerts", "Finds internships, scores them and pushes the good ones.", jobs, seen, score, good, push)
	scenario("Price alerts", "Watches a few shops.", tent, drop, kettle, push)
	scenario("News digest", "One email every morning.", news, digest)
	for _, s := range b.scenarios {
		if s.Name == "Price alerts" {
			s.Colours = web.Colours{Bg: "#3d8b6e", Fg: "#fff"}
		}
		if s.Name == "Job alerts" {
			s.Colours = web.Colours{Bg: "#5BC0DE", Fg: "#FFFFFF"} // Huginn's default
		}
	}

	// Old news, only to have many pages.
	for i := range old {
		b.emit(news.ID, 0, ago(24*time.Hour+time.Duration(old-i)*7*time.Minute), storyPayload(i))
	}

	r := b.ran(conf, ago(15*time.Hour), 640*time.Millisecond)
	r.HTTPStatus, r.Warning = 200, "Nothing matched “title”"
	r.Matches = []web.Match{{Name: "title", Count: 0}, {Name: "url", Count: 0}, {Name: "company", Count: 0}}
	r.log(600*time.Millisecond, agent.Warn, "Nothing matched “title”")

	for i := 60; i > 0; i-- {
		at := ago(time.Duration(i)*30*time.Minute - 19*time.Minute)
		r := b.ran(jobs, at, time.Duration(380+i*7)*time.Millisecond)
		r.HTTPStatus = 200
		r.Matches = []web.Match{{Name: "title", Count: 24}, {Name: "url", Count: 24}, {Name: "company", Count: 24}}
		r.log(20*time.Millisecond, agent.Info, "GET https://jobs.example.com/internships")
		r.log(350*time.Millisecond, agent.Info, "200 OK, 48.2 kB, text/html; charset=utf-8")
		if i == 21 {
			r.Status, r.HTTPStatus, r.Matches, r.CanRetry = web.RunFailed, 503, nil, true
			r.Error = "Failed: status 503"
			r.log(360*time.Millisecond, agent.Error, r.Error)
			continue
		}
		if i%9 != 1 {
			r.log(370*time.Millisecond, agent.Info, "Nothing new")
			continue
		}
		b.jobRun(r, i/9, seen, score, good, push, digest)
	}

	for i, price := range []string{"189.00", "189.00", "149.00", "129.00"} {
		at := ago(time.Duration(4-i)*12*time.Hour - 5*time.Hour)
		r := b.ran(tent, at, 290*time.Millisecond)
		r.HTTPStatus, r.Matches = 200, []web.Match{{Name: "title", Count: 1}, {Name: "price", Count: 1}}
		e := b.emit(tent.ID, r.ID, at.Add(300*time.Millisecond), pricePayload(price))
		t := b.ran(drop, at.Add(time.Second), 2*time.Millisecond, e.id)
		if price < "150" {
			m := b.emit(drop.ID, t.ID, at.Add(time.Second), value.NewMap("message", "Two-person tent is now "+price, "price", price), e.id)
			p := b.ran(push, at.Add(2*time.Second), 180*time.Millisecond, m.id)
			p.HTTPStatus = 200
		}
	}

	for i := 5; i > 0; i-- {
		r := b.ran(kettle, ago(time.Duration(i)*time.Hour-23*time.Minute), 510*time.Millisecond)
		r.HTTPStatus = 200
		r.Matches = []web.Match{{Name: "title", Count: 3}, {Name: "price", Count: 2}}
		r.log(30*time.Millisecond, agent.Info, "GET https://shop.example.com/kettles")
		r.log(470*time.Millisecond, agent.Info, "200 OK, 91.7 kB, text/html; charset=utf-8")
		r.Status, r.CanRetry = web.RunFailed, true
		r.Error = "Got an uneven number of matches for Kettle back in stock: title matched 3, price matched 2"
		r.log(500*time.Millisecond, agent.Error, r.Error)
		if i == 5 {
			kettle.Since = r.Started
		}
	}

	for i := 6; i > 0; i-- {
		at := ago(time.Duration(i)*time.Hour - 36*time.Minute)
		r := b.ran(news, at, 820*time.Millisecond)
		r.HTTPStatus = 200
		r.log(400*time.Millisecond, agent.Info, "https://news.example.org/feed.xml: 30 entries")
		r.log(800*time.Millisecond, agent.Info, "https://blog.example.net/atom.xml: 12 entries")
		for j := range i % 3 {
			b.emit(news.ID, r.ID, at.Add(time.Second), storyPayload(old+i*3+j))
		}
	}
	slices.SortStableFunc(b.events, func(x, y *sampleEvent) int { return x.at.Compare(y.at) })
	b.renumber()
}

// jobRun plays one new job through the whole chain.
func (b *Backend) jobRun(r *sampleRun, n int, seen, score, good, push, digest *sampleAgent) {
	at := r.Started.Add(400 * time.Millisecond)
	r.log(370*time.Millisecond, agent.Info, "2 new jobs")
	for k := range 2 {
		job := jobPayload(n*2 + k)
		e := b.emit(r.Agent.ID, r.ID, at, job)
		s := b.ran(seen, at.Add(100*time.Millisecond), time.Millisecond, e.id)
		f := b.emit(seen.ID, s.ID, at.Add(101*time.Millisecond), job, e.id)
		m := b.ran(score, at.Add(200*time.Millisecond), 4200*time.Millisecond, f.id)
		m.HTTPStatus = 200
		m.log(4*time.Second, agent.Info, "The model answered with valid JSON")
		points := []int{8, 4}[k]
		scored := job.Clone()
		scored.Set("score", points)
		scored.Set("reason", []string{"Go, small team, mentoring is described", "Mostly support work"}[k])
		g := b.emit(score.ID, m.ID, at.Add(4500*time.Millisecond), scored, f.id)
		t := b.ran(good, at.Add(4600*time.Millisecond), time.Millisecond, g.id)
		b.ran(digest, at.Add(4600*time.Millisecond), time.Millisecond, g.id)
		if points < 7 {
			continue
		}
		msg := scored.Clone()
		msg.Set("message", fmt.Sprintf("%s: %s", value.ToS(job.Get("title")), value.ToS(scored.Get("reason"))))
		h := b.emit(good.ID, t.ID, at.Add(4601*time.Millisecond), msg, g.id)
		p := b.ran(push, at.Add(4700*time.Millisecond), 160*time.Millisecond, h.id)
		p.HTTPStatus = 200
		p.log(150*time.Millisecond, agent.Info, "POST https://push.example.com/alerts answered 200")
	}
}

// renumber gives events ids in the order of their time, as a real server would.
func (b *Backend) renumber() {
	ids := make(map[int64]int64, len(b.events))
	for _, e := range b.events {
		ids[e.id] = b.nextID()
	}
	swap := func(list []int64) {
		for i, id := range list {
			list[i] = ids[id]
		}
	}
	for _, e := range b.events {
		e.id = ids[e.id]
		swap(e.causes)
		swap(e.effects)
	}
	for _, r := range b.runs {
		swap(r.made)
		swap(r.inputs)
	}
	for _, a := range b.agents {
		slices.SortFunc(a.runs, func(x, y int64) int { return b.runs[x].Started.Compare(b.runs[y].Started) })
		run := make([]int64, len(a.runs))
		copy(run, a.runs)
		slices.Sort(run)
		// Keep ids and times in the same order.
		moved := make([]*sampleRun, len(run))
		for i, id := range a.runs {
			moved[i] = b.runs[id]
		}
		old := make(map[int64]int64, len(run))
		for i, r := range moved {
			old[r.ID] = run[i]
			r.ID = run[i]
			b.runs[r.ID] = r
			a.LastRun = r.Started
		}
		for _, e := range b.events {
			if e.agent == a.ID && e.run != 0 {
				e.run = old[e.run]
			}
		}
		a.runs = run
	}
}
