package webdev

import (
	"fmt"
	"slices"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
)

// samples are other sets of agents, to see the map in every shape. They have
// little history; the usual sample is the one to look at everything else.
var samples = map[string]func(*Backend){
	"digest": (*Backend).fillDigest,
	"one":    (*Backend).fillOne,
	"shapes": (*Backend).fillShapes,
	"many":   (*Backend).fillMany,
	"down":   (*Backend).fillDown,
}

// Samples names the sets that Options.Sample takes.
func Samples() []string {
	var names []string
	for n := range samples {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// group puts agents into a new scenario.
func (b *Backend) group(name string, members ...*sampleAgent) {
	id := b.nextID()
	then := time.Now().Add(-9 * 24 * time.Hour)
	b.scenarios[id] = &web.ScenarioView{GUID: fmt.Sprintf("sample-%d", id),
		ScenarioRow: web.ScenarioRow{ID: id, Name: name, Created: then, Updated: then}}
	for _, a := range members {
		a.Scenarios = append(a.Scenarios, web.Ref{ID: id, Name: name})
	}
}

// busy gives an agent a run every so often in the last day, some with events.
func (b *Backend) busy(a *sampleAgent, every time.Duration, made func(i int) int) {
	n := int(24 * time.Hour / every)
	for i := range n {
		at := time.Now().Add(-time.Duration(n-i)*every + every/3)
		r := b.ran(a, at, time.Duration(300+i*13%400)*time.Millisecond)
		for k := range made(i) {
			b.emit(a.ID, r.ID, at.Add(time.Second), storyPayload(i*5+k))
		}
	}
	a.NextRun = time.Now().Add(every / 3)
}

// fails makes the latest run of an agent fail.
func (b *Backend) fails(a *sampleAgent, why string) {
	r := b.ran(a, time.Now().Add(-4*time.Minute), 480*time.Millisecond)
	r.Status, r.Error, r.CanRetry = web.RunFailed, why, true
	a.State, a.Since = web.Failing, time.Now().Add(-3*time.Hour)
}

func (b *Backend) settled() {
	slices.SortStableFunc(b.events, func(x, y *sampleEvent) int { return x.at.Compare(y.at) })
	b.renumber()
}

func (b *Backend) fillDigest() {
	feeds := b.add("News feeds", "RssAgent", "every_30m", web.Working, `{ "url": [ "https://news.example.org/feed.xml" ] }`)
	once := b.add("Each story once", "DeDuplicationAgent", "", web.Working, `{ "property": "{{ url }}" }`, feeds)
	title := b.add("Title and link", "EventFormattingAgent", "", web.Working, `{ "instructions": { "message": "{{ title }}" }, "mode": "clean" }`, once)
	mail := b.add("Morning mail", "EmailDigestAgent", "7am", web.Working, digestOptions, title)
	b.group("Tech news digest", feeds, once, title, mail)
	b.busy(feeds, 30*time.Minute, func(i int) int { return []int{0, 2, 1, 0, 0, 3, 1}[i%7] })
	for _, e := range slices.Clone(b.events) {
		if e.id%5 == 0 {
			continue // seen before
		}
		r := b.ran(once, e.at.Add(time.Second), time.Millisecond, e.id)
		f := b.emit(once.ID, r.ID, e.at.Add(time.Second), e.payload, e.id)
		t := b.ran(title, e.at.Add(2*time.Second), time.Millisecond, f.id)
		b.emit(title.ID, t.ID, e.at.Add(2*time.Second), value.NewMap("title", e.payload.Get("title"), "url", e.payload.Get("url")), f.id)
	}
	b.ran(mail, time.Now().Add(-5*time.Hour), 900*time.Millisecond)
	mail.NextRun = time.Now().Add(19 * time.Hour)
	b.settled()
}

func (b *Backend) fillOne() {
	a := b.add("Tent price", "WebsiteAgent", "every_1h", web.Working, priceOptions)
	b.busy(a, time.Hour, func(i int) int { return i % 4 / 3 })
	b.settled()
}

// fillShapes has a loop, an agent that feeds itself, forks, a control link,
// agents on their own and names that are too long.
func (b *Backend) fillShapes() {
	page := b.add("Municipal swimming pool opening hours and exceptional closures, checked every morning", "WebsiteAgent", "every_1h", web.Working, jobOptions)
	again := b.add("Look at the next page", "WebsiteAgent", "", web.Working, jobOptions, page)
	page.sources = append(page.sources, again.ID)
	pick := b.add("Donaudampfschifffahrtsgesellschaftskapitän", "TriggerAgent", "", web.Working, `{}`, page, again)
	pick.sources = append(pick.sources, pick.ID)
	short := b.add("Short", "EventFormattingAgent", "", web.Working, `{}`, pick)
	ask := b.add("Ask the model", "LlmAgent", "", web.Working, scoreOptions, pick)
	feed := b.add("My own feed", "DataOutputAgent", "", web.Disabled, `{}`, short, ask, page)
	mail := b.add("Mail to me", "EmailAgent", "", web.Working, `{}`, short, ask)
	hook := b.add("Door bell", "WebhookAgent", "", web.Waiting, `{}`)
	hook.Address = fmt.Sprintf("/users/1/web_requests/%d/7f3a9c51d2e84b06a1c7", hook.ID)
	alone := b.add("Rain today?", "WeatherAgent", "midnight", web.Unsupported, `{ "type": "Agents::WeatherAgent" }`)
	stop := b.add("Stop at night", "TriggerAgent", "", web.Working, `{}`)
	stop.Controls = []web.AgentRow{page.AgentRow}
	b.group("Swimming pool and its many exceptions in summer", page, again, pick, short, ask, feed, mail)
	b.group("Odds and ends", hook, alone)
	b.busy(page, 30*time.Minute, func(i int) int { return i % 3 })
	b.busy(pick, time.Hour, func(i int) int { return i * 60 / 23 })
	pick.NextRun = time.Time{}
	b.settled()
}

// fillMany has 60 agents in ten scenarios of many shapes.
func (b *Backend) fillMany() {
	kinds := []string{"WebsiteAgent", "DeDuplicationAgent", "TriggerAgent", "EventFormattingAgent", "PostAgent", "EmailDigestAgent"}
	topics := []string{"Concerts", "Second-hand bikes", "Flat hunting", "Library", "Weather warnings", "Releases", "Train delays", "Recipes", "Grants", "Exhibitions"}
	words := []string{"page", "once each", "worth a look", "as a message", "to the phone", "weekly mail"}
	for t, topic := range topics {
		var made []*sampleAgent
		for i, kind := range kinds {
			schedule := ""
			if i == 0 || i == 5 {
				schedule = "every_1h"
			}
			a := b.add(topic+": "+words[i], kind, schedule, web.Working, `{}`)
			if i > 0 {
				a.sources = []int64{made[(i-1)-(t+i)%2*min(i-1, 1)].ID}
			}
			made = append(made, a)
		}
		b.group(topic, made...)
		b.busy(made[0], time.Hour, func(i int) int { return (i + t) % (t + 1) % 5 })
		if t%4 == 1 {
			b.fails(made[0], "Failed: status 503")
		}
		if t%5 == 2 {
			made[4].State = web.Disabled
		}
	}
	b.settled()
}

func (b *Backend) fillDown() {
	push := b.add("Push to phone", "PostAgent", "", web.Working, pushOptions)
	b.creds["ntfy_token"] = time.Now()
	for i, name := range []string{"Kettle", "Bicycle", "Desk lamp", "Winter coat", "Radio"} {
		a := b.add(name+" back in stock", "WebsiteAgent", "every_1h", web.Working, priceOptions)
		push.sources = append(push.sources, a.ID)
		b.busy(a, time.Hour, func(k int) int { return (k + i) % 9 / 8 })
		b.fails(a, "Get \"https://shop.example.com/"+name+"\": dial tcp: lookup shop.example.com: no such host")
	}
	b.fails(push, "Failed: status 401")
	b.settled()
}
