// Command testserver is the web side of the Phase 0 comparison.
//
// It listens on 127.0.0.2 to 127.0.0.21 and serves, on every address:
//
//	/case/<case id>/<file>  the document of one website case, with the status
//	                        and content type that the case names
//	/healthy/<n>            a small page, answered at once
//	/hang/<n>               reads the request and never answers
//	/ready                  204, for start-up checks (not logged)
//
// Every /healthy and /hang request is written to the log as one JSON line, at
// the moment it arrives. A hanging request gets a second line when the client
// gives up.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type caseFile struct {
	ID       string `json:"id"`
	Document *struct {
		File        string `json:"file"`
		ContentType string `json:"content_type"`
		Status      int    `json:"status"`
	} `json:"document"`
}

type document struct {
	body        []byte
	contentType string
	status      int
}

type entry struct {
	Time    string  `json:"time"`
	Unix    float64 `json:"unix"`
	Kind    string  `json:"kind"` // healthy, hang or hang_end
	ID      string  `json:"id"`
	Host    string  `json:"host"`
	Seconds float64 `json:"seconds,omitempty"` // hang_end: how long the client waited
}

type requestLog struct {
	mu  sync.Mutex
	enc *json.Encoder
}

func (l *requestLog) write(kind, id, host string, at time.Time, waited time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.enc.Encode(entry{
		Time:    at.UTC().Format("2006-01-02T15:04:05.000Z"),
		Unix:    float64(at.UnixMilli()) / 1000,
		Kind:    kind,
		ID:      id,
		Host:    host,
		Seconds: waited.Seconds(),
	})
	if err != nil {
		log.Printf("cannot write the request log: %v", err)
	}
}

// loadDocuments reads every website case that has a document, keyed by the URL
// path it is served at.
func loadDocuments(dir string) (map[string]document, error) {
	files, err := filepath.Glob(filepath.Join(dir, "website", "*.json"))
	if err != nil {
		return nil, err
	}
	docs := make(map[string]document)
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			return nil, err
		}
		var c caseFile
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if c.Document == nil {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, c.Document.File))
		if err != nil {
			return nil, err
		}
		status := c.Document.Status
		if status == 0 {
			status = http.StatusOK
		}
		docs["/case/"+c.ID+"/"+filepath.Base(c.Document.File)] = document{body, c.Document.ContentType, status}
	}
	return docs, nil
}

func newHandler(docs map[string]document, requests *requestLog) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/case/", func(w http.ResponseWriter, r *http.Request) {
		d, ok := docs[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", d.contentType)
		w.WriteHeader(d.status)
		_, _ = w.Write(d.body)
	})
	mux.HandleFunc("/healthy/{id}", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		requests.write("healthy", r.PathValue("id"), r.Host, now, 0)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<!DOCTYPE html>\n<html><body><p class=\"served\">%d</p></body></html>\n", now.UnixMilli())
	})
	mux.HandleFunc("/hang/{id}", func(_ http.ResponseWriter, r *http.Request) {
		start := time.Now()
		requests.write("hang", r.PathValue("id"), r.Host, start, 0)
		<-r.Context().Done() // the client gave up, or the server is closing
		requests.write("hang_end", r.PathValue("id"), r.Host, time.Now(), time.Since(start))
	})
	return mux
}

func run() error {
	cases := flag.String("cases", "", "folder with the comparison cases (optional)")
	logPath := flag.String("log", "requests.jsonl", "request log; lines are appended")
	port := flag.Int("port", 8099, "port on every address")
	flag.Parse()

	docs := map[string]document{}
	if *cases != "" {
		var err error
		if docs, err = loadDocuments(*cases); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	server := &http.Server{Handler: newHandler(docs, &requestLog{enc: json.NewEncoder(f)})}
	failed := make(chan error, 20)
	for last := 2; last <= 21; last++ {
		l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.%d:%d", last, *port))
		if err != nil {
			return err
		}
		go func() { failed <- server.Serve(l) }()
	}
	log.Printf("ready on 127.0.0.2 to 127.0.0.21, port %d, with %d documents", *port, len(docs))

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	select {
	case <-stop:
		return server.Close()
	case err := <-failed:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("testserver: ")
	if err := run(); err != nil {
		log.Print(strings.TrimSpace(err.Error()))
		os.Exit(1)
	}
}
