package liquid

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"golang.org/x/net/idna"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/fetch"
)

// NormalizeURI is Huginn's normalize_uri: characters a URI cannot hold are
// percent-encoded and a non-ASCII host is written in its ASCII form.
func NormalizeURI(s string) (*url.URL, error) {
	// A host in other letters cannot be percent-encoded.
	if scheme, rest, ok := strings.Cut(s, "://"); ok {
		end := strings.IndexAny(rest, "/?#")
		if end < 0 {
			end = len(rest)
		}
		host := rest[:end]
		at := strings.LastIndexByte(host, '@') + 1
		if name, port, _ := strings.Cut(host[at:], ":"); !isASCII(name) {
			ascii, err := idna.Lookup.ToASCII(name)
			if err != nil {
				return nil, err
			}
			if port != "" {
				ascii += ":" + port
			}
			s = scheme + "://" + host[:at] + ascii + rest[end:]
		}
	}
	escaped := uriUnsafe.ReplaceAllStringFunc(s, func(m string) string {
		var b strings.Builder
		for _, c := range []byte(m) {
			const hex = "0123456789ABCDEF"
			b.Write([]byte{'%', hex[c>>4], hex[c&15]})
		}
		return b.String()
	})
	u, err := url.Parse(escaped)
	if err != nil {
		return nil, err
	}
	if p := u.Port(); p != "" && strconv.Itoa(defaultPorts[u.Scheme]) == p {
		u.Host = strings.TrimSuffix(u.Host, ":"+p)
	}
	if strings.ContainsAny(u.Host, "[]") && !strings.HasPrefix(u.Host, "[") {
		return nil, errors.New("bad host")
	}
	return u, nil
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

const expandLimit = 5

// Expander makes Scope.Expand, the uri_expand filter, from a fetch function
// such as Env.Fetch. As Huginn's, it follows up to five redirects with HEAD
// requests. An address that is not HTTP, or that redirects too often, is
// returned as it was; after a network error the last address is returned.
func Expander(do func(context.Context, fetch.Request) (*fetch.Response, error)) func(context.Context, string) string {
	return func(ctx context.Context, address string) string {
		u, err := NormalizeURI(address)
		if err != nil {
			return address
		}
		for range expandLimit {
			if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return u.String()
			}
			res, err := do(ctx, fetch.Request{Method: "HEAD", URL: u.String(), NoRedirect: true})
			if err != nil {
				return u.String()
			}
			switch res.Status {
			case 301, 302, 303, 307, 308:
				if location := res.Header.Get("Location"); location != "" {
					next, err := NormalizeURI(location)
					if err != nil {
						return u.String()
					}
					u = u.ResolveReference(next)
					continue
				}
			}
			return u.String()
		}
		return address
	}
}
