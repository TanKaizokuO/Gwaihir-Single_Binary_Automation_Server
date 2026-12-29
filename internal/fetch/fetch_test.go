package fetch

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

func TestAllowed(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "127.9.9.9", "::1", "0.0.0.0", "::",
		"10.1.2.3", "172.16.0.1", "192.168.1.1", "fd00::1",
		"169.254.169.254", "fe80::1", "100.64.0.1", "224.0.0.1", "ff02::1",
		"255.255.255.255", "::ffff:127.0.0.1", "::ffff:10.0.0.1",
		"64:ff9b::7f00:1", "2002:7f00:1::",
	}
	for _, a := range blocked {
		if Allowed(netip.MustParseAddr(a)) {
			t.Errorf("%s is allowed", a)
		}
	}
	for _, a := range []string{"93.184.216.34", "1.1.1.1", "2606:4700::1111"} {
		if !Allowed(netip.MustParseAddr(a)) {
			t.Errorf("%s is blocked", a)
		}
	}
}

func TestPrivateAddressesAreNotReached(t *testing.T) {
	reached := false
	s := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer s.Close()
	_, port, err := net.SplitHostPort(s.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	// By number and by a name that resolves to it.
	for _, url := range []string{s.URL, "http://localhost:" + port + "/"} {
		if _, err := New(false).Do(context.Background(), Request{URL: url}); !errors.Is(err, ErrBlocked) {
			t.Errorf("%s: error = %v", url, err)
		}
	}
	if reached {
		t.Error("the server was reached")
	}
	if _, err := New(true).Do(context.Background(), Request{URL: s.URL}); err != nil || !reached {
		t.Errorf("with private addresses allowed: %v", err)
	}
}

func TestOnlyHTTP(t *testing.T) {
	for _, url := range []string{"file:///etc/passwd", "ftp://example.com/", "gopher://127.0.0.1/"} {
		if _, err := New(true).Do(context.Background(), Request{URL: url}); err == nil {
			t.Errorf("%s was fetched", url)
		}
	}
}

func TestLargePagesAreRefused(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("a", MaxBody+1))
	}))
	defer s.Close()
	if _, err := New(true).Do(context.Background(), Request{URL: s.URL}); err == nil {
		t.Error("an oversized page was accepted")
	}
}
