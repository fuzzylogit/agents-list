package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	goMod  = "module example.com/m\n\ngo 1.27\n"
	code   = "package m\n\nfunc Add(a, b int) int { return a + b }\n"
	passes = "package m\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"wrong sum\")\n\t}\n}\n"
)

// tree writes files, keyed by slash-separated path, into a new folder.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestRun(t *testing.T) {
	skips := strings.Replace(passes, "\tif Add", "\tt.Skip()\n\tif Add", 1)
	cases := []struct {
		name  string
		files map[string]string
		opts  options
		want  string // part of the error; empty means it must pass
	}{
		{"good module", map[string]string{"go.mod": goMod, "m.go": code, "m_test.go": passes}, options{}, ""},
		{"no module", map[string]string{"m.go": code}, options{}, "found no go.mod"},
		{"bad format", map[string]string{"go.mod": goMod, "m.go": code + "\n\n\n", "m_test.go": passes}, options{}, "need gofmt"},
		{"does not compile", map[string]string{"go.mod": goMod, "m.go": strings.Replace(code, "a + b", "a + c", 1), "m_test.go": passes}, options{}, "undefined: c"},
		{"failing test", map[string]string{"go.mod": goMod, "m.go": strings.Replace(code, "a + b", "a - b", 1), "m_test.go": passes}, options{}, "wrong sum"},
		{"no tests", map[string]string{"go.mod": goMod, "m.go": code}, options{}, "no tests ran"},
		{"skip allowed", map[string]string{"go.mod": goMod, "m.go": code, "m_test.go": skips + strings.Replace(passes[strings.Index(passes, "func"):], "TestAdd", "TestAgain", 1)}, options{}, ""},
		{"skip refused", map[string]string{"go.mod": goMod, "m.go": code, "m_test.go": skips + strings.Replace(passes[strings.Index(passes, "func"):], "TestAdd", "TestAgain", 1)}, options{noskip: true}, "allows none"},
		{"bad nested module", map[string]string{
			"go.mod": goMod, "m.go": code, "m_test.go": passes,
			"sub/go.mod": goMod, "sub/m.go": strings.Replace(code, "a + b", "a - b", 1), "sub/m_test.go": passes,
		}, options{}, "sub: go test"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := run(tree(t, c.files), c.opts, io.Discard)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("should pass, got: %v", err)
			case c.want != "" && err == nil:
				t.Errorf("should fail with %q, but passed", c.want)
			case c.want != "" && !strings.Contains(err.Error(), c.want):
				t.Errorf("want %q in the error, got: %v", c.want, err)
			}
		})
	}
}
