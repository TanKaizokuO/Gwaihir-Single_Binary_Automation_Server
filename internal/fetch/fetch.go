// Package fetch is the only outbound HTTP client: it limits time, size,
// redirects and requests per host, and refuses addresses inside the network
// unless they are on the allow list.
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
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// ConnectTimeout bounds making a connection.
	ConnectTimeout = 10 * time.Second
	// TotalTimeout bounds a whole request, redirects and body included, when
	// the Request sets no limit of its own.
	TotalTimeout = 60 * time.Second
	// PerHost is how many requests one remote host gets at once.
	PerHost = 4
	// MaxBody is the largest page, after decompression.
	MaxBody       = 10 << 20
	maxRedirects  = 5
	maxHeader     = 1 << 20
	maxRetryAfter = 24 * time.Hour
)

// Request is one outbound request.
type Request struct {
	Method     string
	URL        string
	Header     http.Header
	Body       []byte
	NoRedirect bool
	Insecure   bool // skip certificate verification
	// Timeout replaces TotalTimeout. The context can only shorten it.
	Timeout time.Duration
	// SafeInDryRun marks a request that changes nothing at the other end
	// although it is not a GET, and that the user asked a dry run to make. The
	// client ignores it; whoever carries out dry runs reads it.
	SafeInDryRun bool
}

// Response is what came back.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
	// URL is the address after redirects.
	URL string
	// RetryAfter is how long the server asked to be left alone, or 0.
	RetryAfter time.Duration
}

var (
	// ErrBlocked marks a request to an address that is not allowed.
	ErrBlocked = errors.New("address is not allowed")
	// ErrTooLarge marks an answer larger than MaxBody.
	ErrTooLarge = errors.New("the page is too large")
	// ErrRedirect marks a redirect that was not followed.
	ErrRedirect = errors.New("redirect refused")
)

// Client sends requests. It is safe for concurrent use.
type Client struct {
	allowPrivate     bool
	allow            atomic.Pointer[allowList]
	secure, insecure *http.Client
	transports       []*http.Transport

	mu    sync.Mutex
	hosts map[string]*hostSlots
}

type hostSlots struct {
	free  chan struct{}
	users int // requests holding or waiting for a slot
}

// New returns a client. With allowPrivate, addresses inside the network are
// reachable; tests need that.
func New(allowPrivate bool) *Client {
	c := &Client{allowPrivate: allowPrivate, hosts: map[string]*hostSlots{}}
	client := func(insecure bool) *http.Client {
		t := &http.Transport{
			Proxy:                  nil, // proxy variables would get around the check
			DialContext:            c.dial,
			TLSHandshakeTimeout:    ConnectTimeout,
			MaxIdleConns:           100,
			IdleConnTimeout:        30 * time.Second,
			MaxResponseHeaderBytes: maxHeader,
			ForceAttemptHTTP2:      true,
		}
		if insecure {
			t.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
		}
		c.transports = append(c.transports, t)
		return &http.Client{Transport: limited{c, t}}
	}
	c.secure, c.insecure = client(false), client(true)
	return c
}

// Allow replaces the list of places inside the network that may be reached.
// An entry is a network ("192.168.1.0/24"), an address ("10.0.0.5"), a host
// name ("nas.local"), or an address or name with a port ("localhost:11434").
func (c *Client) Allow(entries []string) error {
	list, err := parseAllowList(entries)
	if err != nil {
		return err
	}
	c.allow.Store(list)
	// A kept connection must not outlive the permission it was made with.
	for _, t := range c.transports {
		t.CloseIdleConnections()
	}
	return nil
}

// dial connects, checking the address that is about to be used, after DNS, for
// the first request and for every redirect.
func (c *Client) dial(ctx context.Context, network, address string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: ConnectTimeout, KeepAlive: 30 * time.Second}
	if !c.allowPrivate {
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		list := c.allow.Load()
		if !list.name(host, port) {
			dialer.Control = func(_, resolved string, _ syscall.RawConn) error {
				if !list.permits(resolved) {
					return fmt.Errorf("%w: %s", ErrBlocked, resolved)
				}
				return nil
			}
		}
	}
	return dialer.DialContext(ctx, network, address)
}

// acquire takes one of the PerHost slots of a host.
func (c *Client) acquire(ctx context.Context, host string) (func(), error) {
	c.mu.Lock()
	s := c.hosts[host]
	if s == nil {
		s = &hostSlots{free: make(chan struct{}, PerHost)}
		c.hosts[host] = s
	}
	s.users++
	c.mu.Unlock()
	leave := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if s.users--; s.users == 0 {
			delete(c.hosts, host)
		}
	}
	select {
	case s.free <- struct{}{}:
		return sync.OnceFunc(func() { <-s.free; leave() }), nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// limited holds a slot of the host from the request until its body is closed,
// for each step of a redirect.
type limited struct {
	c    *Client
	next *http.Transport
}

func (l limited) RoundTrip(req *http.Request) (*http.Response, error) {
	release, err := l.c.acquire(req.Context(), hostName(req.URL.Hostname()))
	if err != nil {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	res, err := l.next.RoundTrip(req)
	if err != nil {
		release()
		return nil, err
	}
	res.Body = releasing{res.Body, release}
	return res, nil
}

type releasing struct {
	io.ReadCloser
	release func()
}

func (r releasing) Close() error {
	defer r.release()
	return r.ReadCloser.Close()
}

// Do sends a request and reads the whole answer. Any status is an answer; an
// error means there is none.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	u, err := url.Parse(r.URL)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("not an HTTP address: %q", u.Redacted())
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = TotalTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(r.Body))
	if err != nil {
		return nil, err
	}
	for k, values := range r.Header {
		for _, v := range values {
			req.Header.Add(k, v)
		}
	}
	// The transport asks for gzip itself and then unpacks it.
	req.Header.Del("Accept-Encoding")

	client := c.secure
	if r.Insecure {
		client = c.insecure
	}
	one := *client
	one.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if r.NoRedirect {
			return http.ErrUseLastResponse
		}
		return checkRedirect(next, via)
	}
	res, err := one.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := readBody(res)
	if err != nil {
		return nil, err
	}
	return &Response{
		Status: res.StatusCode, Header: res.Header, Body: body, URL: res.Request.URL.String(),
		RetryAfter: retryAfter(res.Header.Get("Retry-After"), time.Now()),
	}, nil
}

// carried are the headers that may follow a redirect to another host. All
// others are dropped: any of them could hold a credential.
var carried = map[string]bool{
	"Accept": true, "Accept-Language": true, "User-Agent": true,
	"If-Modified-Since": true, "If-None-Match": true,
}

func checkRedirect(next *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return fmt.Errorf("%w: more than %d redirects", ErrRedirect, maxRedirects)
	}
	if next.URL.Scheme != "http" && next.URL.Scheme != "https" {
		return fmt.Errorf("%w: not an HTTP address", ErrRedirect)
	}
	// The headers of every step are copied from the first request again.
	if sameSite(via[0].URL, next.URL) {
		return nil
	}
	if next.Body != nil && next.Body != http.NoBody {
		return fmt.Errorf("%w: it would send the request body to %s; use that address if it is meant", ErrRedirect, next.URL.Host)
	}
	for name := range next.Header {
		if !carried[name] {
			delete(next.Header, name)
		}
	}
	return nil
}

// sameSite reports whether credentials for the first address may go to the
// second: the same host and port, or the step from http to https.
func sameSite(from, to *url.URL) bool {
	if hostName(from.Hostname()) != hostName(to.Hostname()) {
		return false
	}
	if from.Scheme == to.Scheme {
		return port(from) == port(to)
	}
	return from.Scheme == "http" && to.Scheme == "https" && port(from) == "80" && port(to) == "443"
}

func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func hostName(host string) string { return strings.TrimSuffix(strings.ToLower(host), ".") }

// readBody reads at most MaxBody bytes, counted after decompression. Brotli is
// never asked for, since nothing here can unpack it.
func readBody(res *http.Response) ([]byte, error) {
	var in io.Reader = res.Body
	hasBody := res.Request.Method != http.MethodHead && res.ContentLength != 0 &&
		res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusNotModified
	if hasBody {
		unpacked, err := unpack(res.Header.Get("Content-Encoding"), in)
		if err != nil {
			return nil, err
		}
		in = unpacked
	}
	body, err := io.ReadAll(io.LimitReader(in, MaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxBody {
		return nil, fmt.Errorf("%w: more than %d bytes", ErrTooLarge, MaxBody)
	}
	return body, nil
}

func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Duration(min(max(seconds, 0), int64(maxRetryAfter/time.Second))) * time.Second
	}
	at, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	return min(max(at.Sub(now), 0), maxRetryAfter)
}
