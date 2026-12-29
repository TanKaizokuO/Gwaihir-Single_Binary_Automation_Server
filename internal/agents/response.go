package agents

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	sl "github.com/Notifuse/liquidgo/v5/liquid"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// response is _response_ in a template.
type response struct {
	status int
	header http.Header
	url    string
}

// LiquidGet gives status, headers and url.
func (r *response) LiquidGet(_ *sl.Context, key string) (any, bool, error) {
	switch key {
	case "status":
		if r.status == 0 { // an event without one
			return nil, true, nil
		}
		return r.status, true, nil
	case "headers":
		return headers(r.header), true, nil
	case "url":
		return r.url, true, nil
	}
	return nil, false, nil
}

// headers is looked up without regard to case, and _ stands for -.
type headers http.Header

func (h headers) LiquidGet(_ *sl.Context, key string) (any, bool, error) {
	v := http.Header(h).Values(strings.ReplaceAll(key, "_", "-"))
	if len(v) == 0 {
		return nil, true, nil
	}
	return strings.Join(v, ", "), true, nil
}

// responseFromEvent is _response_ for data_from_event.
func responseFromEvent(payload *value.Map) *response {
	r := &response{header: http.Header{}}
	if n, err := strconv.Atoi(agent.Str(payload.Get("status"))); err == nil {
		r.status = n
	}
	if m := agent.Map(payload.Get("headers")); m != nil {
		for _, k := range m.Keys() {
			r.header.Set(k, agent.Str(m.Get(k)))
		}
	}
	r.url = agent.Str(payload.Get("url"))
	return r
}

func escape(s string) string { return url.QueryEscape(s) }
