// Package fetch is the only outbound HTTP client of the spike: it limits time,
// size and requests per host, and refuses addresses inside the network.
//
// Phase 0 code: throwaway.
package fetch

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"syscall"
	"time"
)

const (
	// ConnectTimeout bounds making a connection.
	ConnectTimeout = 10 * time.Second
	// PerHost is how many requests one remote host gets at once.
	PerHost = 4
	// MaxBody is the largest page, after decompression.
	MaxBody      = 10 << 20
	maxRedirects = 5
)

// Request is one outbound request.
type Request struct {
	Method     string
	URL        string
	Header     http.Header
	Body       []byte
	NoRedirect bool
	Insecure   bool // skip certificate verification
}

// Response is what came back.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
	// URL is the address after redirects.
	URL string
}

// ErrBlocked marks a request to an address that is not allowed.
var ErrBlocked = errors.New("address is not allowed")

// Client sends requests.
type Client struct {
	secure, insecure *http.Client

	mu    sync.Mutex
	hosts map[string]chan struct{}
}

// blockedRanges are refused besides what netip already classifies.
var blockedRanges = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // carrier NAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"), // 6to4
}

// Allowed reports whether an address is on the public internet.
func Allowed(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsMulticast() {
		return false
	}
	for _, p := range blockedRanges {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// New returns a client. With allowPrivate, addresses inside the network are
// reachable; tests need that.
func New(allowPrivate bool) *Client {
	dialer := &net.Dialer{Timeout: ConnectTimeout}
	if !allowPrivate {
		// Control sees the address that is about to be used, after DNS, for
		// the first request and for every redirect.
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !Allowed(ap.Addr()) {
				return fmt.Errorf("%w: %s", ErrBlocked, address)
			}
			return nil
		}
	}
	client := func(insecure bool) *http.Client {
		t := &http.Transport{
			Proxy:               nil, // proxy variables would get around the check
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: ConnectTimeout,
			MaxIdleConns:        100,
			IdleConnTimeout:     30 * time.Second,
			ForceAttemptHTTP2:   true,
		}
		if insecure {
			t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		}
		return &http.Client{Transport: t}
	}
	return &Client{secure: client(false), insecure: client(true), hosts: map[string]chan struct{}{}}
}

func (c *Client) slot(host string) chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.hosts[host]
	if s == nil {
		s = make(chan struct{}, PerHost)
		c.hosts[host] = s
	}
	return s
}

// Do sends a request and reads the whole answer.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	u, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("not an HTTP address: %q", r.URL)
	}
	slot := c.slot(u.Hostname())
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(r.Body))
	if err != nil {
		return nil, err
	}
	for k, v := range r.Header {
		req.Header[k] = v
	}
	client := c.secure
	if r.Insecure {
		client = c.insecure
	}
	one := *client
	one.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
		if r.NoRedirect {
			return http.ErrUseLastResponse
		}
		if len(via) > maxRedirects {
			return errors.New("too many redirects")
		}
		return nil
	}
	res, err := one.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxBody {
		return nil, fmt.Errorf("the page is larger than %d bytes", MaxBody)
	}
	return &Response{Status: res.StatusCode, Header: res.Header, Body: body, URL: res.Request.URL.String()}, nil
}
