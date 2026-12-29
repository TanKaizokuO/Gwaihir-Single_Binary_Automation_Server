package webdev_test

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web/webdev"
)

// Every set of sample agents gives a whole Home and agent page.
func TestSamplePages(t *testing.T) {
	for _, sample := range append(webdev.Samples(), "", "empty") {
		t.Run("sample "+sample, func(t *testing.T) {
			o := webdev.Options{Events: 50, Sample: sample}
			if sample == "empty" {
				o = webdev.Options{Empty: true}
			}
			srv := httptest.NewServer(web.New(webdev.New(o), web.Options{Version: "test"}))
			defer srv.Close()
			jar, _ := cookiejar.New(nil)
			c := &http.Client{Jar: jar}
			if _, err := c.PostForm(srv.URL+"/login", url.Values{"name": {webdev.UserName}, "password": {webdev.Password}}); err != nil {
				t.Fatal(err)
			}
			page := func(path string) string {
				t.Helper()
				r, err := c.Get(srv.URL + path)
				if err != nil {
					t.Fatal(err)
				}
				defer r.Body.Close()
				b, err := io.ReadAll(r.Body)
				if err != nil || r.StatusCode != http.StatusOK || !strings.Contains(string(b), "</html>") {
					t.Fatalf("%s: %s, %v", path, r.Status, err)
				}
				return string(b)
			}
			home := page("/")
			if sample == "empty" {
				if !strings.Contains(home, "/scenarios/import") || !strings.Contains(home, "/agents/new") {
					t.Error("the first page does not lead on")
				}
				return
			}
			if !strings.Contains(home, `class="chains"`) || !strings.Contains(home, `<a href="/agents/`) {
				t.Error("Home has no list of its agents")
			}
			agent := page("/agents/1")
			for _, to := range []string{"/agents/1/edit", "/agents/1/delete", "/agents/1/events", "/agents/1/options", "/agents/1/links"} {
				if !strings.Contains(agent, `"`+to) {
					t.Errorf("the agent page does not lead to %s", to)
				}
			}
		})
	}
}
