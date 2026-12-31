package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// This is what makes the ordinary checks cover the documents too.
func TestOurOwnDocuments(t *testing.T) {
	problems, n, err := check(filepath.Join("..", ".."))
	if err != nil || n == 0 {
		t.Fatalf("checked %d documents: %v", n, err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func run(t *testing.T, files map[string]string) []string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, _, err := check(root)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLinks(t *testing.T) {
	const target = "# The plan\n\n## What's next?\n## Same\n## Same\n## [Linked](x.md) `code`\n<a id=\"here\"></a>\n```\n# Not a heading\n```\n"
	good := []string{"docs/plan.md", "docs", "docs/plan.md#the-plan", "docs/plan.md#whats-next", "docs/plan.md#same-1", "docs/plan.md#linked-code",
		"docs/plan.md#here", "#top", "/docs/plan.md", "docs/a%20b.png", "https://example.com/nope", "mailto:a@example.com", "docs/plan.md \"A title\""}
	bad := map[string]string{
		"docs/gone.md": "no such file", "docs/Plan.md": "no such file", "docs/plan.md#gone": "no such heading", "docs/plan.md#same-2": "no such heading",
		"docs/plan.md#not-a-heading": "no such heading", "#gone": "no such heading", "../secret.md": "outside the repo",
	}
	files := map[string]string{"docs/plan.md": target, "docs/x.md": "", "docs/a b.png": ""}
	for _, l := range good {
		files["README.md"] = "# Top\n[x](" + l + ")\n"
		if got := run(t, files); len(got) != 0 {
			t.Errorf("%s: %v", l, got)
		}
	}
	for l, why := range bad {
		files["README.md"] = "# Top\n\nsee [x](" + l + ")\n"
		if got := run(t, files); len(got) != 1 || !strings.HasPrefix(got[0], "README.md:3: ") || !strings.HasSuffix(got[0], why) {
			t.Errorf("%s: got %v, want %q on line 3", l, got, why)
		}
	}
	files["README.md"] = "`[x](gone.md)`\n```\n[x](gone.md)\n```\n[a][b]\n\n[b]: gone.md\n[![alt](docs/a%20b.png)](also-gone.md)\n"
	got := run(t, files)
	if len(got) != 2 || !strings.Contains(got[0], ":7:") || !strings.Contains(got[1], "also-gone.md") {
		t.Errorf("code is not a link, but references and linked pictures are: %v", got)
	}
}

func TestWordLimit(t *testing.T) {
	body := "one two [three](a-very-long-address.html) four\n\n```\nnot counted at all\n```\n| - | five |\n"
	files := map[string]string{"a-very-long-address.html": ""}
	for limit, want := range map[string]string{
		"5": "", "4": "a.md:1: 5 words, over its limit of 4", "lots": `a.md:1: max-words must be a whole number, not "lots"`,
	} {
		files["a.md"] = "<!-- max-words: " + limit + " -->\n" + body
		if got := strings.Join(run(t, files), "\n"); got != want {
			t.Errorf("limit %s: got %q, want %q", limit, got, want)
		}
	}
}

func TestLocalPaths(t *testing.T) {
	got := run(t, map[string]string{
		"a.md":                  "```\ncd C:" + `\Users\someone\repo` + "\n```\nfine: /home, C:\\Windows, https://example.com/users/x\nsee /home/" + "someone/x\n",
		"watercooler/data/b.md": "[private](gone.md)",
	})
	if len(got) != 2 || !slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "a.md:2:") }) || !strings.HasPrefix(got[1], "a.md:5:") {
		t.Errorf("got %v", got)
	}
}
