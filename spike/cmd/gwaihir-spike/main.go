// Command gwaihir-spike is the Phase 0 server: the Go side of the go/no-go
// test in SPEC.md, section 10.
//
// Phase 0 code: throwaway.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata"
)

const usage = `usage:
  gwaihir-spike serve   --data DIR --listen 127.0.0.1:PORT [--allow-private]
  gwaihir-spike import  FILE [--start] [--data DIR]
  gwaihir-spike compare [--cases DIR] [--golden DIR] [--json FILE]`

var errUsage = errors.New(usage)

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	switch args[0] {
	case "serve":
		return serve(ctx, args[1:])
	case "import":
		return importFile(ctx, args[1:])
	case "compare":
		return compareCases(ctx, args[1:], os.Stdout)
	}
	return errUsage
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
