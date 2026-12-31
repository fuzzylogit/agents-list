// Command check runs every check that code must pass before it is pushed.
// The pre-push hook and CI both call it, so a pass means the same in both.
//
//	go run ./tools/check           format, vet, build and test every Go module
//	go run ./tools/check -ci       also use the race detector and ignore cached results
//	go run ./tools/check -noskip   fail if any test was skipped
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type options struct{ ci, noskip bool }

func main() {
	var o options
	flag.BoolVar(&o.ci, "ci", false, "use the race detector and ignore cached results")
	flag.BoolVar(&o.noskip, "noskip", false, "fail if any test was skipped")
	flag.Parse()
	if err := run(".", o, os.Stdout); err != nil {
		fmt.Println("\nFAILED:", err)
		os.Exit(1)
	}
	fmt.Println("\nAll checks passed.")
}

// run checks every module, even after one fails, and reports all failures.
func run(root string, o options, out io.Writer) error {
	mods, err := modules(root)
	if err != nil {
		return err
	}
	if len(mods) == 0 {
		return errors.New("found no go.mod, so nothing was checked")
	}
	var errs []error
	for _, m := range mods {
		if err := checkModule(m, o, out); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", m, err))
		}
	}
	return errors.Join(errs...)
}

// modules returns every directory under root that holds a go.mod.
func modules(root string) ([]string, error) {
	var mods []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && p != root {
			switch n := d.Name(); {
			case n == "node_modules", n == "vendor", n == "testdata", strings.HasPrefix(n, "."):
				return filepath.SkipDir
			}
		}
		if !d.IsDir() && d.Name() == "go.mod" {
			mods = append(mods, filepath.Dir(p))
		}
		return nil
	})
	return mods, err
}

func checkModule(dir string, o options, out io.Writer) error {
	fmt.Fprintf(out, "== %s\n", dir)
	files, err := goFiles(dir)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("the module has no Go files")
	}
	unformatted, err := output(dir, "gofmt", append([]string{"-l"}, files...)...)
	if err != nil {
		return fmt.Errorf("gofmt: %w\n%s", err, unformatted)
	}
	if s := strings.TrimSpace(unformatted); s != "" {
		return fmt.Errorf("these files need gofmt -w:\n%s", s)
	}
	for _, args := range [][]string{{"vet", "./..."}, {"build", "-o", os.DevNull, "./..."}} {
		if s, err := output(dir, "go", args...); err != nil {
			return fmt.Errorf("go %s: %w\n%s", args[0], err, s)
		}
	}
	return test(dir, o, out)
}

// goFiles lists the module's own Go files, relative to dir. Nested modules are
// left out because they are checked on their own.
func goFiles(dir string) ([]string, error) {
	nested, err := modules(dir)
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{}
	for _, m := range nested {
		skip[m] = m != dir
	}
	var files []string
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			n := d.Name()
			if p != dir && (skip[p] || n == "node_modules" || n == "vendor" || n == "testdata" || strings.HasPrefix(n, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") {
			rel, err := filepath.Rel(dir, p)
			if err != nil {
				return err
			}
			files = append(files, rel)
		}
		return nil
	})
	return files, err
}

func test(dir string, o options, out io.Writer) error {
	args := []string{"test", "-json", "-shuffle=on"}
	if o.ci {
		args = append(args, "-race", "-count=1")
	}
	raw, testErr := output(dir, "go", append(args, "./...")...)
	r := parse(raw)
	fmt.Fprintf(out, "%d tests passed, %d failed, %d skipped\n", r.passed, r.failed, len(r.skipped))
	for _, s := range r.skipped {
		fmt.Fprintln(out, "  skipped:", s)
	}
	switch {
	case testErr != nil:
		return fmt.Errorf("go test: %w\n%s", testErr, r.log)
	case r.passed == 0:
		return errors.New("no tests ran")
	case o.noskip && len(r.skipped) > 0:
		return fmt.Errorf("%d tests were skipped, and this run allows none", len(r.skipped))
	}
	return nil
}

type result struct {
	passed, failed int
	skipped        []string
	log            string // output of whatever failed
}

// parse reads the output of go test -json. Lines that are not JSON, such as
// some build errors, are kept in the log.
func parse(raw string) result {
	var r result
	logs := map[string]*strings.Builder{}
	var other strings.Builder
	for line := range strings.Lines(raw) {
		var e struct{ Action, Package, ImportPath, Test, Output string }
		if json.Unmarshal([]byte(line), &e) != nil {
			other.WriteString(line)
			continue
		}
		key := e.Package + " " + e.Test
		switch e.Action {
		case "output":
			if logs[key] == nil {
				logs[key] = &strings.Builder{}
			}
			logs[key].WriteString(e.Output)
		case "build-output":
			other.WriteString(e.Output)
		case "pass":
			if e.Test != "" {
				r.passed++
			}
		case "skip":
			if e.Test != "" {
				r.skipped = append(r.skipped, key)
			}
		case "fail":
			if e.Test != "" {
				r.failed++
			}
			if b := logs[key]; b != nil {
				other.WriteString(b.String())
			}
		}
	}
	r.log = other.String()
	return r
}

func output(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	return b.String(), err
}
