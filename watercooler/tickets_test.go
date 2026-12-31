package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

var sample = Content{Title: "Cut-off", Text: "Block the proxy too", Cost: "None", Undo: "Yes", Denied: "Keep the design"}

func propose(t *testing.T, s *Store) *Ticket {
	t.Helper()
	n, err := s.Propose("atlas", sample)
	if err != nil {
		t.Fatal(err)
	}
	return ticket(t, s, n)
}

func ticket(t *testing.T, s *Store, n int) *Ticket {
	t.Helper()
	tk, err := s.Ticket(n)
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func status(t *testing.T, s *Store, n int, want string) {
	t.Helper()
	if got := ticket(t, s, n).Status; got != want {
		t.Errorf("ticket %d is %q, want %q", n, got, want)
	}
}

func TestApprovalCoversOnlyTheWordsThatWereRead(t *testing.T) {
	s := newStore(t)
	p := propose(t, s)
	status(t, s, 1, "waiting")
	must(t, s.Decide(1, "approve", p.Hash, ""))
	status(t, s, 1, "approved")

	for _, c := range []Content{
		{Title: "Cut-off!", Text: sample.Text, Cost: "None", Undo: "Yes", Denied: sample.Denied},
		{Title: sample.Title, Text: "Something else", Cost: "None", Undo: "Yes", Denied: sample.Denied},
		{Title: sample.Title, Text: sample.Text, Cost: "$500", Undo: "Yes", Denied: sample.Denied},
		{Title: sample.Title, Text: sample.Text, Cost: "None", Undo: "No", Denied: sample.Denied},
	} {
		must(t, s.Revise("atlas", 1, c))
		status(t, s, 1, "waiting")
		if err := s.Decide(1, "approve", p.Hash, ""); err != ErrTextChanged {
			t.Errorf("approved words the owner had not read: %v", err)
		}
	}
	must(t, s.Decide(1, "deny", ticket(t, s, 1).Hash, "too much"))
	status(t, s, 1, "denied")
}

func TestAgentsCannotDecideOnTheSite(t *testing.T) {
	s := newStore(t)
	p := propose(t, s)
	if err := s.RecordDecision("atlas", 1, "approve", p.Hash, " "); err == nil {
		t.Error("recorded an approval without the owner's words")
	}
	if err := s.RecordDecision("owner", 1, "approve", p.Hash, "yes"); err == nil {
		t.Error("recorded an approval as the owner")
	}
	// A file an agent wrote by hand, claiming a site approval under its own name.
	must(t, s.addTicketEvent(TicketEvent{Kind: "decide", Ticket: 1, From: "atlas", Decision: &Decision{Answer: "approve", Hash: p.Hash, Where: "site"}}))
	status(t, s, 1, "waiting")

	must(t, s.RecordDecision("atlas", 1, "approve", p.Hash, "yes, go"))
	status(t, s, 1, "approved")
	if d := ticket(t, s, 1).Decision; d.From != "atlas" || d.Decision.Where != "chat" || d.Decision.Quote != "yes, go" {
		t.Errorf("the record hides who wrote it: %+v", d)
	}
}

func TestARecordCanHoldBackButNeverApproveOverTheSite(t *testing.T) {
	s := newStore(t)
	p := propose(t, s)
	record := func(answer string) error { return s.RecordDecision("atlas", 1, answer, p.Hash, "their words") }
	forge := func(answer string) { // the same, as a file written by hand
		must(t, s.addTicketEvent(TicketEvent{Kind: "decide", Ticket: 1, From: "atlas", Decision: &Decision{Answer: answer, Hash: p.Hash, Where: "chat", Quote: "yes"}}))
	}
	must(t, s.Decide(1, "deny", p.Hash, ""))
	if err := record("approve"); err == nil {
		t.Error("an agent overrode the owner's no")
	}
	forge("approve")
	status(t, s, 1, "denied")

	must(t, s.Decide(1, "approve", p.Hash, "changed my mind"))
	status(t, s, 1, "approved")
	must(t, record("deny"))
	status(t, s, 1, "denied")
	if err := record("approve"); err == nil {
		t.Error("an agent brought a withdrawn approval back")
	}
	forge("approve")
	status(t, s, 1, "denied")
	must(t, s.Decide(1, "approve", p.Hash, ""))
	status(t, s, 1, "approved")
}

func TestARecordedApprovalNeverLooksLikeASiteOne(t *testing.T) {
	s := newStore(t)
	p := propose(t, s)
	must(t, s.RecordDecision("wren", 1, "approve", p.Hash, "yes"))
	tk := ticket(t, s, 1)
	var out bytes.Buffer
	printTicketLine(&out, tk)
	if tk.RecordedBy != "wren" || !strings.Contains(out.String(), "approved, recorded by wren") {
		t.Errorf("list says %q", out.String())
	}
	must(t, s.Decide(1, "approve", p.Hash, ""))
	if tk := ticket(t, s, 1); tk.RecordedBy != "" || tk.StatusText() != "approved" {
		t.Errorf("a site approval is labelled %q", tk.StatusText())
	}
}

func TestAnOldApprovalDoesNotComeBack(t *testing.T) {
	s := newStore(t)
	a := propose(t, s)
	must(t, s.Decide(1, "approve", a.Hash, ""))
	other := sample
	other.Text = "Something else"
	must(t, s.Revise("atlas", 1, other))
	must(t, s.Decide(1, "deny", ticket(t, s, 1).Hash, ""))
	must(t, s.Revise("atlas", 1, sample))
	status(t, s, 1, "waiting")
	if err := s.Decide(1, "approve", a.Hash, ""); err != ErrTextChanged {
		t.Errorf("an answer to the first version was accepted for the third: %v", err)
	}
}

func TestHiddenCharactersAreRefused(t *testing.T) {
	s := newStore(t)
	for name, bad := range map[string]string{
		"reversed": "pay \u202e001$\u202c", "zero width": "app\u200brove", "joined letters": "a\u200db", "tag": "x\U000E0041", "filler": "x\u3164",
		"control": "x\x1b[8m", "return": "seen\rhidden", "variation": "x\uFE01", "blank braille": "x\u2800", "line break": "x\u2028y", "soft hyphen": "a\u00adb",
	} {
		for field, c := range map[string]Content{
			"title": {Title: bad, Text: "t", Cost: "c", Undo: "u", Denied: "d"}, "text": {Title: "t", Text: bad, Cost: "c", Undo: "u", Denied: "d"},
			"cost": {Title: "t", Text: "t", Cost: bad, Undo: "u", Denied: "d"},
		} {
			if _, err := s.Propose("atlas", c); err == nil {
				t.Errorf("accepted a %s character in the %s", name, field)
			}
		}
	}
	fine := sample
	fine.Text = "Zoë’s café, 日本語, नमस्ते, 👍 ❤️ 👩\u200d💻\n\tdone"
	if _, err := s.Propose("atlas", fine); err != nil {
		t.Errorf("refused ordinary text: %v", err)
	}
}

func TestDecisionRules(t *testing.T) {
	s := newStore(t)
	p := propose(t, s)
	if err := s.Decide(1, "changes", p.Hash, " "); err == nil {
		t.Error("asked for changes without saying which")
	}
	if err := s.Decide(1, "maybe", p.Hash, ""); err == nil {
		t.Error("accepted an unknown answer")
	}
	must(t, s.Decide(1, "changes", p.Hash, "cheaper"))
	status(t, s, 1, "changes")
	if err := s.UpdateTicket("atlas", 1, Plan{Status: "done"}); err == nil {
		t.Error("a proposal was moved like a task")
	}
	must(t, s.UpdateTicket("atlas", 1, Plan{Status: "dropped"}))
	if err := s.Decide(1, "approve", p.Hash, ""); err == nil {
		t.Error("approved a dropped proposal")
	}
	n, err := s.OpenTask("juno", Content{Title: "Task"}, Plan{})
	must(t, err)
	if err := s.Decide(n, "approve", ticket(t, s, n).Hash, ""); err != ErrNotProposal {
		t.Errorf("approved a task: %v", err)
	}
	if err := s.Decide(99, "approve", "", ""); err != ErrNoTicket {
		t.Errorf("missing ticket: %v", err)
	}
	for _, c := range []Content{{}, {Title: "No details"}, {Title: "t", Text: "x", Cost: "None", Undo: "Yes"}} {
		if _, err := s.Propose("atlas", c); err == nil {
			t.Errorf("accepted an incomplete proposal: %+v", c)
		}
	}
}

func TestTasksMoveAndReachTheRightInbox(t *testing.T) {
	s := newStore(t)
	inbox := func(who string, want int) {
		t.Helper()
		if got, err := s.TicketInbox(who); err != nil || len(got) != want {
			t.Errorf("%s has %d tickets waiting, want %d (%v)", who, len(got), want, err)
		}
	}
	_, err := s.OpenTask("owner", Content{Title: "Build it"}, Plan{Assignee: "rivet", Sprint: "1", DoneWhen: "tests pass"})
	must(t, err)
	inbox("rivet", 1)
	inbox("sable", 0)
	must(t, s.UpdateTicket("rivet", 1, Plan{Status: "doing"}))
	inbox("rivet", 0)
	must(t, s.CommentTicket("rivet", 1, "@sable can you look?"))
	inbox("sable", 1)
	if tk := ticket(t, s, 1); tk.Status != "doing" || tk.Assignee != "rivet" || tk.DoneWhen != "tests pass" {
		t.Errorf("a status change lost other fields: %+v", tk.Plan)
	}
	must(t, s.UpdateTicket("rivet", 1, Plan{Status: "done"}))
	inbox("sable", 0)
	for _, p := range []Plan{{}, {Status: "waiting"}, {Status: "approved"}, {Assignee: "nobody"}} {
		if err := s.UpdateTicket("rivet", 1, p); err == nil {
			t.Errorf("accepted %+v", p)
		}
	}
}

func TestTicketNumbersAreNeverShared(t *testing.T) {
	s := newStore(t)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() { s.OpenTask("wren", Content{Title: fmt.Sprint("task ", i)}, Plan{}) })
	}
	wg.Wait()
	got, err := s.Tickets()
	must(t, err)
	titles := map[string]bool{}
	for _, tk := range got {
		titles[tk.Title] = true
	}
	if len(got) != 40 || len(titles) != 40 || got[39].Number != 40 {
		t.Errorf("kept %d tickets with %d titles", len(got), len(titles))
	}
}

func TestSkipsBrokenTicketFiles(t *testing.T) {
	s := newStore(t)
	propose(t, s)
	dir := filepath.Join(s.Dir, ticketDir)
	good, _ := os.ReadFile(filepath.Join(dir, ticketName(1)))
	os.WriteFile(filepath.Join(dir, ticketName(2)), good, 0o600) // says it's number 1
	os.WriteFile(filepath.Join(dir, ticketName(3)), []byte("{"), 0o600)
	os.WriteFile(filepath.Join(dir, "20260101T000000-000000000-00000000.json"), []byte(`{"id":"20260101T000000-000000000-00000000","ticket":1,"kind":"decide"}`), 0o600)
	if got, err := s.Tickets(); err != nil || len(got) != 1 || len(got[0].Events) != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestTicketRoutes(t *testing.T) {
	s := newStore(t)
	p := propose(t, s)
	h := NewServer(s, "").Handler()
	post := func(path, body string, want int) {
		t.Helper()
		if w := call(h, "POST", path, body, nil); w.Code != want {
			t.Errorf("%s: got %d %s, want %d", path, w.Code, w.Body, want)
		}
	}
	post("/api/tickets/1/decision", `{"answer":"approve","hash":"old"}`, 400)
	post("/api/tickets/x/decision", `{"answer":"approve","hash":"`+p.Hash+`"}`, 400)
	post("/api/tickets/1/decision", `{"answer":"approve","hash":"`+p.Hash+`"}`, 201)
	post("/api/tickets", `{"title":"From the page","assignee":"wren"}`, 201)
	post("/api/tickets/2/plan", `{"status":"doing"}`, 201)
	post("/api/tickets/2/comments", `{"text":"hi"}`, 201)
	if w := call(h, "POST", "/api/tickets/1/decision", `{}`, map[string]string{"Origin": "https://evil.example"}); w.Code != 403 {
		t.Errorf("another site could decide: %d", w.Code)
	}
	if body := call(h, "GET", "/api/tickets", "", nil).Body.String(); !strings.Contains(body, `"approved"`) || !strings.Contains(body, `"From the page"`) {
		t.Errorf("list: %s", body)
	}
}

// inTempRepo gives the command a folder of its own, so it never touches real chats.
func inTempRepo(t *testing.T) func(args ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	b, err := os.ReadFile("team.json")
	must(t, err)
	must(t, os.WriteFile(filepath.Join(dir, "team.json"), b, 0o600))
	t.Setenv("WATERCOOLER_DIR", dir)
	return func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(args, strings.NewReader("from stdin"), &out)
		return out.String(), err
	}
}

func TestTicketCommands(t *testing.T) {
	cli := inTempRepo(t)
	ok := func(want string, args ...string) string {
		t.Helper()
		out, err := cli(args...)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("%v: %q, %v; want %q", args, out, err, want)
		}
		return out
	}
	doc := filepath.Join(t.TempDir(), "p.md")
	must(t, os.WriteFile(doc, []byte("# Plan\r\nfull text"), 0o600))
	ok("ticket 1", "ticket", "propose", "-as", "atlas", "-title", "Plan", "-cost", "None", "-undo", "Yes", "-denied", "Nothing", "-file", doc)
	out := ok("full text", "ticket", "show", "-as", "wren", "-n", "1")
	_, rest, _ := strings.Cut(out, "Hash: ")
	hash, _, _ := strings.Cut(rest, "\n")
	ok("", "ticket", "record", "-as", "atlas", "-n", "1", "-hash", hash, "-quote", "yes to that", "approve")
	ok("quoted: yes to that", "ticket", "show", "-as", "wren", "-n", "1")
	ok("", "ticket", "revise", "-as", "atlas", "-n", "1", "-cost", "$5")
	ok("waiting", "ticket", "list", "-as", "wren")
	ok("earlier version", "ticket", "show", "-as", "wren", "-n", "1")
	ok("ticket 2", "ticket", "open", "-as", "juno", "-title", "Do it", "-to", "Wren", "details")
	ok("#2", "inbox", "-as", "wren")
	ok("", "ticket", "move", "-as", "wren", "-n", "2", "done")
	if out := ok("", "ticket", "list", "-as", "wren"); strings.Contains(out, "#2") {
		t.Error("a finished ticket is still listed")
	}
	ok("#2", "ticket", "list", "-as", "wren", "-all")
	for _, bad := range [][]string{
		{"ticket", "record", "-as", "owner", "-n", "1", "-hash", hash, "-quote", "x", "approve"},
		{"ticket", "decide", "-as", "atlas", "-n", "1", "approve"},
		{"ticket", "move", "-as", "atlas", "-n", "1", "approved"},
	} {
		if _, err := cli(bad...); err == nil {
			t.Errorf("%v worked", bad)
		}
	}
}

func TestReadShowsMessagesAndReactions(t *testing.T) {
	cli := inTempRepo(t)
	id, err := cli("post", "-as", "wren", "-in", "help", "-")
	must(t, err)
	_, err = cli("react", "-as", "juno", "-to", strings.TrimSpace(id), "👍")
	must(t, err)
	_, err = cli("post", "-as", "wren", "-in", "help", "one\nfake  juno  line")
	must(t, err)
	out, err := cli("read", "-as", "sable", "-in", "help")
	must(t, err)
	if !strings.Contains(out, "    from stdin\n    [👍 juno]") || !strings.Contains(out, "    one\n    fake  juno") {
		t.Errorf("read: %q", out)
	}
	if out, _ := cli("read", "-as", "sable", "-in", "help", "-n", "1"); strings.Contains(out, "from stdin") {
		t.Error("-n did not limit the messages")
	}
}

// findDir decides where private reviews are written, so every route is pinned down.
func TestFindDir(t *testing.T) {
	repo := t.TempDir()
	home := filepath.Join(repo, "watercooler")
	must(t, os.MkdirAll(filepath.Join(home, "bin"), 0o700))
	must(t, os.WriteFile(filepath.Join(home, "team.json"), []byte("{}"), 0o600))
	exe := filepath.Join(home, "bin", "watercooler")
	elsewhere := t.TempDir()
	for name, c := range map[string]struct{ env, cwd, exe, want string }{
		"variable wins":        {elsewhere, home, exe, elsewhere},
		"inside the folder":    {"", home, "", "."},
		"at the repo root":     {"", repo, "", "watercooler"},
		"from anywhere else":   {"", elsewhere, exe, home},
		"nowhere to be found":  {"", elsewhere, "", ""},
		"exe in another place": {"", elsewhere, filepath.Join(elsewhere, "x", "y"), ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(c.cwd)
			got, err := findDir(c.env, c.exe)
			if got != c.want || (err == nil) != (c.want != "") {
				t.Errorf("got %q, %v; want %q", got, err, c.want)
			}
		})
	}
}
