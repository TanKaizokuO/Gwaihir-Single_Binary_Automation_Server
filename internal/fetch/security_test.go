package fetch

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestEveryFormOfAnInsideAddressIsBlocked(t *testing.T) {
	for _, a := range []string{
		// The metadata services of the clouds.
		"169.254.169.254", "169.254.170.2", "fd00:ec2::254", "100.100.100.200", "192.0.0.192", "168.63.129.16",
		// The same IPv4 addresses inside IPv6.
		"::ffff:169.254.169.254", "::ffff:192.168.1.1", "::ffff:100.64.0.1", "::ffff:0.0.0.0", "::ffff:168.63.129.16",
		"::127.0.0.1", "::ffff:0:127.0.0.1", "64:ff9b::a9fe:a9fe", "64:ff9b:1::a00:1",
		"2002:a9fe:a9fe::", "2001:0:7f00:1::",
		// With a zone, which netip's Contains does not match.
		"fe80::1%eth0", "fec0::1%eth0", "::1%lo",
		// The edges of the private ranges.
		"10.255.255.255", "172.31.255.255", "192.168.255.255", "100.127.255.255", "127.255.255.255", "0.1.2.3",
		"fc00::", "fdff:ffff::1", "febf::1", "198.19.255.255", "240.0.0.1", "239.1.1.1", "ff05::1", "2001:db8::1",
	} {
		if Allowed(netip.MustParseAddr(a)) {
			t.Errorf("%s is allowed", a)
		}
	}
	for _, a := range []string{"172.32.0.1", "172.15.255.255", "100.128.0.1", "9.255.255.255", "11.0.0.0", "::ffff:1.1.1.1", "2a00::1"} {
		if !Allowed(netip.MustParseAddr(a)) {
			t.Errorf("%s is blocked", a)
		}
	}
}

// inside is a server on this machine that counts its visitors.
func inside(t *testing.T, h http.HandlerFunc) (base, port string, visits *atomic.Int64) {
	t.Helper()
	visits = &atomic.Int64{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits.Add(1)
		if h != nil {
			h(w, r)
		}
	}))
	t.Cleanup(s.Close)
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return s.URL, port, visits
}

func TestOnlyWhatIsOnTheListPasses(t *testing.T) {
	ctx := context.Background()
	base, port, visits := inside(t, nil)
	const otherPort = "9"
	for _, x := range []struct {
		entries []string
		url     string
		allowed bool
	}{
		{nil, base, false},
		{nil, "http://[::ffff:127.0.0.1]:" + port, false},
		{nil, "http://localhost.:" + port, false},
		{[]string{"127.0.0.1"}, base, true},
		{[]string{"127.0.0.1"}, "http://localhost:" + port, true},
		{[]string{"127.0.0.0/8"}, "http://[::ffff:127.0.0.1]:" + port, true},
		{[]string{"127.0.0.1:" + port}, base, true},
		{[]string{"127.0.0.1:" + otherPort}, base, false},
		{[]string{"localhost"}, "http://LOCALHOST:" + port, true},
		{[]string{"localhost"}, base, false}, // the name is open, not the address
		{[]string{"localhost:" + port}, "http://localhost:" + port, true},
		{[]string{"localhost:" + otherPort}, "http://localhost:" + port, false},
		{[]string{"10.0.0.0/8", "192.168.0.0/16"}, base, false},
	} {
		c := New(false)
		if err := c.Allow(x.entries); err != nil {
			t.Fatal(err)
		}
		before := visits.Load()
		_, err := c.Do(ctx, Request{URL: x.url})
		if x.allowed && err != nil || !x.allowed && !errors.Is(err, ErrBlocked) {
			t.Errorf("%s with %q: %v", x.url, x.entries, err)
		}
		if came := visits.Load() > before; came != x.allowed {
			t.Errorf("%s with %q: reached = %v", x.url, x.entries, came)
		}
	}
	for _, bad := range []string{"http://nas.local", "a b", "[::1", "nas.local/24"} {
		if err := New(false).Allow([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestPermissionThatIsTakenAwayEndsKeptConnections(t *testing.T) {
	base, _, _ := inside(t, nil)
	c := New(false)
	if err := c.Allow([]string{"127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), Request{URL: base}); err != nil {
		t.Fatal(err)
	}
	if err := c.Allow(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(context.Background(), Request{URL: base}); !errors.Is(err, ErrBlocked) {
		t.Errorf("error = %v", err)
	}
}

func TestRedirectsInsideAreBlocked(t *testing.T) {
	target, port, visits := inside(t, nil)
	for _, to := range []string{target, "http://localhost:" + port + "/", "http://[::ffff:127.0.0.1]:" + port + "/"} {
		from, fromPort, _ := inside(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusFound) })
		c := New(false)
		if err := c.Allow([]string{"127.0.0.1:" + fromPort}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Do(context.Background(), Request{URL: from}); !errors.Is(err, ErrBlocked) {
			t.Errorf("to %s: %v", to, err)
		}
	}
	from, _, _ := inside(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "file:///etc/hostname")
		w.WriteHeader(http.StatusFound)
	})
	if _, err := New(true).Do(context.Background(), Request{URL: from}); err == nil {
		t.Error("a redirect to a file was followed")
	}
	if visits.Load() != 0 {
		t.Error("the target was reached")
	}
}

func TestProxyVariablesAreIgnored(t *testing.T) {
	proxy, _, visits := inside(t, nil)
	t.Setenv("HTTP_PROXY", proxy)
	t.Setenv("http_proxy", proxy)
	c := New(true)
	for _, tr := range c.transports {
		if tr.Proxy != nil {
			t.Error("a transport asks for a proxy")
		}
	}
	// Nothing listens there, so only a proxy could answer.
	if _, err := c.Do(context.Background(), Request{URL: "http://127.0.0.1:1/"}); err == nil || visits.Load() != 0 {
		t.Errorf("the proxy was used: %v", err)
	}
}

func TestSecretsDoNotFollowARedirectToAnotherHost(t *testing.T) {
	got := make(chan http.Header, 1)
	target, _, _ := inside(t, func(_ http.ResponseWriter, r *http.Request) { got <- r.Header })
	from, _, _ := inside(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target, http.StatusTemporaryRedirect)
	})
	h := http.Header{"Authorization": {"sample-secret"}, "X-Api-Key": {"sample-secret"}, "Cookie": {"a=sample-secret"}, "User-Agent": {"test"}}
	if _, err := New(true).Do(context.Background(), Request{URL: from, Header: h}); err != nil {
		t.Fatal(err)
	}
	arrived := <-got
	for _, name := range []string{"Authorization", "X-Api-Key", "Cookie"} {
		if arrived.Get(name) != "" {
			t.Errorf("%s was passed on", name)
		}
	}
	if arrived.Get("User-Agent") != "test" {
		t.Error("the user agent was lost")
	}
	if _, err := New(true).Do(context.Background(), Request{Method: "POST", URL: from, Header: h, Body: []byte("sample-secret")}); !errors.Is(err, ErrRedirect) {
		t.Errorf("a body went to another host: %v", err)
	}
}

func TestZipBombIsStopped(t *testing.T) {
	const size = 200 << 20
	for name, pack := range map[string]func(io.Writer) io.WriteCloser{
		"gzip":    func(w io.Writer) io.WriteCloser { z, _ := gzip.NewWriterLevel(w, gzip.BestSpeed); return z },
		"deflate": func(w io.Writer) io.WriteCloser { z, _ := zlib.NewWriterLevel(w, zlib.BestSpeed); return z },
	} {
		var b bytes.Buffer
		z := pack(&b)
		zeros := make([]byte, 1<<20)
		for range size >> 20 {
			_, _ = z.Write(zeros)
		}
		_ = z.Close()
		if b.Len() > MaxBody/2 {
			t.Fatalf("%s: the bomb itself is %d bytes", name, b.Len())
		}
		base, _, _ := inside(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", name)
			_, _ = w.Write(b.Bytes())
		})
		if _, err := New(true).Do(context.Background(), Request{URL: base}); !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSlowAndEndlessAnswersAreStopped(t *testing.T) {
	base, _, _ := inside(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	if _, err := New(true).Do(context.Background(), Request{URL: base, Timeout: 50 * time.Millisecond}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a body that never ends: %v", err)
	}
	var loop string
	loop, _, visits := inside(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, loop, http.StatusFound) })
	if _, err := New(true).Do(context.Background(), Request{URL: loop}); !errors.Is(err, ErrRedirect) || visits.Load() != maxRedirects+1 {
		t.Errorf("a circle of redirects: %v after %d requests", err, visits.Load())
	}
}

func TestOneHostGetsFewRequestsAtOnce(t *testing.T) {
	var now, most atomic.Int64
	enough := make(chan struct{})
	base, _, _ := inside(t, func(http.ResponseWriter, *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for old := most.Load(); n > old && !most.CompareAndSwap(old, n); old = most.Load() {
		}
		if n == PerHost {
			close(enough)
		}
		<-enough
	})
	c := New(true)
	ended := make(chan error)
	for range PerHost {
		go func() { _, err := c.Do(context.Background(), Request{URL: base}); ended <- err }()
	}
	for range PerHost {
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}
	// The slots are full: the next request waits and gives up with its context.
	u, _ := url.Parse(base)
	var release []func()
	for range PerHost {
		free, err := c.acquire(context.Background(), u.Hostname())
		if err != nil {
			t.Fatal(err)
		}
		release = append(release, free)
	}
	if _, err := c.Do(context.Background(), Request{URL: base, Timeout: 30 * time.Millisecond}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one more request: %v", err)
	}
	for _, free := range release {
		free()
	}
	if len(c.hosts) != 0 || most.Load() != PerHost {
		t.Errorf("%d hosts are kept, %d requests at once", len(c.hosts), most.Load())
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for text, want := range map[string]time.Duration{
		"": 0, "120": 2 * time.Minute, " 5 ": 5 * time.Second, "-5": 0, "soon": 0, "1.5": 0,
		"999999999": maxRetryAfter, "99999999999999999999": 0,
		"Sun, 01 Mar 2026 12:10:00 GMT": 10 * time.Minute, "Sun, 01 Mar 2026 11:00:00 GMT": 0,
		"Sun, 01 Mar 2036 12:00:00 GMT": maxRetryAfter,
	} {
		if got := retryAfter(text, now); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}
