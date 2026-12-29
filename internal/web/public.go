package web

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/agent"
)

const (
	maxHook    = 1 << 20 // body of a webhook
	hookPolicy = "sandbox; default-src 'none'"
)

// webRequest answers an agent's own address, as Huginn does:
// /users/1/web_requests/7/SECRET.json
func (s *server) webRequest(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", hookPolicy)

	// Wrong secret, unknown agent and disabled agent must look the same.
	notFound := func() {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, "agent not found")
	}

	// Two limits: a wide one per agent, and a narrow one per full address. With
	// only one per agent, a stranger could easily use up the real caller's turns.
	key := sha256.Sum256([]byte(r.PathValue("agent") + "/" + r.PathValue("secret")))
	wait, ok := s.hooks.take(string(key[:16]))
	if ok {
		wait, ok = s.agents.take(cut(r.PathValue("agent"), 20))
	}
	if !ok {
		h.Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		http.Error(w, "too many requests", http.StatusTooManyRequests)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxHook))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "The body is larger than 1 MB", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "The body could not be read", http.StatusBadRequest)
		return
	}

	user, err1 := parseID(r.PathValue("user"))
	id, err2 := parseID(r.PathValue("agent"))
	if err1 != nil || err2 != nil {
		notFound()
		return
	}
	secret, format := r.PathValue("secret"), ""
	if i := strings.LastIndexByte(secret, '.'); i >= 0 {
		secret, format = secret[:i], secret[i+1:]
	}

	header := r.Header.Clone()
	header.Set("Host", r.Host) // Go keeps it apart from the others
	res, err := s.backend.WebRequest(r.Context(), user, id, &agent.WebRequest{
		Method: r.Method,
		Secret: secret,
		Format: format,
		Header: header,
		Query:  r.URL.Query(),
		Form:   parseForm(r.Header.Get("Content-Type"), body),
		Body:   body,
		Remote: s.remote(r),
	})
	switch {
	case errors.Is(err, ErrNotFound):
		notFound()
		return
	case err != nil:
		if r.Context().Err() == nil {
			s.log.Error("web request failed", "path", logPath(r), "error", err)
			http.Error(w, "The request could not be handled", http.StatusInternalServerError)
		}
		return
	case res == nil:
		res = &agent.WebResponse{}
	}

	for k, v := range res.Header {
		if k = http.CanonicalHeaderKey(k); agentMaySet(k) {
			h[k] = v
		}
	}
	if res.ContentType != "" {
		h.Set("Content-Type", res.ContentType)
	} else {
		h.Set("Content-Type", "text/plain; charset=utf-8")
	}
	// The answer may hold scraped content. It shares our address, so a browser
	// must neither run it nor treat it as ours.
	h.Set("Content-Security-Policy", hookPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	status := res.Status
	if status < 200 || status > 599 {
		status = http.StatusOK
	}
	if status != http.StatusNoContent && status != http.StatusNotModified {
		h.Set("Content-Length", strconv.Itoa(len(res.Body)))
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		w.Write(res.Body)
	}
}

// agentMaySet keeps an agent's response from signing people in or out, and from
// loosening the browser's rules for our address.
func agentMaySet(header string) bool {
	switch header {
	case "Set-Cookie", "Clear-Site-Data", "Content-Security-Policy", "Content-Length",
		"Transfer-Encoding", "Connection", "Strict-Transport-Security",
		"Service-Worker-Allowed", "X-Content-Type-Options":
		return false
	}
	return true
}

// parseForm reads form fields without using up the body. Files are left out.
func parseForm(contentType string, body []byte) url.Values {
	kind, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil
	}
	switch kind {
	case "application/x-www-form-urlencoded":
		v, _ := url.ParseQuery(string(body)) // keeps what it could read
		return v
	case "multipart/form-data":
		if params["boundary"] == "" {
			return nil
		}
		f, err := multipart.NewReader(bytes.NewReader(body), params["boundary"]).ReadForm(maxHook)
		if err != nil {
			return nil
		}
		defer f.RemoveAll()
		return f.Value
	}
	return nil
}
