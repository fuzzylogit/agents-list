package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSavedAnswers(t *testing.T) {
	root := t.TempDir()
	code := filepath.Join(root, "tasks.go")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(code, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("one\ntwo\n")
	store := &Store{Dir: t.TempDir(), Team: &Team{Rooms: []Room{{ID: "help"}, {ID: "review-wren", Private: true}}}}
	save := func(args ...string) error {
		return runAnswer(args, strings.NewReader(""), root, time.Unix(0, 0), &strings.Builder{})
	}
	search := func(words ...string) string {
		t.Helper()
		var out strings.Builder
		if err := runSearch(words, root, store, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	if err := save("-q", "Do time limits share a queue with exports?", "-files", "tasks.go", "Yes, the default one."); err != nil {
		t.Fatal(err)
	}
	got := search("time", "limit", "queues")
	if !strings.Contains(got, "Yes, the default one.") || strings.Contains(got, "OUT OF DATE") {
		t.Fatalf("fresh answer: %s", got)
	}
	write("one\r\ntwo\r\n")
	if got := search("queue"); strings.Contains(got, "OUT OF DATE") {
		t.Fatalf("line endings alone: %s", got)
	}
	write("three\n")
	if got := search("queue"); !strings.Contains(got, "Changed since: tasks.go") {
		t.Fatalf("changed file: %s", got)
	}
	if err := os.Remove(code); err != nil {
		t.Fatal(err)
	}
	if got := search("queue"); !strings.Contains(got, "Changed since: tasks.go") {
		t.Fatalf("removed file: %s", got)
	}
	if got := search("portraits"); !strings.Contains(got, "Nothing saved matches") {
		t.Fatalf("no match: %s", got)
	}

	write("four\n")
	// Saving the same question replaces it. A different one may not take its file.
	if err := save("-q", "Do time limits share a queue with exports?", "-files", "tasks.go", "-undecided", "Maybe."); err != nil {
		t.Fatal(err)
	}
	if got := search("queue"); !strings.Contains(got, "UNDECIDED") || !strings.Contains(got, "Maybe.") || strings.Contains(got, "default one") {
		t.Fatalf("replaced: %s", got)
	}
	for name, args := range map[string][]string{
		"same file name": {"-q", "do time limits share a queue with exports", "-files", "tasks.go", "x"},
		"outside":        {"-q", "q", "-files", "../secret", "x"},
		"missing file":   {"-q", "q", "-files", "gone.go", "x"},
		"no files":       {"-q", "q", "x"},
		"two lines":      {"-q", "q\nstatus: answered", "-files", "tasks.go", "x"},
		"too long":       {"-q", "q", "-files", "tasks.go", strings.Repeat("x", maxAnswer+1)},
	} {
		if save(args...) == nil {
			t.Errorf("%s: saved", name)
		}
	}
}

func TestSearchReadsOnlyTheHelpRoom(t *testing.T) {
	team := &Team{Rooms: []Room{{ID: "help"}, {ID: "review-wren", Private: true}}}
	store := &Store{Dir: t.TempDir(), Team: team}
	at := 0
	post := func(room, from, text, replyTo string) string {
		t.Helper()
		at++
		ev := &Event{Kind: "message", Room: room, From: from, Text: text, ReplyTo: replyTo, At: time.Unix(int64(at), 0)}
		ev.ID = newID(ev.At)
		if err := writeFile(filepath.Join(store.Dir, room), ev.ID, ev); err != nil {
			t.Fatal(err)
		}
		return ev.ID
	}
	q := post("help", "piper", "Who numbers host reports?", "")
	post("help", "wren", "The host reports carry no number.", q)
	post("help", "sable", "Correction: host reports need a number "+strings.Repeat("y", 1000), q)
	post("review-wren", "juno", "host reports secretword", "")

	var out strings.Builder
	if err := runSearch([]string{"host", "reports"}, t.TempDir(), store, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "Who numbers") || !strings.Contains(got, "Correction") {
		t.Fatalf("help thread: %s", got)
	}
	if strings.Contains(got, "secretword") || len(got) > 700 {
		t.Fatalf("too much: %s", got)
	}
}
