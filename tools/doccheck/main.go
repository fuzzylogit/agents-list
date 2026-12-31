// Command doccheck finds mistakes in the repo's Markdown files that are easy to miss:
// links to files or headings that don't exist, documents over their word limit, and
// full paths from someone's own computer.
//
//	go run ./tools/doccheck
//
// To give a document a limit, put this line in it: <!-- max-words: 2500 -->
// It doesn't check web links, because the checks must work without the internet.
package main

import (
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

func main() {
	problems, n, err := check(".")
	if err != nil {
		fmt.Println("doccheck:", err)
		os.Exit(1)
	}
	for _, p := range problems {
		fmt.Println(p)
	}
	fmt.Printf("%d documents checked, %d problems found\n", n, len(problems))
	if len(problems) > 0 {
		os.Exit(1)
	}
}

type doc struct {
	lines   []string        // code blocks are blanked, so line numbers still match
	raw     []string        // as written
	anchors map[string]bool // the headings, as GitHub names them in links
}

var (
	inlineCode = regexp.MustCompile("`[^`]*`")
	comment    = regexp.MustCompile(`(?s)<!--.*?-->`)
	maxWords   = regexp.MustCompile(`<!--\s*max-words:\s*(\S+)\s*-->`)
	mdLink     = regexp.MustCompile(`\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)`)
	refLink    = regexp.MustCompile(`^\s{0,3}\[[^\]]+\]:\s*(\S+)`)
	heading    = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*#*$`)
	htmlAnchor = regexp.MustCompile(`<a\s+(?:id|name)="([^"]+)"`)
	linkText   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	localPath  = regexp.MustCompile(`(?i:[a-z]:[\\/]+users[\\/]+[a-z0-9])|/(?:Users|home)/[a-z0-9]`)
)

func check(root string) (problems []string, count int, err error) {
	docs := map[string]*doc{}
	var order []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// data holds the team's private chats, which are never in git.
			if n := d.Name(); p != root && (n == ".git" || n == "node_modules" || n == "data") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.EqualFold(filepath.Ext(p), ".md") {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			docs[p] = parse(string(b))
			order = append(order, p)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	for _, p := range order {
		name, _ := filepath.Rel(root, p)
		say := func(line int, format string, args ...any) {
			problems = append(problems, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(name), line, fmt.Sprintf(format, args...)))
		}
		d := docs[p]
		d.checkWords(say)
		for i, l := range d.raw {
			if localPath.MatchString(l) {
				say(i+1, "has a full path from someone's computer. Use a path inside the repo")
			}
		}
		for i, l := range d.lines {
			l = inlineCode.ReplaceAllString(l, "")
			links := mdLink.FindAllStringSubmatch(l, -1)
			if m := refLink.FindStringSubmatch(l); m != nil {
				links = append(links, m)
			}
			for _, m := range links {
				if why := broken(root, p, m[1], docs); why != "" {
					say(i+1, "link to %s: %s", m[1], why)
				}
			}
		}
	}
	return problems, len(order), nil
}

func parse(text string) *doc {
	d := &doc{anchors: map[string]bool{}}
	d.raw = strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	fence := ""
	used := map[string]int{}
	for _, l := range d.raw {
		t := strings.TrimLeft(l, " ")
		switch {
		case fence != "":
			if strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]+" ") == "" {
				fence = ""
			}
			l = ""
		case strings.HasPrefix(t, "```"), strings.HasPrefix(t, "~~~"):
			fence = t[:len(t)-len(strings.TrimLeft(t, t[:1]))]
			l = ""
		}
		d.lines = append(d.lines, l)
		if m := heading.FindStringSubmatch(l); m != nil {
			s := slug(m[1])
			if n := used[s]; n > 0 {
				d.anchors[s+"-"+strconv.Itoa(n)] = true
			} else {
				d.anchors[s] = true
			}
			used[s]++
		}
		for _, m := range htmlAnchor.FindAllStringSubmatch(l, -1) {
			d.anchors[m[1]] = true
		}
	}
	return d
}

// slug names a heading the way GitHub does.
func slug(h string) string {
	h = strings.ToLower(linkText.ReplaceAllString(h, "$1"))
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r):
			return r
		}
		return -1
	}, h)
}

// checkWords counts the words people read: not code blocks, comments or link addresses.
func (d *doc) checkWords(say func(int, string, ...any)) {
	for i, l := range d.lines {
		m := maxWords.FindStringSubmatch(inlineCode.ReplaceAllString(l, ""))
		if m == nil {
			continue
		}
		limit, err := strconv.Atoi(m[1])
		if err != nil || limit < 1 {
			say(i+1, "max-words must be a whole number, not %q", m[1])
			return
		}
		text := linkText.ReplaceAllString(comment.ReplaceAllString(strings.Join(d.lines, "\n"), ""), "$1")
		n := 0
		for _, w := range strings.Fields(text) {
			if strings.ContainsFunc(w, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
				n++
			}
		}
		if n > limit {
			say(i+1, "%d words, over its limit of %d", n, limit)
		}
		return
	}
}

// broken says what is wrong with a link, or nothing if it's fine.
func broken(root, from, target string, docs map[string]*doc) string {
	u, err := url.Parse(target)
	if err != nil {
		return "not a valid address"
	}
	if u.Scheme != "" || u.Host != "" {
		return ""
	}
	to := from
	if u.Path != "" {
		if strings.HasPrefix(u.Path, "/") { // GitHub reads this as the top of the repo
			to = filepath.Join(root, filepath.FromSlash(u.Path))
		} else {
			to = filepath.Join(filepath.Dir(from), filepath.FromSlash(u.Path))
		}
		if rel, err := filepath.Rel(root, to); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "outside the repo"
		}
		if !exists(root, to) {
			return "no such file"
		}
	}
	if d := docs[to]; u.Fragment != "" && d != nil && !d.anchors[u.Fragment] {
		return "no such heading"
	}
	return ""
}

// exists insists on the same capital letters, because GitHub does and Windows doesn't.
func exists(root, p string) bool {
	for p = filepath.Clean(p); p != filepath.Clean(root); p = filepath.Dir(p) {
		entries, err := os.ReadDir(filepath.Dir(p))
		if err != nil {
			return false
		}
		found := false
		for _, e := range entries {
			found = found || e.Name() == filepath.Base(p)
		}
		if !found {
			return false
		}
	}
	return true
}
