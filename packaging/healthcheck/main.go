// Command healthcheck asks a running Gwaihir for /healthz and exits with 0 if
// the answer is 200. The container image has no shell and no other HTTP client,
// so its health check runs this.
package main

import (
	"fmt"
	"net/http"
	"os"
	"time"
)

func main() {
	address := "http://127.0.0.1:3000/healthz"
	if len(os.Args) > 1 {
		address = os.Args[1]
	}
	// No proxy: the server is on this machine.
	client := &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil}}
	res, err := client.Get(address)
	if err != nil {
		fmt.Fprintln(os.Stderr, "healthcheck:", err)
		os.Exit(1)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "healthcheck:", res.Status)
		os.Exit(1)
	}
}
