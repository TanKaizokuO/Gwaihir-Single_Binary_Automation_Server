package app

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/secret"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/value"
)

// This file reads what the options of an agent say about hosts and secrets.

func shortType(kind string) string { return strings.TrimPrefix(kind, "Agents::") }

// pretty writes options as they are stored and shown.
func pretty(m *value.Map) string {
	if m.Len() == 0 {
		return "{}"
	}
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(value.Dump(m)), "", "  "); err != nil {
		return value.Dump(m)
	}
	return b.String()
}

// fillSecret gives the options of a webhook or feed without a secret a random
// one, and reports whether it did.
func fillSecret(kind string, options *value.Map) (key string, filled bool) {
	switch shortType(kind) {
	case "WebhookAgent":
		if agent.Present(options.Get("secret")) {
			return "secret", false
		}
		options.Set("secret", secret.NewToken())
		return "secret", true
	case "DataOutputAgent":
		if v := options.Get("secrets"); agent.Present(v) {
			list, isList := v.([]any)
			if !isList || slices.ContainsFunc(list, agent.Present) {
				return "secrets", false
			}
		}
		options.Set("secrets", []any{secret.NewToken()})
		return "secrets", true
	}
	return "", false
}

// anyHost stands for addresses that are put together from events.
const anyHost = "any host that its events name"

var (
	hostOf = regexp.MustCompile(`^(?i)\s*https?://([^/?#\s]*)`)
	// addressKeys are the options that hold the addresses a type asks for.
	addressKeys = map[string][]string{
		"WebsiteAgent":    {"url", "url_from_event"},
		"RssAgent":        {"url"},
		"PostAgent":       {"post_url"},
		"LlmAgent":        {"base_url"},
		"DataOutputAgent": {"push_hubs"},
	}
)

// hosts lists the outside hosts that an agent with these options contacts.
func hosts(kind string, options *value.Map) []string {
	var out []string
	add := func(h string) {
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	for _, key := range addressKeys[shortType(kind)] {
		list, isList := options.Get(key).([]any)
		if !isList {
			list = []any{options.Get(key)}
		}
		for _, v := range list {
			text, _ := v.(string)
			m := hostOf.FindStringSubmatch(text)
			switch {
			case strings.TrimSpace(text) == "":
			case m == nil || strings.Contains(m[1], "{"):
				if strings.Contains(text, "{") {
					add(anyHost)
				}
			default:
				add(strings.ToLower(m[1][strings.LastIndexByte(m[1], '@')+1:]))
			}
		}
	}
	if strings.Contains(value.Dump(options), "uri_expand") {
		add(anyHost)
	}
	return out
}

var secretKey = regexp.MustCompile(`(?i)(pass(word|wd|phrase)?|secret|token|api[_-]?key|authorization|basic_auth|cookie)$`)

// likelySecrets lists the options that look like secrets written in the clear.
// The secret of an agent's own address belongs there and is left out.
func likelySecrets(kind string, options *value.Map) []string {
	var out []string
	own := agentHasAddress(kind)
	var walk func(path, key string, v any)
	walk = func(path, key string, v any) {
		switch x := v.(type) {
		case *value.Map:
			for _, k := range x.Keys() {
				if own && path == "" && (k == "secret" || k == "secrets") {
					continue
				}
				walk(strings.TrimPrefix(path+"."+k, "."), k, x.Get(k))
			}
		case []any:
			for i, e := range x {
				walk(path+"["+strconv.Itoa(i)+"]", key, e)
			}
		case string:
			if secretKey.MatchString(key) && strings.TrimSpace(x) != "" && !strings.Contains(x, "{{") && !strings.Contains(x, "{%") {
				out = append(out, path)
			}
		}
	}
	walk("", "", options)
	return out
}

func agentHasAddress(kind string) bool {
	_, info, ok := agent.Lookup(kind)
	return ok && info.Web
}
