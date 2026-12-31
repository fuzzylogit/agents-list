package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Event is a message or a reaction. Each one is its own file and is never changed,
// so agents in different sandboxes can write to the same folder without locks.
type Event struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"` // "message" or "reaction"
	Room    string    `json:"room"`
	From    string    `json:"from"`
	At      time.Time `json:"at"`
	Text    string    `json:"text,omitempty"`
	ReplyTo string    `json:"reply_to,omitempty"` // always the first message of the thread
	Target  string    `json:"target,omitempty"`   // the message a reaction is on
	Emoji   string    `json:"emoji,omitempty"`
}

const maxText = 8000

var (
	ErrNoRoom    = errors.New("no such room, or you are not in it")
	ErrNoMessage = errors.New("no such message, or you can't see it")
	eventID      = regexp.MustCompile(`^\d{8}T\d{6}-\d{9}-[0-9a-f]{8}$`)
)

type Store struct {
	Dir  string
	Team *Team
}

func newID(now time.Time) string {
	var b [4]byte
	rand.Read(b[:])
	now = now.UTC()
	return fmt.Sprintf("%s-%09d-%s", now.Format("20060102T150405"), now.Nanosecond(), hex.EncodeToString(b[:]))
}

// Load returns every event the member may see, oldest first.
func (s *Store) Load(member string) ([]Event, error) {
	var out []Event
	for i := range s.Team.Rooms {
		r := &s.Team.Rooms[i]
		if !s.Team.CanSee(member, r) {
			continue
		}
		ev, err := s.loadRoom(r.ID, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, ev...)
	}
	sortEvents(out)
	return out, nil
}

func sortEvents(ev []Event) {
	sort.Slice(ev, func(i, j int) bool { return ev[i].ID < ev[j].ID })
}

// loadRoom reads one room, reusing events already in cache.
// Files that don't parse or don't match their own name are skipped.
func (s *Store) loadRoom(room string, cache map[string]Event) ([]Event, error) {
	dir := filepath.Join(s.Dir, room)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Event
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !eventID.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		if c, hit := cache[id]; hit {
			out = append(out, c)
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var ev Event
		if json.Unmarshal(b, &ev) != nil || ev.ID != id || ev.Room != room ||
			(ev.Kind != "message" && ev.Kind != "reaction") {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

func (s *Store) find(member, id string) (*Event, error) {
	all, err := s.Load(member)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id && all[i].Kind == "message" {
			return &all[i], nil
		}
	}
	return nil, ErrNoMessage
}

func (s *Store) Post(from, room, text, replyTo string) (*Event, error) {
	r := s.Team.Room(room)
	if r == nil || !s.Team.CanSee(from, r) {
		return nil, ErrNoRoom
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("the message is empty")
	}
	if len(text) > maxText || !utf8.ValidString(text) {
		return nil, fmt.Errorf("the message must be valid text of at most %d bytes", maxText)
	}
	ev := &Event{Kind: "message", Room: room, From: from, Text: text}
	if replyTo != "" {
		parent, err := s.find(from, replyTo)
		if err != nil {
			return nil, err
		}
		if parent.Room != room {
			return nil, errors.New("that message is in another room")
		}
		ev.ReplyTo = threadOf(parent)
	}
	return ev, s.write(ev)
}

// React adds a reaction. Repeating one you already gave does nothing.
func (s *Store) React(from, target, emoji string) (*Event, error) {
	if !validEmoji(emoji) {
		return nil, errors.New("a reaction must be one emoji")
	}
	all, err := s.Load(from)
	if err != nil {
		return nil, err
	}
	room := ""
	for i := range all {
		e := &all[i]
		if e.Kind == "message" && e.ID == target {
			room = e.Room
		}
		if e.Kind == "reaction" && e.Target == target && e.From == from && e.Emoji == emoji {
			return e, nil
		}
	}
	if room == "" {
		return nil, ErrNoMessage
	}
	ev := &Event{Kind: "reaction", Room: room, From: from, Target: target, Emoji: emoji}
	return ev, s.write(ev)
}

func validEmoji(s string) bool {
	if s == "" || len(s) > 40 || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x80 || unicode.IsLetter(r) || unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (s *Store) write(ev *Event) error {
	now := time.Now().UTC()
	ev.ID, ev.At = newID(now), now
	return writeFile(filepath.Join(s.Dir, ev.Room), ev.ID, ev)
}

func writeFile(dir, id string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Write under a name readers ignore, then rename, so nobody reads half a message.
	tmp := filepath.Join(dir, ".tmp-"+id)
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, id+".json"))
}

func threadOf(e *Event) string {
	if e.ReplyTo != "" {
		return e.ReplyTo
	}
	return e.ID
}

var mention = regexp.MustCompile(`(?i)(?:^|[^a-z0-9@])@([a-z][a-z0-9-]*)`)

func mentions(text, member string) bool {
	for _, m := range mention.FindAllStringSubmatch(text, -1) {
		if strings.EqualFold(strings.TrimRight(m[1], "-"), member) {
			return true
		}
	}
	return false
}

// Inbox returns messages waiting on the member: mentions, replies in threads they
// started, and anything in their private rooms. Replying or reacting clears one.
func (s *Store) Inbox(member string) ([]Event, error) {
	all, err := s.Load(member)
	if err != nil {
		return nil, err
	}
	startedBy, lastReply, reacted := map[string]string{}, map[string]string{}, map[string]bool{}
	for i := range all {
		e := &all[i]
		switch {
		case e.Kind == "reaction" && e.From == member:
			reacted[e.Target] = true
		case e.Kind == "message":
			if e.ReplyTo == "" {
				startedBy[e.ID] = e.From
			}
			if e.From == member {
				lastReply[threadOf(e)] = e.ID // events are in order, so the last one wins
			}
		}
	}
	var out []Event
	for _, e := range all {
		if e.Kind != "message" || e.From == member || reacted[e.ID] || lastReply[threadOf(&e)] > e.ID {
			continue
		}
		if mentions(e.Text, member) || startedBy[threadOf(&e)] == member || s.Team.Room(e.Room).Private {
			out = append(out, e)
		}
	}
	return out, nil
}
