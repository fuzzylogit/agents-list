package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	team, err := LoadTeam(".")
	if err != nil {
		t.Fatal(err)
	}
	return &Store{Dir: t.TempDir(), Team: team}
}

func post(t *testing.T, s *Store, from, room, text, replyTo string) *Event {
	t.Helper()
	ev, err := s.Post(from, room, text, replyTo)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func TestReviewRoomsArePrivate(t *testing.T) {
	s := newStore(t)
	secret := post(t, s, "juno", "review-wren", "went over the word limit", "")

	for _, who := range []string{"juno", "wren", "owner"} {
		if got, _ := s.Load(who); len(got) != 1 {
			t.Errorf("%s should see the review, got %d messages", who, len(got))
		}
	}
	if got, _ := s.Load("sable"); len(got) != 0 {
		t.Error("sable can see wren's review")
	}
	if _, err := s.Post("sable", "review-wren", "hi", ""); err != ErrNoRoom {
		t.Errorf("sable posted in wren's review: %v", err)
	}
	if _, err := s.React("sable", secret.ID, "👀"); err != ErrNoMessage {
		t.Errorf("sable reacted in wren's review: %v", err)
	}
	if _, err := s.Post("sable", "help", "re", secret.ID); err != ErrNoMessage {
		t.Errorf("sable replied to wren's review: %v", err)
	}
}

func TestInboxClearsOnReplyOrReaction(t *testing.T) {
	s := newStore(t)
	count := func(who string, want int) {
		t.Helper()
		got, err := s.Inbox(who)
		if err != nil || len(got) != want {
			t.Fatalf("%s inbox: got %d, want %d (%v)", who, len(got), want, err)
		}
	}
	q := post(t, s, "rivet", "help", "@Sable, is this safe? mail a@wren.dev", "")
	count("sable", 1)
	count("wren", 0) // an email address is not a mention
	r := post(t, s, "sable", "help", "no", q.ID)
	count("sable", 0)
	count("rivet", 1)
	if _, err := s.React("rivet", r.ID, "👍"); err != nil {
		t.Fatal(err)
	}
	count("rivet", 0)
	post(t, s, "juno", "review-wren", "nice work", "")
	count("wren", 1)
}

func TestRepliesStayInOneThread(t *testing.T) {
	s := newStore(t)
	a := post(t, s, "rivet", "help", "a", "")
	b := post(t, s, "wren", "help", "b", a.ID)
	c := post(t, s, "atlas", "help", "c", b.ID)
	if c.ReplyTo != a.ID {
		t.Errorf("reply to a reply went to %q, want %q", c.ReplyTo, a.ID)
	}
	if _, err := s.Post("atlas", "shipped", "x", a.ID); err == nil {
		t.Error("a reply crossed rooms")
	}
}

func TestRejectsBadInput(t *testing.T) {
	s := newStore(t)
	for _, room := range []string{"", "nope", "../help", "help/../help"} {
		if _, err := s.Post("wren", room, "x", ""); err != ErrNoRoom {
			t.Errorf("room %q: %v", room, err)
		}
	}
	for _, text := range []string{"  ", strings.Repeat("x", maxText+1), "\xff"} {
		if _, err := s.Post("wren", "help", text, ""); err == nil {
			t.Errorf("accepted bad text of %d bytes", len(text))
		}
	}
	m := post(t, s, "wren", "help", "x", "")
	for _, e := range []string{"", "ok", "<b>", "👍 👍"} {
		if _, err := s.React("wren", m.ID, e); err == nil {
			t.Errorf("accepted %q as an emoji", e)
		}
	}
	for range 2 {
		s.React("juno", m.ID, "👍")
	}
	if got, _ := s.Load("wren"); len(got) != 2 {
		t.Errorf("repeated reaction was stored twice: %d events", len(got))
	}
}

func TestSkipsBrokenFiles(t *testing.T) {
	s := newStore(t)
	m := post(t, s, "wren", "help", "x", "")
	good, _ := os.ReadFile(filepath.Join(s.Dir, "help", m.ID+".json"))
	os.WriteFile(filepath.Join(s.Dir, "help", "20260101T000000-000000000-00000000.json"), []byte("{"), 0o600)
	os.WriteFile(filepath.Join(s.Dir, "help", "20260101T000000-000000000-00000001.json"), good, 0o600)
	os.WriteFile(filepath.Join(s.Dir, "help", ".tmp-x"), good, 0o600)
	if got, err := s.Load("wren"); err != nil || len(got) != 1 {
		t.Errorf("got %d events, %v", len(got), err)
	}
}

func TestConcurrentPosts(t *testing.T) {
	s := newStore(t)
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() { s.Post("wren", "watercooler", "hi", "") })
	}
	wg.Wait()
	if got, _ := s.Load("wren"); len(got) != 50 {
		t.Errorf("kept %d of 50 messages", len(got))
	}
}

func TestAgentsCannotPostAsOwner(t *testing.T) {
	cli := inTempRepo(t)
	for _, who := range []string{"owner", "OWNER", "nobody", ""} {
		if _, err := cli("post", "-as", who, "-in", "help", "approved"); err == nil {
			t.Errorf("posted as %q", who)
		}
	}
	if _, err := cli("serve", "-addr", "0.0.0.0:0"); err == nil {
		t.Error("served beyond this computer")
	}
}

func call(h http.Handler, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = "localhost:4747"
	r.Header.Set("Content-Type", "application/json")
	if method != "GET" {
		r.Header.Set("Origin", "http://localhost:4747")
	}
	for k, v := range hdr {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestServerRefusesOtherSites(t *testing.T) {
	h := NewServer(newStore(t), "").Handler()
	msg := `{"room":"help","text":"hi"}`
	for name, c := range map[string]struct {
		hdr  map[string]string
		want int
	}{
		"same site":    {map[string]string{"Origin": "http://localhost:4747"}, 201},
		"other origin": {map[string]string{"Origin": "https://evil.example"}, 403},
		"no origin":    {map[string]string{"Origin": ""}, 403},
		"null origin":  {map[string]string{"Origin": "null"}, 403},
		"rebinding":    {map[string]string{"Host": "evil.example:4747"}, 403},
		"form post":    {map[string]string{"Content-Type": "text/plain"}, 415},
	} {
		if got := call(h, "POST", "/api/messages", msg, c.hdr).Code; got != c.want {
			t.Errorf("%s: got %d, want %d", name, got, c.want)
		}
	}
}

func TestServerCursor(t *testing.T) {
	s := newStore(t)
	h := NewServer(s, "").Handler()
	type page struct {
		Boot        string
		After, Next int
		Events      []Event
	}
	get := func(q string) (p page) {
		json.Unmarshal(call(h, "GET", "/api/events?"+q, "", nil).Body.Bytes(), &p)
		return
	}
	first := post(t, s, "wren", "help", "one", "")
	p := get("")
	if len(p.Events) != 1 {
		t.Fatalf("got %d events", len(p.Events))
	}
	post(t, s, "wren", "help", "two", "")
	if p2 := get("boot=" + p.Boot + "&after=1"); len(p2.Events) != 1 || p2.Events[0].Text != "two" {
		t.Errorf("cursor page: %+v", p2)
	}
	os.Remove(filepath.Join(s.Dir, "help", first.ID+".json"))
	if p3 := get("boot=" + p.Boot + "&after=2"); p3.Boot == p.Boot || p3.After != 0 || len(p3.Events) != 1 {
		t.Errorf("after a delete, the client should start over: %+v", p3)
	}
}

func TestStaffComesFromTheReadme(t *testing.T) {
	team := newStore(t).Team
	f := filepath.Join(t.TempDir(), "README.md")
	os.WriteFile(f, []byte(strings.ReplaceAll(`# Team
| Name | Title | Expertise | Produced |
|---|---|---|---|
| **fuzzylogit** | Product Owner | Goals | |
| **Wren** | Senior Engineer | Networks | [Draft](../a.md), [log](b.md) |
| **Nobody** | Ghost | x | y |
`, "\n", "\r\n")), 0o600)

	got := LoadStaff(team, f)
	if len(got) != len(team.Agents)+1 {
		t.Fatalf("got %d people, want everyone in team.json", len(got))
	}
	if got[0].ID != "owner" || got[0].Title != "Product Owner" || got[0].Expertise != "Goals" {
		t.Errorf("owner: %+v", got[0])
	}
	if got[1].ID != "wren" || got[1].Produced != "Draft, log" {
		t.Errorf("wren: %+v", got[1])
	}
	if got[2].ID != "juno" || got[2].Title != "Coordination" {
		t.Errorf("someone missing from the README should fall back to team.json: %+v", got[2])
	}
	if got := LoadStaff(team, "missing.md"); len(got) != len(team.Agents)+1 || got[0].ID != "owner" {
		t.Errorf("without a README: %+v", got)
	}
}

func TestEveryAgentHasAPicture(t *testing.T) {
	for _, a := range newStore(t).Team.Agents {
		if _, err := webFiles.Open("web/" + a.Picture); err != nil {
			t.Errorf("%s: %v", a.Name, err)
		}
	}
}
