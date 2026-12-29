package web

import (
	"net/http"
	"strconv"
)

// pager holds the links between the pages of a list; empty ones are not shown.
type pager struct{ Newest, Newer, Older string }

// pageOf reads ?before=ID or ?after=ID.
func pageOf(r *http.Request) Page {
	p := Page{Before: queryID(r, "before"), After: queryID(r, "after"), Limit: pageSize}
	if p.Before > 0 {
		p.After = 0
	}
	return p
}

// newPager links to the rows around the ones shown, first to last. All other
// query values, such as filters, are kept.
func newPager(r *http.Request, first, last int64, older, newer bool) pager {
	link := func(name string, id int64) string {
		q := r.URL.Query()
		q.Del("before")
		q.Del("after")
		if name != "" {
			q.Set(name, strconv.FormatInt(id, 10))
		}
		if len(q) == 0 {
			return r.URL.Path
		}
		return r.URL.Path + "?" + q.Encode()
	}
	var p pager
	if newer && first > 0 {
		p.Newest, p.Newer = link("", 0), link("after", first)
	}
	if older && last > 0 {
		p.Older = link("before", last)
	}
	return p
}

func pagerFor[T any](r *http.Request, l Paged[T], id func(T) int64) pager {
	if len(l.Items) == 0 {
		return pager{}
	}
	return newPager(r, id(l.Items[0]), id(l.Items[len(l.Items)-1]), l.Older, l.Newer)
}
