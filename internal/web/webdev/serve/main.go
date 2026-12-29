// Command serve opens the screens with invented data, without the real server:
//
//	go run ./internal/web/webdev/serve
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web"
	"github.com/TanKaizokuO/Gwaihir-Single_Binary_Automation_Server/internal/web/webdev"
)

func main() {
	addr := flag.String("listen", "127.0.0.1:3010", "address; use port 0 for any free one")
	events := flag.Int("events", 400, "how many old events to invent")
	setup := flag.Bool("setup", false, "start without an account, to see the setup page")
	empty := flag.Bool("empty", false, "start without agents, to see the empty screens")
	sample := flag.String("sample", "", "another set of agents: "+strings.Join(webdev.Samples(), ", "))
	flag.Parse()

	b := webdev.New(webdev.Options{Events: *events, NeedsSetup: *setup, Empty: *empty, Sample: *sample})
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("http://%s\n", l.Addr())
	if *setup {
		fmt.Printf("Setup link: http://%s/setup/%s\n", l.Addr(), webdev.SetupToken)
	} else {
		fmt.Printf("Sign in as %q with password %q\n", webdev.UserName, webdev.Password)
	}
	srv := &http.Server{
		Handler:           web.New(b, web.Options{Version: "dev"}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(srv.Serve(l))
}
