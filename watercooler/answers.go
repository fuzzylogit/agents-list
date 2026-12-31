package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// An answer is a settled question from the team, kept in git so that the next
// agent can look it up instead of working it out again. It is advice only.
type answer struct {
	Name      string // the file's name
	Question  string
	Body      string
	Date      string
	Undecided bool
	Files     []answerFile
}

// answerFile is a file the answer is about, with what it held at that time.
// A hash of the content still works after commits are squashed or rewritten.
type answerFile struct{ Path, Hash string }

const (
	answersHelp = `watercooler: saved answers

  watercooler search [-n 3] WORDS...
        look up saved answers, and the help room if its chat is on this computer
  watercooler answer -q QUESTION -files a.go,docs/b.md [-undecided] TEXT
        save an answer. The files are paths from the repository root.
        Saving the same question again replaces it.

Use - as TEXT to read the answer from standard input. Answers are public.
`
	maxAnswer = 2000
	shownBody = 500
	shownChat = 200
)

var notWord = regexp.MustCompile(`[^a-z0-9]+`)

// Words too common to say what a question is about.
var commonWords = strings.Fields("the and for are was were can could does did how what why when where who " +
	"which should would with from that this have has not our its any there their about into")

func runAnswer(args []string, in io.Reader, root string, now time.Time, out io.Writer) error {
	fl := flag.NewFlagSet("answer", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	q := fl.String("q", "", "")
	files := fl.String("files", "", "")
	undecided := fl.Bool("undecided", false, "")
	if err := fl.Parse(args); err != nil {
		return fmt.Errorf("%w (run watercooler search help)", err)
	}
	text := strings.Join(fl.Args(), " ")
	if text == "-" {
		b, err := io.ReadAll(io.LimitReader(in, maxAnswer+1))
		if err != nil {
			return err
		}
		text = string(b)
	}
	a := answer{
		Question:  strings.TrimSpace(*q),
		Body:      strings.TrimSpace(strings.ReplaceAll(text, "\r", "")),
		Date:      now.UTC().Format("2006-01-02"),
		Undecided: *undecided,
	}
	switch {
	case a.Question == "" || strings.ContainsAny(a.Question, "\r\n"):
		return errors.New("give the question on one line with -q")
	case a.Body == "" || len(a.Body) > maxAnswer:
		return fmt.Errorf("the answer must be 1 to %d bytes", maxAnswer)
	}
	for _, p := range strings.Split(*files, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		h, err := hashFile(root, p)
		if err != nil {
			return fmt.Errorf("-files: %w", err)
		}
		a.Files = append(a.Files, answerFile{filepath.ToSlash(p), h})
	}
	if len(a.Files) == 0 {
		return errors.New("name the files the answer is about with -files")
	}

	slug := strings.Trim(notWord.ReplaceAllString(strings.ToLower(a.Question), "-"), "-")
	if len(slug) > 60 {
		slug = strings.TrimRight(slug[:60], "-")
	}
	if slug == "" {
		return errors.New("the question needs some letters or digits")
	}
	dir := answersDir(root)
	path := filepath.Join(dir, slug+".md")
	if b, err := os.ReadFile(path); err == nil {
		if old, ok := parseAnswer(string(b)); !ok || old.Question != a.Question {
			return fmt.Errorf("%s.md holds another question, so word yours differently", slug)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(a.format()), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(out, "Saved agent-team/answers/%s.md. Commit it with your work.\n", slug)
	return nil
}

func answersDir(root string) string { return filepath.Join(root, "agent-team", "answers") }

// hashFile ignores line endings, so a Windows checkout gets the same result.
func hashFile(root, path string) (string, error) {
	p := filepath.FromSlash(path)
	if !filepath.IsLocal(p) {
		return "", fmt.Errorf("%q is not a path inside the repository", path)
	}
	b, err := os.ReadFile(filepath.Join(root, p))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.ReplaceAll(string(b), "\r\n", "\n")))
	return hex.EncodeToString(sum[:8]), nil
}

func (a *answer) format() string {
	status := "answered"
	if a.Undecided {
		status = "undecided"
	}
	var s strings.Builder
	fmt.Fprintf(&s, "---\nquestion: %s\nstatus: %s\ndate: %s\n", a.Question, status, a.Date)
	for _, f := range a.Files {
		fmt.Fprintf(&s, "file: %s %s\n", f.Hash, f.Path)
	}
	fmt.Fprintf(&s, "---\n\n%s\n", a.Body)
	return s.String()
}

func parseAnswer(s string) (answer, bool) {
	var a answer
	s, ok := strings.CutPrefix(strings.ReplaceAll(s, "\r", ""), "---\n")
	if !ok {
		return a, false
	}
	head, body, ok := strings.Cut(s, "\n---\n")
	if !ok {
		return a, false
	}
	for _, line := range strings.Split(head, "\n") {
		key, val, _ := strings.Cut(line, ": ")
		switch key {
		case "question":
			a.Question = val
		case "status":
			a.Undecided = val == "undecided"
		case "date":
			a.Date = val
		case "file":
			h, p, ok := strings.Cut(val, " ")
			if !ok {
				return a, false
			}
			a.Files = append(a.Files, answerFile{p, h})
		}
	}
	a.Body = strings.TrimSpace(body)
	return a, a.Question != "" && a.Body != ""
}

// changed lists the answer's files that are no longer what they were.
func (a *answer) changed(root string) []string {
	var out []string
	for _, f := range a.Files {
		if h, err := hashFile(root, f.Path); err != nil || h != f.Hash {
			out = append(out, f.Path)
		}
	}
	return out
}

func loadAnswers(root string) ([]answer, error) {
	entries, err := os.ReadDir(answersDir(root))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []answer
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".md") || !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(answersDir(root), e.Name()))
		if err != nil {
			return nil, err
		}
		if a, ok := parseAnswer(string(b)); ok {
			a.Name = e.Name()
			out = append(out, a)
		}
	}
	return out, nil
}

// searchTerms keeps the words worth matching, without a plural s.
func searchTerms(words string) []string {
	var out []string
	for _, w := range notWord.Split(strings.ToLower(words), -1) {
		if len(w) < 3 || slices.Contains(commonWords, w) {
			continue
		}
		if len(w) > 3 {
			w = strings.TrimSuffix(w, "s")
		}
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// score ranks a text, counting a match in its title twice. It is zero if too few
// of the terms are there: one is enough for a short search, two for a longer one.
func score(terms []string, title, rest string) int {
	title, rest = strings.ToLower(title), strings.ToLower(rest)
	found, total := 0, 0
	for _, t := range terms {
		switch {
		case strings.Contains(title, t):
			found, total = found+1, total+2
		case strings.Contains(rest, t):
			found, total = found+1, total+1
		}
	}
	if found < min(len(terms), 2) && len(terms) > 2 || found == 0 {
		return 0
	}
	return total
}

func runSearch(args []string, root string, store *Store, out io.Writer) error {
	if len(args) > 0 && args[0] == "help" {
		fmt.Fprint(out, answersHelp)
		return nil
	}
	fl := flag.NewFlagSet("search", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	n := fl.Int("n", 3, "")
	if err := fl.Parse(args); err != nil {
		return fmt.Errorf("%w (run watercooler search help)", err)
	}
	terms := searchTerms(strings.Join(fl.Args(), " "))
	if len(terms) == 0 || *n < 1 {
		return errors.New("say what to search for, in words of three letters or more")
	}

	answers, err := loadAnswers(root)
	if err != nil {
		return err
	}
	type hit struct{ score, i int }
	var hits []hit
	for i, a := range answers {
		var paths []string
		for _, f := range a.Files {
			paths = append(paths, f.Path)
		}
		if s := score(terms, a.Question, a.Body+" "+strings.Join(paths, " ")); s > 0 {
			hits = append(hits, hit{s, i})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	for _, h := range hits[:min(*n, len(hits))] {
		a := answers[h.i]
		status := "saved " + a.Date
		if a.Undecided {
			status += ", UNDECIDED"
		}
		fmt.Fprintf(out, "%s (%s)\n", a.Question, status)
		if c := a.changed(root); len(c) > 0 {
			fmt.Fprintf(out, "    OUT OF DATE? Changed since: %s. Check the code.\n", strings.Join(c, ", "))
		}
		fmt.Fprintln(out, indent(shorten(a.Body, shownBody)))
		fmt.Fprintf(out, "    in agent-team/answers/%s\n", a.Name)
	}

	chats, err := searchHelp(store, terms, *n)
	if err != nil {
		return err
	}
	if len(chats) > 0 {
		fmt.Fprintln(out, "From the help room (chat, not checked):")
		for _, c := range chats {
			fmt.Fprintln(out, c)
		}
	}
	if len(hits) == 0 && len(chats) == 0 {
		fmt.Fprintln(out, "Nothing saved matches.")
	}
	return nil
}

// searchHelp returns the best threads of the help room, each cut to its
// question and the reply that matches best. No other room is read.
func searchHelp(store *Store, terms []string, n int) ([]string, error) {
	evs, err := store.loadRoom("help", nil)
	if err != nil {
		return nil, err
	}
	sortEvents(evs)
	threads := map[string][]Event{}
	var order []string
	for _, e := range evs {
		if e.Kind != "message" {
			continue
		}
		id := threadOf(&e)
		if threads[id] == nil {
			order = append(order, id)
		}
		threads[id] = append(threads[id], e)
	}
	type hit struct {
		score int
		text  string
	}
	var hits []hit
	for _, id := range order {
		msgs := threads[id]
		var all strings.Builder
		for _, m := range msgs[1:] {
			all.WriteString(m.Text + " ")
		}
		s := score(terms, msgs[0].Text, all.String())
		if s == 0 {
			continue
		}
		line := func(e Event) string {
			return fmt.Sprintf("    %s: %s", e.From, shorten(strings.Join(strings.Fields(e.Text), " "), shownChat))
		}
		text := fmt.Sprintf("  thread %s\n%s", id, line(msgs[0]))
		if len(msgs) > 1 {
			best := msgs[1]
			for _, m := range msgs[2:] { // on a tie the later reply wins, as it may correct the earlier
				if score(terms, "", m.Text) >= score(terms, "", best.Text) {
					best = m
				}
			}
			text += "\n" + line(best)
		}
		hits = append(hits, hit{s, text})
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	var out []string
	for _, h := range hits[:min(n, len(hits))] {
		out = append(out, h.text)
	}
	return out, nil
}

// shorten cuts a text to at most n characters.
func shorten(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}
