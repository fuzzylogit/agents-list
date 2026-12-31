package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Tickets are stored like messages: small files that are added and never changed.
// The first file claims the ticket's number. Every later one is a TicketEvent.
// A ticket's current state is worked out by replaying them.

// Content is what a proposal asks for. A decision covers exactly these words.
type Content struct {
	Title  string `json:"title"`
	Text   string `json:"text"`
	Cost   string `json:"cost,omitempty"`
	Undo   string `json:"undo,omitempty"`   // can it be undone?
	Denied string `json:"denied,omitempty"` // what happens if it's denied
}

// Hash identifies the exact words in one revision. The revision's id is part of it, so
// going back to earlier words doesn't bring an old approval back.
func (c Content) Hash(revision string) string {
	b, _ := json.Marshal(struct {
		Revision string
		Content
	}{revision, c})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type Plan struct {
	Status   string `json:"status,omitempty"`
	Assignee string `json:"assignee,omitempty"`
	Sprint   string `json:"sprint,omitempty"`
	DoneWhen string `json:"done_when,omitempty"`
}

type Decision struct {
	Answer  string `json:"answer"` // approve, deny or changes
	Hash    string `json:"hash"`
	Where   string `json:"where"` // "site", or "chat" when an agent recorded it
	Quote   string `json:"quote,omitempty"`
	Comment string `json:"comment,omitempty"`
}

type TicketEvent struct {
	ID       string    `json:"id"`
	Ticket   int       `json:"ticket"`
	Kind     string    `json:"kind"` // open, propose, plan, revise, comment or decide
	From     string    `json:"from"`
	At       time.Time `json:"at"`
	Content  *Content  `json:"content,omitempty"`
	Plan     *Plan     `json:"plan,omitempty"`
	Decision *Decision `json:"decision,omitempty"`
	Comment  string    `json:"comment,omitempty"`
}

type Ticket struct {
	Number   int  `json:"number"`
	Proposal bool `json:"proposal"`
	Content
	Plan
	Hash     string       `json:"hash"`
	From     string       `json:"from"`
	Decision *TicketEvent `json:"decision,omitempty"` // the one that counts now
	// RecordedBy is set when an agent wrote the decision down, so it never looks like
	// one fuzzylogit made on the site.
	RecordedBy string        `json:"recorded_by,omitempty"`
	Blocks     []Block       `json:"blocks"` // the text, ready to show
	revision   string        // the event that set the current words
	Events     []TicketEvent `json:"events"`
}

const (
	ticketDir     = "tickets"
	maxTicketText = 40000
)

var (
	taskStatuses   = []string{"todo", "doing", "review", "done", "dropped"}
	decided        = map[string]string{"approve": "approved", "deny": "denied", "changes": "changes"}
	ErrNoTicket    = errors.New("no such ticket")
	ErrNotProposal = errors.New("that ticket is a task, so there is nothing to approve")
	ErrTextChanged = errors.New("the proposal changed since you opened it, so read it again")
	ticketFile     = regexp.MustCompile(`^ticket-(\d{4,})\.json$`)
)

func (s *Store) Tickets() ([]Ticket, error) {
	dir := filepath.Join(s.Dir, ticketDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	byNumber := map[int]*Ticket{}
	var later []TicketEvent
	for _, e := range entries {
		id, isJSON := strings.CutSuffix(e.Name(), ".json")
		first := ticketFile.MatchString(e.Name())
		if !isJSON || !e.Type().IsRegular() || (!first && !eventID.MatchString(id)) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var ev TicketEvent
		if json.Unmarshal(b, &ev) != nil {
			continue
		}
		if !first {
			if ev.ID == id {
				later = append(later, ev)
			}
			continue
		}
		if e.Name() != ticketName(ev.Ticket) || ev.Content == nil || (ev.Kind != "open" && ev.Kind != "propose") {
			continue
		}
		t := &Ticket{Number: ev.Ticket, Proposal: ev.Kind == "propose", Content: *ev.Content, revision: ev.ID, From: ev.From, Events: []TicketEvent{ev}}
		if ev.Plan != nil {
			t.Plan = *ev.Plan
		}
		byNumber[t.Number] = t
	}
	sort.Slice(later, func(i, j int) bool { return later[i].ID < later[j].ID })
	for _, ev := range later {
		if t := byNumber[ev.Ticket]; t != nil {
			t.apply(ev)
		}
	}
	out := make([]Ticket, 0, len(byNumber))
	for _, t := range byNumber {
		t.settle(s.Team.Owner.ID)
		out = append(out, *t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

func (t *Ticket) apply(ev TicketEvent) {
	switch {
	case ev.Kind == "revise" && t.Proposal && ev.Content != nil:
		t.Content, t.revision = *ev.Content, ev.ID
	case ev.Kind == "plan" && ev.Plan != nil:
		set := func(to *string, v string) {
			if v != "" {
				*to = v
			}
		}
		set(&t.Status, ev.Plan.Status)
		set(&t.Assignee, ev.Plan.Assignee)
		set(&t.Sprint, ev.Plan.Sprint)
		set(&t.DoneWhen, ev.Plan.DoneWhen)
	case ev.Kind == "decide" && t.Proposal && ev.Decision != nil:
	case ev.Kind == "comment":
	default:
		return
	}
	t.Events = append(t.Events, ev)
}

// settle works out a proposal's status. Only decisions on the current revision count.
// An agent's record can hold a proposal back, but once the owner has answered on the
// site, a record can never approve it.
func (t *Ticket) settle(owner string) {
	t.Hash = t.Content.Hash(t.revision)
	t.Blocks = blocks(t.Text)
	if !t.Proposal {
		return
	}
	onSite := false
	for i := range t.Events {
		ev := &t.Events[i]
		if ev.Kind != "decide" || ev.Decision.Hash != t.Hash || decided[ev.Decision.Answer] == "" {
			continue
		}
		switch {
		case ev.From == owner && ev.Decision.Where == "site":
			t.Decision, t.RecordedBy, onSite = ev, "", true
		case ev.From != owner && ev.Decision.Where == "chat" && ev.Decision.Quote != "" && (!onSite || ev.Decision.Answer != "approve"):
			t.Decision, t.RecordedBy = ev, ev.From
		}
	}
	switch {
	case t.Status == "dropped":
	case t.Decision != nil:
		t.Status = decided[t.Decision.Decision.Answer]
	default:
		t.Status = "waiting"
	}
}

func (t *Ticket) answeredOnSite(owner string) bool {
	return slices.ContainsFunc(t.Events, func(e TicketEvent) bool {
		return e.Kind == "decide" && e.From == owner && e.Decision.Where == "site" && e.Decision.Hash == t.Hash
	})
}

// StatusText is the status in words, including who recorded a decision.
func (t *Ticket) StatusText() string {
	if t.RecordedBy != "" && t.Status != "dropped" {
		return t.Status + ", recorded by " + t.RecordedBy
	}
	return t.Status
}

func (s *Store) Ticket(n int) (*Ticket, error) {
	all, err := s.Tickets()
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Number == n {
			return &all[i], nil
		}
	}
	return nil, ErrNoTicket
}

func ticketName(n int) string { return fmt.Sprintf("ticket-%04d.json", n) }

func checkText(what, s string, max int, required bool) error {
	if required && strings.TrimSpace(s) == "" {
		return fmt.Errorf("%s is missing", what)
	}
	if len(s) > max || !utf8.ValidString(s) {
		return fmt.Errorf("%s must be valid text of at most %d bytes", what, max)
	}
	if r, found := hiddenRune(s); found {
		return fmt.Errorf("%s has a character people can't see (%s)", what, r)
	}
	return nil
}

func checkContent(c Content, proposal bool) error {
	return errors.Join(
		checkText("the title", c.Title, 200, true),
		checkText("the text", c.Text, maxTicketText, proposal),
		checkText("the cost", c.Cost, 500, proposal),
		checkText("whether it can be undone", c.Undo, 500, proposal),
		checkText("what happens if it's denied", c.Denied, 500, proposal),
	)
}

func (s *Store) checkPlan(p Plan) error {
	if p.Status != "" && !slices.Contains(taskStatuses, p.Status) {
		return fmt.Errorf("the status must be one of %s", strings.Join(taskStatuses, ", "))
	}
	if p.Assignee != "" && p.Assignee != s.Team.Owner.ID && s.Team.Agent(p.Assignee) == nil {
		return fmt.Errorf("nobody on the team has the id %q", p.Assignee)
	}
	return errors.Join(checkText("the sprint", p.Sprint, 40, false), checkText("done when", p.DoneWhen, 1000, false))
}

func (s *Store) OpenTask(from string, c Content, p Plan) (int, error) {
	if p.Status == "" {
		p.Status = "todo"
	}
	if err := errors.Join(checkContent(c, false), s.checkPlan(p)); err != nil {
		return 0, err
	}
	return s.openTicket(TicketEvent{Kind: "open", From: from, Content: &c, Plan: &p})
}

func (s *Store) Propose(from string, c Content) (int, error) {
	if err := checkContent(c, true); err != nil {
		return 0, err
	}
	return s.openTicket(TicketEvent{Kind: "propose", From: from, Content: &c})
}

// openTicket takes the next free number. Creating the file fails if another agent
// just took that number, so two tickets can never share one.
func (s *Store) openTicket(ev TicketEvent) (int, error) {
	dir := filepath.Join(s.Dir, ticketDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	n := 1
	for _, e := range entries {
		if m := ticketFile.FindStringSubmatch(e.Name()); m != nil {
			var used int
			fmt.Sscanf(m[1], "%d", &used)
			n = max(n, used+1)
		}
	}
	ev.At = time.Now().UTC()
	ev.ID = newID(ev.At)
	for {
		ev.Ticket = n
		b, err := json.MarshalIndent(ev, "", "  ")
		if err != nil {
			return 0, err
		}
		f, err := os.OpenFile(filepath.Join(dir, ticketName(n)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			n++
			continue
		}
		if err != nil {
			return 0, err
		}
		_, err = f.Write(b)
		return n, errors.Join(err, f.Close())
	}
}

func (s *Store) addTicketEvent(ev TicketEvent) error {
	ev.At = time.Now().UTC()
	ev.ID = newID(ev.At)
	return writeFile(filepath.Join(s.Dir, ticketDir), ev.ID, ev)
}

func (s *Store) UpdateTicket(from string, n int, p Plan) error {
	t, err := s.Ticket(n)
	if err != nil {
		return err
	}
	if p == (Plan{}) {
		return errors.New("nothing to change")
	}
	if t.Proposal && p != (Plan{Status: "dropped"}) {
		return errors.New("a proposal can only be dropped. Open a task for the work once it's approved")
	}
	if err := s.checkPlan(p); err != nil {
		return err
	}
	return s.addTicketEvent(TicketEvent{Kind: "plan", Ticket: n, From: from, Plan: &p})
}

func (s *Store) Revise(from string, n int, c Content) error {
	t, err := s.Ticket(n)
	if err != nil {
		return err
	}
	if !t.Proposal {
		return ErrNotProposal
	}
	if err := checkContent(c, true); err != nil {
		return err
	}
	return s.addTicketEvent(TicketEvent{Kind: "revise", Ticket: n, From: from, Content: &c})
}

func (s *Store) CommentTicket(from string, n int, text string) error {
	if _, err := s.Ticket(n); err != nil {
		return err
	}
	if err := checkText("the comment", text, maxText, true); err != nil {
		return err
	}
	return s.addTicketEvent(TicketEvent{Kind: "comment", Ticket: n, From: from, Comment: strings.TrimSpace(text)})
}

// Decide is the owner answering on the site. The hash is of the words they were shown.
func (s *Store) Decide(n int, answer, hash, comment string) error {
	return s.decide(s.Team.Owner.ID, n, Decision{Answer: answer, Hash: hash, Where: "site", Comment: strings.TrimSpace(comment)})
}

// RecordDecision is an agent writing down what the owner said somewhere else.
func (s *Store) RecordDecision(from string, n int, answer, hash, quote string) error {
	if from == s.Team.Owner.ID {
		return errors.New("the product owner decides on the site")
	}
	if err := checkText("the product owner's own words (-quote)", quote, 2000, true); err != nil {
		return err
	}
	return s.decide(from, n, Decision{Answer: answer, Hash: hash, Where: "chat", Quote: strings.TrimSpace(quote)})
}

func (s *Store) decide(from string, n int, d Decision) error {
	t, err := s.Ticket(n)
	if err != nil {
		return err
	}
	switch {
	case !t.Proposal:
		return ErrNotProposal
	case t.Status == "dropped":
		return errors.New("that proposal was dropped")
	case decided[d.Answer] == "":
		return errors.New("the answer must be approve, deny or changes")
	case d.Hash != t.Hash:
		return ErrTextChanged
	case d.Where == "chat" && d.Answer == "approve" && t.answeredOnSite(s.Team.Owner.ID):
		return errors.New("the product owner already answered this on the site, so only they can approve it")
	case d.Where == "site" && d.Answer == "changes" && d.Comment == "":
		return errors.New("say what should change")
	}
	if err := checkText("the comment", d.Comment, maxText, false); err != nil {
		return err
	}
	return s.addTicketEvent(TicketEvent{Kind: "decide", Ticket: n, From: from, Decision: &d})
}

// TicketInbox returns tickets waiting on the member: theirs or mentioning them, still
// open, where someone else acted last. Doing anything on a ticket clears it.
func (s *Store) TicketInbox(member string) ([]Ticket, error) {
	all, err := s.Tickets()
	if err != nil {
		return nil, err
	}
	var out []Ticket
	for _, t := range all {
		if t.Status == "done" || t.Status == "dropped" || t.Events[len(t.Events)-1].From == member {
			continue
		}
		mine := t.From == member || t.Assignee == member || mentions(t.Text, member)
		for _, e := range t.Events {
			mine = mine || mentions(e.Comment, member) || (e.Decision != nil && mentions(e.Decision.Comment, member))
		}
		if mine {
			out = append(out, t)
		}
	}
	return out, nil
}
