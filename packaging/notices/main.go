// Command notices writes the library part of THIRD_PARTY_NOTICES.md from the
// module cache. Run it from the root of the repository:
//
//	go run ./packaging/notices          rewrite the generated part
//	go run ./packaging/notices -check   fail if the file is out of date
//
// It lists what is linked into the binary on every release target. It needs the
// modules to be downloaded already (go mod download).
package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// targets are the release targets of packaging/release.sh.
var targets = []string{"linux/amd64", "linux/arm64", "linux/arm", "darwin/amd64", "darwin/arm64", "windows/amd64"}

// licences names the licence of every library. A library that is not here stops
// the run: read its licence, check that it fits AGPL-3.0 and add it.
var licences = map[string]string{
	"github.com/Notifuse/liquidgo/v5":    "MIT",
	"github.com/antchfx/htmlquery":       "MIT",
	"github.com/antchfx/xmlquery":        "MIT",
	"github.com/antchfx/xpath":           "MIT",
	"github.com/aymerick/douceur":        "MIT",
	"github.com/dlclark/regexp2/v2":      "MIT",
	"github.com/dustin/go-humanize":      "MIT",
	"github.com/google/uuid":             "BSD-3-Clause",
	"github.com/gorilla/css":             "BSD-3-Clause",
	"github.com/lestrrat-go/helium":      "MIT",
	"github.com/mattn/go-isatty":         "MIT",
	"github.com/microcosm-cc/bluemonday": "BSD-3-Clause",
	"github.com/mmcdole/gofeed":          "MIT",
	"github.com/mmcdole/goxpp/v2":        "MIT",
	"github.com/ncruces/go-strftime":     "MIT",
	"github.com/remyoudompheng/bigfft":   "BSD-3-Clause",
	"github.com/theory/jsonpath":         "MIT",
	"github.com/wneessen/go-mail":        "MIT, with parts under BSD-3-Clause",
	"golang.org/x/crypto":                "BSD-3-Clause",
	"golang.org/x/net":                   "BSD-3-Clause",
	"golang.org/x/sys":                   "BSD-3-Clause",
	"golang.org/x/term":                  "BSD-3-Clause",
	"golang.org/x/text":                  "BSD-3-Clause",
	"gopkg.in/yaml.v3":                   "MIT and Apache-2.0",
	"modernc.org/libc":                   "BSD-3-Clause, with third-party parts listed below",
	"modernc.org/mathutil":               "BSD-3-Clause",
	"modernc.org/memory":                 "BSD-3-Clause",
	"modernc.org/sqlite":                 "BSD-3-Clause; SQLite itself is public domain",
}

// buildTools are used to build the program and are not linked into it.
var buildTools = map[string]string{
	"github.com/evanw/esbuild": "MIT",
}

//go:embed apache-2.0.txt
var apache string

const (
	begin = "<!-- BEGIN GENERATED NOTICES: written by packaging/notices, do not edit by hand -->"
	end   = "<!-- END GENERATED NOTICES -->"
)

type module struct {
	Path, Version, Dir string
	Main               bool
	Replace            *module
}

type pkg struct {
	ImportPath, Dir string
	Standard        bool
	Module          *module
	Error           *struct{ Err string }
}

func main() {
	check := flag.Bool("check", false, "fail if the file is out of date, and write nothing")
	file := flag.String("file", "THIRD_PARTY_NOTICES.md", "the notices file")
	loose := flag.Bool("allow-errors", false, "go on although some packages do not load; the list may then be short")
	flag.Parse()
	if err := run(*file, *check, *loose); err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

func run(file string, check, loose bool) error {
	old, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	head, rest, ok := strings.Cut(string(old), begin)
	_, tail, ok2 := strings.Cut(rest, end)
	if !ok || !ok2 {
		return fmt.Errorf("%s has no generated part between %q and %q", file, begin, end)
	}
	part, err := generate(loose)
	if err != nil {
		return err
	}
	now := head + begin + "\n" + part + end + tail
	if now == string(old) {
		return nil
	}
	if check {
		return fmt.Errorf("%s is out of date: run go run ./packaging/notices", file)
	}
	return os.WriteFile(file, []byte(now), 0o644)
}

func goCommand(env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), env...)
	var errText bytes.Buffer
	cmd.Stderr = &errText
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w\n%s", args[0], err, errText.String())
	}
	return out, nil
}

// roots are the packages whose dependencies end up in the binary.
func roots() ([]string, error) {
	if _, err := os.Stat("cmd/gwaihir"); err == nil {
		return []string{"./cmd/gwaihir"}, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	out, err := goCommand(nil, "list", "-e", "./internal/...")
	if err != nil {
		return nil, err
	}
	var list []string
	for _, p := range strings.Fields(string(out)) {
		if !strings.Contains(p, "/internal/tools/") {
			list = append(list, p)
		}
	}
	return list, nil
}

type library struct {
	version, dir string
	// dirs are the directories, inside dir, that hold linked packages and the
	// directories between them and dir.
	dirs map[string]bool
}

// linked collects the libraries of all targets.
func linked(loose bool) (map[string]*library, error) {
	packages, err := roots()
	if err != nil {
		return nil, err
	}
	libs := map[string]*library{}
	for _, target := range targets {
		goos, goarch, _ := strings.Cut(target, "/")
		env := []string{"GOOS=" + goos, "GOARCH=" + goarch, "CGO_ENABLED=0"}
		if goarch == "arm" {
			env = append(env, "GOARM=7")
		}
		out, err := goCommand(env, append([]string{"list", "-e", "-deps", "-json=ImportPath,Dir,Standard,Module,Error"}, packages...)...)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(out))
		for {
			var p pkg
			if err := dec.Decode(&p); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
			if p.Error != nil && !loose {
				return nil, fmt.Errorf("%s (%s): %s", p.ImportPath, target, p.Error.Err)
			}
			m := p.Module
			if p.Standard || m == nil || m.Main {
				continue
			}
			version, dir := m.Version, m.Dir
			if m.Replace != nil {
				version, dir = m.Replace.Version, m.Replace.Dir
			}
			if dir == "" {
				return nil, fmt.Errorf("%s is not in the module cache: run go mod download", m.Path)
			}
			l := libs[m.Path]
			if l == nil {
				l = &library{version: version, dir: dir, dirs: map[string]bool{dir: true}}
				libs[m.Path] = l
			}
			for d := p.Dir; strings.HasPrefix(d, dir+string(filepath.Separator)); d = filepath.Dir(d) {
				l.dirs[d] = true
			}
		}
	}
	return libs, nil
}

func isNotice(name string) bool {
	upper := strings.ToUpper(name)
	if strings.HasSuffix(upper, ".GO") || strings.Contains(upper, "LOGO") {
		return false
	}
	for _, word := range []string{"LICENSE", "LICENCE", "NOTICE", "COPYING", "COPYRIGHT", "PATENTS", "ATTRIB", "THIRD_PARTY", "THIRD-PARTY"} {
		if strings.HasPrefix(upper, word) {
			return true
		}
	}
	return false
}

// texts returns the licence files of a library, by their path in the module.
func texts(l *library) ([][2]string, error) {
	var files []string
	for dir := range l.dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Type().IsRegular() && isNotice(e.Name()) {
				files = append(files, filepath.Join(dir, e.Name()))
			}
		}
	}
	slices.Sort(files)
	var out [][2]string
	found := false
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		name, err := filepath.Rel(l.dir, f)
		if err != nil {
			return nil, err
		}
		upper := strings.ToUpper(filepath.Base(f))
		found = found || strings.HasPrefix(upper, "LICENSE") || strings.HasPrefix(upper, "LICENCE") || strings.HasPrefix(upper, "COPYING")
		out = append(out, [2]string{filepath.ToSlash(name), clean(string(raw))})
	}
	if !found {
		return nil, fmt.Errorf("no licence file in %s", l.dir)
	}
	return out, nil
}

// clean unifies line ends and drops trailing spaces. The words stay as they are.
func clean(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " \t")
	}
	return strings.Trim(strings.Join(lines, "\n"), "\n")
}

func block(b *strings.Builder, name, text string) {
	fmt.Fprintf(b, "#### %s\n\n~~~~text\n%s\n~~~~\n\n", name, text)
}

func generate(loose bool) (string, error) {
	libs, err := linked(loose)
	if err != nil {
		return "", err
	}
	paths := make([]string, 0, len(libs))
	for path := range libs {
		if _, ok := licences[path]; !ok {
			return "", fmt.Errorf("%s is linked and has no entry in the licence table of packaging/notices", path)
		}
		paths = append(paths, path)
	}
	slices.SortFunc(paths, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })

	out, err := goCommand(nil, "env", "GOVERSION", "GOROOT")
	if err != nil {
		return "", err
	}
	goEnv := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(goEnv) != 2 {
		return "", errors.New("go env did not give a version and a root")
	}
	goVersion, goRoot := goEnv[0], goEnv[1]

	var b strings.Builder
	b.WriteString("\n## Linked into the binary\n\n")
	fmt.Fprintf(&b, "| Library | Version | Licence |\n|---|---|---|\n")
	fmt.Fprintf(&b, "| Go standard library and runtime | %s | BSD-3-Clause |\n", goVersion)
	for _, path := range paths {
		fmt.Fprintf(&b, "| %s | %s | %s |\n", path, libs[path].version, licences[path])
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "### Go standard library and runtime %s\n\n", goVersion)
	for _, name := range []string{"LICENSE", "PATENTS"} {
		raw, err := os.ReadFile(filepath.Join(goRoot, name))
		if errors.Is(err, fs.ErrNotExist) {
			// Some packaged Go installations keep these one level up.
			raw, err = os.ReadFile(filepath.Join(goRoot, "..", name))
		}
		if err != nil {
			return "", fmt.Errorf("the Go licence: %w", err)
		}
		block(&b, name, clean(string(raw)))
	}
	for _, path := range paths {
		l := libs[path]
		fmt.Fprintf(&b, "### %s %s\n\n", path, l.version)
		files, err := texts(l)
		if err != nil {
			return "", err
		}
		for _, f := range files {
			block(&b, f[0], f[1])
		}
		if strings.Contains(licences[path], "Apache-2.0") {
			block(&b, "Apache License 2.0", clean(apache))
		}
	}

	b.WriteString("## Build-only tools\n\nThese are used to build Gwaihir and are not linked into the binary.\n\n")
	tools := make([]string, 0, len(buildTools))
	for path := range buildTools {
		tools = append(tools, path)
	}
	slices.Sort(tools)
	for _, path := range tools {
		if _, ok := libs[path]; ok {
			return "", fmt.Errorf("%s is listed as build-only and is linked into the binary", path)
		}
		out, err := goCommand(nil, "list", "-m", "-json", path)
		if err != nil {
			return "", err
		}
		var m module
		if err := json.Unmarshal(out, &m); err != nil {
			return "", err
		}
		if m.Dir == "" {
			return "", fmt.Errorf("%s is not in the module cache: run go mod download", path)
		}
		fmt.Fprintf(&b, "### %s %s (%s)\n\n", path, m.Version, buildTools[path])
		files, err := texts(&library{version: m.Version, dir: m.Dir, dirs: map[string]bool{m.Dir: true}})
		if err != nil {
			return "", err
		}
		for _, f := range files {
			block(&b, f[0], f[1])
		}
	}
	return b.String(), nil
}
