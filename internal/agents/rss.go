package agents

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	netmail "net/mail"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/microcosm-cc/bluemonday"
	"github.com/mmcdole/gofeed"
	"github.com/mmcdole/gofeed/atom"
	ext "github.com/mmcdole/gofeed/extensions"
	feedjson "github.com/mmcdole/gofeed/json"
	"github.com/mmcdole/gofeed/rss"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/ianaindex"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/liquid"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// Rss is Huginn's RssAgent.
type Rss struct{}

func init() {
	agent.Register(agent.TypeInfo{
		Name: "RssAgent", Summary: "Reads RSS and Atom feeds and makes an event for each new item.",
		Schedule: true, Creates: true,
		DefaultSchedule: "every_1d",
		DefaultOptions:  `{"expected_update_period_in_days":5,"clean":false,"url":"https://github.com/huginn/huginn/commits/master.atom"}`,
	}, Rss{})
}

const rssRemembered = 500

var rssDefaultOrder = []any{
	[]any{"{{date_published}}", "time"},
	[]any{"{{last_updated}}", "time"},
}

// Validate is Huginn's validate_options for this type.
func (Rss) Validate(opts *value.Map) []agent.Problem {
	var out []agent.Problem
	add := func(field, message string) { out = append(out, agent.Problem{Field: field, Message: message}) }
	if !agent.Present(opts.Get("url")) {
		add("url", "url is required")
	}
	if v := opts.Get("expected_update_period_in_days"); !agent.Present(v) || int(value.ToF(v)) <= 0 {
		add("expected_update_period_in_days", "Please provide 'expected_update_period_in_days' to indicate how many days can pass without an update before this Agent is considered to not be working")
	}
	if v := opts.Get("remembered_id_count"); agent.Present(v) && int(value.ToF(v)) < 1 {
		add("remembered_id_count", "Please provide 'remembered_id_count' as a number bigger than 0 indicating how many IDs should be saved to distinguish between new and old IDs in RSS feeds. Delete option to use default (500).")
	}
	if v := opts.Get("user_agent"); agent.Present(v) {
		if _, ok := v.(string); !ok {
			add("user_agent", "user_agent must be a string")
		}
	}
	if v := opts.Get("disable_ssl_verification"); v != nil && v != "" && agent.Boolify(v) == nil {
		add("disable_ssl_verification", "if provided, disable_ssl_verification must be true or false")
	}
	if v := opts.Get("headers"); agent.Present(v) && agent.Map(v) == nil {
		add("headers", "if provided, headers must be a hash")
	}
	switch v := opts.Get("basic_auth").(type) {
	case nil:
	case []any:
		if len(v) != 2 {
			add("basic_auth", "bad value for basic_auth")
		}
	case string:
		if v != "" && !strings.ContainsAny(v, ":{") {
			add("basic_auth", "bad value for basic_auth")
		}
	default:
		add("basic_auth", "bad value for basic_auth")
	}
	if v := opts.Get("force_encoding"); agent.Present(v) {
		if s, ok := v.(string); !ok {
			add("force_encoding", "force_encoding must be a string")
		} else if !strings.Contains(s, "{") && rssEncoding(s) == nil {
			add("force_encoding", fmt.Sprintf("Unknown encoding: %q", s))
		}
	}
	if message := rssCheckOrder(opts.Get("events_order")); message != "" {
		add("events_order", message)
	}
	return out
}

// rssCheckOrder is Huginn's validate_events_order.
func rssCheckOrder(v any) string {
	if v == nil {
		return ""
	}
	list, ok := v.([]any)
	if !ok {
		return "events_order must be an array of arrays"
	}
	for _, tuple := range list {
		expression, kind, desc := rssTuple(tuple)
		if _, ok := expression.(string); !ok {
			return "first element of each events_order tuple must be a Liquid template"
		}
		switch kind {
		case nil, "string", "number", "time":
		default:
			return "second element of each events_order tuple must be string, number or time"
		}
		if desc != nil && agent.Boolify(desc) == nil {
			return "third element of each events_order tuple must be a boolean value"
		}
	}
	return ""
}

func rssTuple(tuple any) (expression, kind, desc any) {
	t, ok := tuple.([]any)
	if !ok {
		return tuple, nil, nil
	}
	t = append(slices.Clone(t), nil, nil, nil)
	return t[0], t[1], t[2]
}

// Run reads every feed. A feed that fails is logged and the others are still
// read.
func (Rss) Run(ctx context.Context, in agent.Input) (agent.Output, error) {
	var out agent.Output
	if in.Trigger != agent.Check {
		return out, nil
	}
	opts, err := agent.Interpolate(ctx, in.Options, in.Env.Scope)
	if err != nil {
		return out, err
	}
	var urls []string
	switch v := opts.Get("url").(type) {
	case nil:
	case []any:
		for _, u := range v {
			urls = append(urls, agent.Str(u))
		}
	default:
		urls = []string{agent.Str(v)}
	}

	var found []*value.Map
	for _, url := range urls {
		payloads, err := rssRead(ctx, in, opts, url)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return out, ctxErr
		}
		if err != nil {
			in.Env.Logf(agent.Error, "Failed to fetch %s with message '%v'", url, err)
			continue
		}
		found = append(found, payloads...)
	}
	if found, err = rssSort(ctx, in, found); err != nil {
		return out, err
	}

	memory := value.NewMap()
	if len(in.Memory) > 0 {
		v, err := value.Decode(in.Memory)
		if err != nil {
			return out, fmt.Errorf("cannot read the memory: %w", err)
		}
		if m := agent.Map(v); m != nil {
			memory = m
		}
	}
	old, _ := memory.Get("seen_ids").([]any)
	seen := make([]string, len(old))
	for i, id := range old {
		seen[i] = agent.Str(id)
	}
	remembered := rssRemembered
	if v := in.Options.Get("remembered_id_count"); agent.Present(v) {
		remembered = max(int(value.ToF(v)), 0)
	}
	limit := int(value.ToF(opts.Get("max_events_per_run")))

	var selected []*value.Map
	for i, payload := range found {
		id := agent.Str(payload.Get("id"))
		if slices.Contains(seen, id) {
			continue
		}
		seen = slices.Insert(seen, 0, id)
		if len(seen) > remembered {
			seen = seen[:remembered]
		}
		// As upstream, an item beyond the limit counts as seen all the same.
		if limit <= 0 || i < limit {
			selected = append(selected, payload)
		}
	}
	for i, payload := range selected {
		if agent.IsTrue(opts.Get("include_sort_info")) {
			payload.Set("sort_info", value.NewMap("position", i+1, "count", len(selected)))
		}
		out.Events = append(out.Events, agent.NewEvent{Payload: payload})
	}

	ids := make([]any, len(seen))
	for i, id := range seen {
		ids[i] = id
	}
	memory.Set("seen_ids", ids)
	out.Memory = json.RawMessage(value.Dump(memory))
	in.Env.Logf(agent.Info, "Fetched %s and created %d event(s).", rssSentence(urls), len(selected))
	return out, nil
}

func rssSentence(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	case 2:
		return words[0] + " and " + words[1]
	}
	return strings.Join(words[:len(words)-1], ", ") + ", and " + words[len(words)-1]
}

// rssRead fetches one feed and turns its items into payloads.
func rssRead(ctx context.Context, in agent.Input, opts *value.Map, url string) ([]*value.Map, error) {
	header, err := requestHeader(opts)
	if err != nil {
		return nil, err
	}
	address := url
	if agent.IsTrue(opts.Get("disable_url_encoding")) {
		u, err := pageAddress(url, true)
		if err != nil {
			return nil, err
		}
		address = u.String()
	}
	res, err := in.Env.Fetch(ctx, fetch.Request{
		URL:        address,
		Header:     header,
		NoRedirect: agent.IsTrue(opts.Get("disable_redirect_follow")),
		Insecure:   agent.IsTrue(in.Options.Get("disable_ssl_verification")),
	})
	if err != nil {
		return nil, err
	}
	if res.Status < 200 || res.Status > 299 {
		return nil, fmt.Errorf("status %d", res.Status)
	}
	body := res.Body
	if agent.Str(opts.Get("unzip")) == "gzip" {
		if plain, err := rssGunzip(body); err != nil {
			in.Env.Logf(agent.Warn, "%s: %v", url, err)
		} else {
			body = plain
		}
	}
	force := ""
	if v := opts.Get("force_encoding"); agent.Present(v) {
		force = agent.Str(v)
	}
	if body, err = rssDecode(body, res.Header.Get("Content-Type"), force); err != nil {
		return nil, err
	}

	parser := gofeed.NewParser()
	parser.KeepOriginalFeed = true
	feed, err := parser.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	m := &rssMapper{clean: agent.IsTrue(opts.Get("clean")), podcast: rssPodcast.Match(body)}
	var info *value.Map
	var items []*value.Map
	switch f := feed.OriginalFeed().(type) {
	case *rss.Feed:
		info = m.rssFeed(f)
		for _, item := range f.Items {
			items = append(items, m.rssItem(item))
		}
	case *atom.Feed:
		info = m.atomFeed(f)
		for _, entry := range f.Entries {
			items = append(items, m.atomEntry(entry))
		}
	case *feedjson.Feed:
		info = m.jsonFeed(f)
		for _, item := range f.Items {
			items = append(items, m.jsonItem(item))
		}
	default:
		return nil, fmt.Errorf("unknown kind of feed")
	}
	if !agent.IsTrue(opts.Get("include_feed_info")) {
		return items, nil
	}
	for i, item := range items {
		items[i] = value.NewMap("feed", info).Merge(item)
	}
	return items, nil
}

func rssGunzip(body []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(r, fetch.MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(out) > fetch.MaxBody {
		return nil, fmt.Errorf("the page is larger than %d bytes", fetch.MaxBody)
	}
	return out, nil
}

var (
	rssCharsetParam = regexp.MustCompile(`(?i);\s*charset\s*=\s*([^()<>@,;:\\"/\[\]?={}\s]+)`)
	rssTextType     = regexp.MustCompile(`(?i)^\s*(?:text/[^\s;]+|application/(?:[^\s;]+\+)?(?:xml|json))\s*(?:;|$)`)
	rssDeclEncoding = regexp.MustCompile(`^(\x{FEFF}?\s*<\?xml[^>]*?)\s+encoding\s*=\s*(?:'[^']*'|"[^"]*")`)
	rssPodcast      = regexp.MustCompile(`(?i)xmlns:itunes\s?=\s?["']http://www\.itunes\.com/dtds/podcast-1\.0\.dtd["']`)
)

func rssEncoding(name string) encoding.Encoding {
	if e, err := ianaindex.IANA.Encoding(name); err == nil && e != nil {
		return e
	}
	e, _ := charset.Lookup(name)
	return e
}

// rssDecode makes the body UTF-8 as Huginn does: force_encoding, then the
// charset of the response, then UTF-8 for a text type. Any other body is left
// for the XML parser to work out.
func rssDecode(body []byte, contentType, force string) ([]byte, error) {
	var enc encoding.Encoding
	switch {
	case force != "":
		if enc = rssEncoding(force); enc == nil {
			return nil, fmt.Errorf("unknown encoding: %q", force)
		}
	case rssCharsetParam.MatchString(contentType):
		if enc = rssEncoding(rssCharsetParam.FindStringSubmatch(contentType)[1]); enc == nil {
			enc = rssEncoding("utf-8")
		}
	case rssTextType.MatchString(contentType):
		enc = rssEncoding("utf-8")
	default:
		return body, nil
	}
	text, err := enc.NewDecoder().Bytes(body)
	if err != nil {
		return nil, err
	}
	text = bytes.ToValidUTF8(text, []byte("\uFFFD"))
	// The body is UTF-8 now, whatever its declaration says.
	return rssDeclEncoding.ReplaceAll(text, []byte("$1")), nil
}

// rssMapper turns parsed feeds into event fields as Huginn's feedjira
// extension does.
type rssMapper struct{ clean, podcast bool }

var rssPolicy = func() *bluemonday.Policy {
	p := bluemonday.UGCPolicy()
	p.RequireNoFollowOnLinks(false)
	p.AllowAttrs("class").Globally()
	p.SkipElementsContent("applet", "frameset", "iframe", "math", "noscript", "object", "script", "style", "svg", "template")
	return p
}()

func (m *rssMapper) fragment(s string) any {
	if s == "" {
		return nil
	}
	if m.clean && strings.TrimSpace(s) != "" {
		return rssPlainQuotes(rssPolicy.Sanitize(s))
	}
	return s
}

var rssTagOrQuote = regexp.MustCompile(`<[^>]*>|&#3[49];`)

// rssPlainQuotes undoes the sanitizer's escaping of ' and " outside tags.
// Huginn's sanitizer leaves them alone, and the codes would otherwise show in
// plain text mail and push messages.
func rssPlainQuotes(s string) string {
	return rssTagOrQuote.ReplaceAllStringFunc(s, func(m string) string {
		switch m {
		case "&#39;":
			return "'"
		case "&#34;":
			return `"`
		}
		return m
	})
}

// rssOpt is nil for a field the feed does not have.
func rssOpt(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func rssFirst(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func rssStrings(values []string) []any {
	out := []any{}
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// rssExt lists the values of an extension element, such as dc:creator.
func rssExt(e ext.Extensions, prefix, name string) []string {
	var out []string
	for _, x := range e[prefix][name] {
		if v := strings.TrimSpace(x.Value); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func rssExt1(e ext.Extensions, prefix, name string) string {
	if v := rssExt(e, prefix, name); len(v) > 0 {
		return v[0]
	}
	return ""
}

func rssAttr(e []ext.Extension, name string) string {
	for _, x := range e {
		if v := x.Attrs[name]; v != "" {
			return v
		}
	}
	return ""
}

// rssMedia is the address of media:thumbnail or media:content.
func rssMedia(e ext.Extensions) string {
	media := e["media"]
	for _, name := range []string{"thumbnail", "content"} {
		if u := rssAttr(media[name], "url"); u != "" {
			return u
		}
		for _, outer := range slices.Concat(media["group"], media["content"]) {
			if u := rssAttr(outer.Children[name], "url"); u != "" {
				return u
			}
		}
	}
	return ""
}

// rssPerson writes an author as "name <email> (uri)".
func rssPerson(name, email, uri string) string {
	var parts []string
	if name = strings.TrimSpace(name); name != "" {
		parts = append(parts, name)
	}
	if email = strings.TrimSpace(email); email != "" {
		parts = append(parts, "<"+email+">")
	}
	if uri = strings.TrimSpace(uri); uri != "" {
		parts = append(parts, "("+uri+")")
	}
	return strings.Join(parts, " ")
}

// rssAuthor splits an RSS author, which may hold a name, an address or both.
func rssAuthor(s string) string {
	if a, err := netmail.ParseAddress(s); err == nil {
		return rssPerson(a.Name, a.Address, "")
	}
	return rssPerson(s, "", "")
}

// rssDates keeps the oldest publish time and the newest update time.
func rssDates(published, updated []string) (datePublished, lastUpdated any) {
	var first, last time.Time
	for _, s := range published {
		if t, ok := rssTime(s); ok && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	for _, s := range updated {
		if t, ok := rssTime(s); ok && (last.IsZero() || t.After(last)) {
			last = t
		}
	}
	if last.IsZero() {
		last = first
	}
	format := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return t.Format("2006-01-02T15:04:05-07:00")
	}
	return format(first), format(last)
}

var rssZones = map[string]string{
	"UT": "+0000", "UTC": "+0000", "GMT": "+0000", "Z": "+0000",
	"EST": "-0500", "EDT": "-0400", "CST": "-0600", "CDT": "-0500",
	"MST": "-0700", "MDT": "-0600", "PST": "-0800", "PDT": "-0700",
	"BST": "+0100", "CET": "+0100", "CEST": "+0200", "IST": "+0530", "JST": "+0900",
}

var rssLayouts = func() []string {
	var out []string
	for _, day := range []string{"Mon, ", "Monday, ", ""} {
		for _, date := range []string{"2 Jan 2006", "2 January 2006", "2-Jan-06", "2 Jan 06"} {
			for _, clock := range []string{"15:04:05", "15:04"} {
				for _, zone := range []string{" -0700", " -07:00", ""} {
					out = append(out, day+date+" "+clock+zone)
				}
			}
		}
	}
	for _, sep := range []string{"T", " "} {
		for _, zone := range []string{"Z07:00", "Z0700", " -0700", " -07:00", ""} {
			out = append(out, "2006-01-02"+sep+"15:04:05"+zone, "2006-01-02"+sep+"15:04"+zone)
		}
	}
	return append(out, "2006-01-02", "Mon Jan _2 15:04:05 2006", "Mon Jan _2 15:04:05 -0700 2006", "January 2, 2006")
}()

// rssTime reads a date and keeps its offset. A date without one is in UTC.
func rssTime(s string) (time.Time, bool) {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return time.Time{}, false
	}
	if offset, ok := rssZones[fields[len(fields)-1]]; ok {
		fields[len(fields)-1] = offset
	}
	s = strings.Join(fields, " ")
	for _, layout := range rssLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func rssLink(href, rel, kind, hreflang, title, length string) *value.Map {
	link := value.NewMap()
	for _, a := range [][2]string{{"href", href}, {"rel", rel}, {"type", kind}, {"hreflang", hreflang}, {"title", title}, {"length", length}} {
		if a[1] != "" {
			link.Set(a[0], a[1])
		}
	}
	return link
}

// rssItemFields is what every kind of feed gives for an item.
type rssItemFields struct {
	id, url, title      string
	summary, content    string
	image               string
	hrefs               []string
	links               []any
	enclosure           *value.Map
	authors, categories []string
	published, updated  []string
}

// payload is Huginn's entry_data.
func (m *rssMapper) payload(f rssItemFields) *value.Map {
	id := f.id
	if id == "" {
		sum := md5.Sum([]byte(rssFirst(f.content, f.summary)))
		id = hex.EncodeToString(sum[:])
	}
	urls := []any{}
	for _, u := range append([]string{f.url}, f.hrefs...) {
		if u != "" && !slices.Contains(urls, any(u)) {
			urls = append(urls, u)
		}
	}
	if f.links == nil {
		f.links = []any{}
	}
	var enclosure any
	if f.enclosure != nil {
		enclosure = f.enclosure
	}
	published, updated := rssDates(f.published, f.updated)
	return value.NewMap(
		"id", id,
		"url", rssOpt(f.url),
		"urls", urls,
		"links", f.links,
		"title", rssOpt(f.title),
		"description", m.fragment(f.summary),
		"content", m.fragment(rssFirst(f.content, f.summary)),
		"image", rssOpt(f.image),
		"enclosure", enclosure,
		"authors", rssStrings(f.authors),
		"categories", rssStrings(f.categories),
		"date_published", published,
		"last_updated", updated,
	)
}

// rssNames lists the authors of an RSS channel or item.
func rssNames(e ext.Extensions, author, editor string) []string {
	names := slices.Concat([]string{author}, rssExt(e, "dc", "creator"), rssExt(e, "itunes", "author"), []string{editor})
	var out []string
	for _, n := range names {
		if n != "" {
			out = append(out, rssAuthor(n))
		}
	}
	return out
}

func (m *rssMapper) rssItem(item *rss.Item) *value.Map {
	e := item.Extensions
	f := rssItemFields{
		title:     item.Title,
		summary:   item.Description,
		content:   item.Content,
		image:     rssMedia(e),
		authors:   rssNames(e, item.Author, item.Custom["managingEditor"]),
		published: append([]string{item.PubDate, item.Custom["issued"]}, slices.Concat(rssExt(e, "dc", "date"), rssExt(e, "dcterms", "created"))...),
		updated:   rssExt(e, "dcterms", "modified"),
	}
	if item.GUID != nil {
		f.id = item.GUID.Value
	}
	if f.id == "" {
		f.id = rssExt1(e, "dc", "identifier")
	}
	for _, href := range item.Links {
		if href != "" {
			f.hrefs = append(f.hrefs, href)
			f.links = append(f.links, value.NewMap("href", href))
		}
	}
	f.url = rssExt1(e, "feedburner", "origLink")
	if f.url == "" && len(f.hrefs) > 0 {
		f.url = f.hrefs[0]
	}
	if enc := item.Enclosure; len(item.Enclosures) > 0 || enc != nil {
		if len(item.Enclosures) > 0 {
			enc = item.Enclosures[0]
		}
		f.enclosure = value.NewMap()
		for _, a := range [][2]string{{"url", enc.URL}, {"type", enc.Type}, {"length", enc.Length}} {
			if a[1] != "" {
				f.enclosure.Set(a[0], a[1])
			}
		}
		if f.image == "" && strings.HasPrefix(enc.Type, "image/") {
			f.image = enc.URL
		}
	}
	for _, c := range item.Categories {
		f.categories = append(f.categories, c.Value)
	}
	payload := m.payload(f)
	if m.podcast {
		itunes := e["itunes"]
		for _, a := range [][2]string{
			{"itunes_block", "block"}, {"itunes_closed_captioned", "isClosedCaptioned"},
			{"itunes_duration", "duration"}, {"itunes_explicit", "explicit"}, {"itunes_image", "image"},
			{"itunes_order", "order"}, {"itunes_subtitle", "subtitle"}, {"itunes_summary", "summary"},
		} {
			v := rssExt1(e, "itunes", a[1])
			if a[1] == "image" {
				v = rssAttr(itunes["image"], "href")
			}
			if strings.TrimSpace(v) != "" {
				payload.Set(a[0], v)
			}
		}
	}
	return payload
}

// rssFeedFields is Huginn's feed_data.
type rssFeedFields struct {
	id, kind, url, title, description, copyright, generator, icon string
	links                                                         []any
	authors                                                       []string
	published, updated                                            []string
}

func (f rssFeedFields) payload() *value.Map {
	if f.links == nil {
		f.links = []any{}
	}
	published, updated := rssDates(f.published, f.updated)
	return value.NewMap(
		"id", rssOpt(f.id),
		"type", f.kind,
		"url", rssOpt(f.url),
		"links", f.links,
		"title", rssOpt(f.title),
		"description", rssOpt(f.description),
		"copyright", rssOpt(f.copyright),
		"generator", rssOpt(f.generator),
		"icon", rssOpt(f.icon),
		"authors", rssStrings(f.authors),
		"date_published", published,
		"last_updated", updated,
	)
}

func (m *rssMapper) rssFeed(feed *rss.Feed) *value.Map {
	e := feed.Extensions
	f := rssFeedFields{
		kind:        "rss",
		title:       feed.Title,
		description: feed.Description,
		copyright:   feed.Copyright,
		generator:   feed.Generator,
		authors:     rssNames(e, "", feed.ManagingEditor),
		published:   append([]string{feed.PubDate}, rssExt(e, "dc", "date")...),
		updated:     []string{feed.LastBuildDate},
	}
	if feed.Image != nil {
		f.icon = feed.Image.URL
	}
	for _, href := range feed.Links {
		if href != "" {
			f.links = append(f.links, value.NewMap("href", href))
			f.url = rssFirst(f.url, href)
		}
	}
	info := f.payload()
	if !m.podcast {
		return info
	}
	itunes := e["itunes"]
	set := func(key string, v any) {
		if agent.Present(v) {
			info.Set(key, v)
		}
	}
	set("itunes_block", rssExt1(e, "itunes", "block"))
	var categories []any
	var walk func([]ext.Extension)
	walk = func(list []ext.Extension) {
		for _, c := range list {
			if text := c.Attrs["text"]; text != "" {
				categories = append(categories, text)
			}
			walk(c.Children["category"])
		}
	}
	walk(itunes["category"])
	set("itunes_categories", categories)
	set("itunes_complete", rssExt1(e, "itunes", "complete"))
	set("itunes_explicit", rssExt1(e, "itunes", "explicit"))
	set("itunes_image", rssAttr(itunes["image"], "href"))
	set("itunes_new_feed_url", rssExt1(e, "itunes", "new-feed-url"))
	var owners []any
	for _, o := range itunes["owner"] {
		child := func(name string) string {
			if c := o.Children[name]; len(c) > 0 {
				return c[0].Value
			}
			return ""
		}
		if owner := rssPerson(child("name"), child("email"), ""); owner != "" {
			owners = append(owners, owner)
		}
	}
	set("itunes_owners", owners)
	set("itunes_subtitle", rssExt1(e, "itunes", "subtitle"))
	if summary := rssExt1(e, "itunes", "summary"); summary != "" {
		set("itunes_summary", m.fragment(summary))
	}
	set("language", feed.Language)
	return info
}

// rssAtomLinks gives the links, their addresses and the entry's own address:
// the first alternate HTML link, or else the first link.
func rssAtomLinks(list []*atom.Link) (links []any, hrefs []string, url string) {
	alternate := ""
	for _, l := range list {
		link := rssLink(l.Href, l.Rel, l.Type, l.Hreflang, l.Title, l.Length)
		if link.Len() == 0 {
			continue
		}
		links = append(links, link)
		hrefs = append(hrefs, l.Href)
		if alternate == "" && l.Rel == "alternate" && (l.Type == "text/html" || l.Type == "") {
			alternate = l.Href
		}
	}
	if alternate == "" && len(hrefs) > 0 {
		alternate = hrefs[0]
	}
	return links, hrefs, alternate
}

func rssAtomAuthors(list []*atom.Person) []string {
	var out []string
	for _, p := range list {
		out = append(out, rssPerson(p.Name, p.Email, p.URI))
	}
	return out
}

func (m *rssMapper) atomEntry(entry *atom.Entry) *value.Map {
	f := rssItemFields{
		id:        entry.ID,
		title:     entry.Title,
		summary:   entry.Summary,
		image:     rssMedia(entry.Extensions),
		authors:   rssAtomAuthors(entry.Authors),
		published: []string{entry.Published},
		updated:   []string{entry.Updated},
	}
	if entry.Content != nil {
		f.content = entry.Content.Value
	}
	f.links, f.hrefs, f.url = rssAtomLinks(entry.Links)
	for _, c := range entry.Categories {
		f.categories = append(f.categories, c.Term)
	}
	return m.payload(f)
}

func (m *rssMapper) atomFeed(feed *atom.Feed) *value.Map {
	f := rssFeedFields{
		id:          feed.ID,
		kind:        "atom",
		title:       feed.Title,
		description: feed.Subtitle,
		copyright:   feed.Rights,
		icon:        feed.Icon,
		authors:     rssAtomAuthors(feed.Authors),
		updated:     []string{feed.Updated},
	}
	if feed.Generator != nil {
		f.generator = feed.Generator.Value
	}
	f.links, _, f.url = rssAtomLinks(feed.Links)
	return f.payload()
}

func rssJSONAuthors(one *feedjson.Author, list []*feedjson.Author) []string {
	if len(list) == 0 && one != nil {
		list = []*feedjson.Author{one}
	}
	var out []string
	for _, a := range list {
		out = append(out, rssPerson(a.Name, "", a.URL))
	}
	return out
}

func (m *rssMapper) jsonItem(item *feedjson.Item) *value.Map {
	f := rssItemFields{
		id:         item.ID,
		url:        item.URL,
		title:      item.Title,
		summary:    item.Summary,
		content:    rssFirst(item.ContentHTML, item.ContentText),
		image:      rssFirst(item.Image, item.BannerImage),
		authors:    rssJSONAuthors(item.Author, item.Authors),
		categories: item.Tags,
		published:  []string{item.DatePublished},
		updated:    []string{item.DateModified},
	}
	return m.payload(f)
}

func (m *rssMapper) jsonFeed(feed *feedjson.Feed) *value.Map {
	return rssFeedFields{
		kind:        "rss",
		url:         feed.HomePageURL,
		title:       feed.Title,
		description: feed.Description,
		icon:        feed.Icon,
		authors:     rssJSONAuthors(feed.Author, feed.Authors),
	}.payload()
}

// rssKey is one sort key of one event. text is what Ruby's to_s would give.
type rssKey struct {
	kind   string // "string", "number", "time" or "" for no value
	number float64
	time   time.Time
	text   string
}

func (a rssKey) compare(b rssKey) int {
	if a.kind == b.kind {
		switch a.kind {
		case "":
			return 0
		case "number":
			return cmp.Compare(a.number, b.number)
		case "time":
			return a.time.Compare(b.time)
		}
	}
	return strings.Compare(a.text, b.text)
}

// rssSort is Huginn's sort_events, with the RssAgent's default order. It keeps
// the order of events with equal keys.
func rssSort(ctx context.Context, in agent.Input, payloads []*value.Map) ([]*value.Map, error) {
	order, _ := in.Options.Get("events_order").([]any)
	if len(order) == 0 {
		order = rssDefaultOrder
	}
	type sortable struct {
		keys    []rssKey
		payload *value.Map
	}
	list := make([]sortable, len(payloads))
	for i, payload := range payloads {
		scope := withExtra(in.Env.Scope.With(payload, time.Time{}), map[string]any{"_index_": i})
		keys := make([]rssKey, len(order))
		for j, tuple := range order {
			expression, kind, _ := rssTuple(tuple)
			text, err := liquid.RenderString(ctx, agent.Str(expression), scope)
			if err != nil {
				return nil, err
			}
			key := rssKey{kind: "string", text: text}
			switch kind {
			case "number":
				n := value.ToF(text)
				key = rssKey{kind: "number", number: n, text: value.FormatFloat(n)}
			case "time":
				if strings.TrimSpace(text) == "" {
					key = rssKey{}
				} else if t, ok := rssTime(text); ok {
					key = rssKey{kind: "time", time: t, text: t.Format("2006-01-02 15:04:05 -0700")}
				} else {
					in.Env.Logf(agent.Error, "Cannot parse %q as time; treating it as string", text)
				}
			}
			keys[j] = key
		}
		list[i] = sortable{keys, payload}
	}
	slices.SortStableFunc(list, func(a, b sortable) int {
		for j, tuple := range order {
			c := a.keys[j].compare(b.keys[j])
			if _, _, desc := rssTuple(tuple); agent.IsTrue(desc) {
				c = -c
			}
			if c != 0 {
				return c
			}
		}
		return 0
	})
	out := make([]*value.Map, len(list))
	for i, s := range list {
		out[i] = s.payload
	}
	return out, nil
}
