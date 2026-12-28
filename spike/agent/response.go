package agent

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"

	sl "github.com/Notifuse/liquidgo/v5/liquid"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/spike/value"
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
	if n, err := strconv.Atoi(str(payload.Get("status"))); err == nil {
		r.status = n
	}
	if m := isMap(payload.Get("headers")); m != nil {
		for _, k := range m.Keys() {
			r.header.Set(k, str(m.Get(k)))
		}
	}
	r.url = str(payload.Get("url"))
	return r
}

func escape(s string) string { return url.QueryEscape(s) }
