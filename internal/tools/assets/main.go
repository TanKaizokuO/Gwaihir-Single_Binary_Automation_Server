// Command assets builds the scripts of the screens: every internal/web/ts/*.ts
// becomes internal/web/static/*.js, bundled and minified. The result is
// committed, so building Gwaihir needs only Go. Run it from the repository:
//
//	go run ./internal/tools/assets           # all scripts
//	go run ./internal/tools/assets dryrun    # one of them
package main

import (
	"bytes"
	"compress/gzip"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/evanw/esbuild/pkg/api"
)

// limit is the most script a page may load, compressed (target P8).
const limit = 30 * 1024

func main() {
	log.SetFlags(0)
	web := flag.String("web", "internal/web", "the folder that holds ts/ and static/")
	flag.Parse()

	var entries []string
	for _, name := range flag.Args() {
		entries = append(entries, filepath.Join(*web, "ts", strings.TrimSuffix(name, ".ts")+".ts"))
	}
	if len(entries) == 0 {
		found, err := filepath.Glob(filepath.Join(*web, "ts", "*.ts"))
		if err != nil {
			log.Fatal(err)
		}
		for _, f := range found {
			if !strings.HasSuffix(f, ".d.ts") {
				entries = append(entries, f)
			}
		}
	}
	if len(entries) == 0 {
		log.Fatalf("no .ts files in %s", filepath.Join(*web, "ts"))
	}

	result := api.Build(api.BuildOptions{
		EntryPoints:       entries,
		Outdir:            filepath.Join(*web, "static"),
		Bundle:            true,
		Format:            api.FormatESModule,
		Platform:          api.PlatformBrowser,
		Target:            api.ES2022,
		MinifyWhitespace:  true,
		MinifyIdentifiers: true,
		MinifySyntax:      true,
		Charset:           api.CharsetUTF8,
		LegalComments:     api.LegalCommentsNone,
		LogLevel:          api.LogLevelWarning,
	})
	if len(result.Errors) > 0 {
		os.Exit(1)
	}

	// Check the size before anything is written.
	for _, f := range result.OutputFiles {
		var z bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&z, gzip.BestCompression)
		zw.Write(f.Contents)
		zw.Close()
		if z.Len() > limit {
			log.Fatalf("%s is %d bytes compressed, over the limit of %d", filepath.Base(f.Path), z.Len(), limit)
		}
		fmt.Printf("%s: %d bytes, %d compressed\n", filepath.Base(f.Path), len(f.Contents), z.Len())
	}
	for _, f := range result.OutputFiles {
		if err := os.WriteFile(f.Path, f.Contents, 0o644); err != nil {
			log.Fatal(err)
		}
	}
}
