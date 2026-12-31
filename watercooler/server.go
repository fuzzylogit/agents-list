package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web
var webFiles embed.FS

// Server is the owner's view. It has no login, so it only ever listens on this computer.
type Server struct {
	store   *Store
	records string // the agent-team folder: README.md for the staff page, usage.csv for the graph

	mu     sync.Mutex
	boot   string // changes when clients must start over
	cache  map[string]Event
	events []Event // in the order this server first saw them
}

func NewServer(s *Store, records string) *Server {
	return &Server{store: s, records: records, boot: newID(time.Now()), cache: map[string]Event{}}
}

// refresh picks up files written by other processes. Order of arrival, not timestamp,
// drives the client's cursor, so a message from a slow clock still shows up.
func (s *Server) refresh() error {
	found := map[string]bool{}
	var fresh []Event
	for _, r := range s.store.Team.Rooms {
		evs, err := s.store.loadRoom(r.ID, s.cache)
		if err != nil {
			return err
		}
		for _, e := range evs {
			found[e.ID] = true
			if _, ok := s.cache[e.ID]; !ok {
				fresh = append(fresh, e)
			}
		}
	}
	for id := range s.cache {
		if !found[id] { // someone deleted a file: rebuild
			s.boot = newID(time.Now())
			s.cache, s.events = map[string]Event{}, nil
			return s.refresh()
		}
	}
	sortEvents(fresh)
	for _, e := range fresh {
		s.cache[e.ID] = e
	}
	s.events = append(s.events, fresh...)
	return nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	static, _ := fs.Sub(webFiles, "web")
	mux.Handle("GET /", http.FileServerFS(static))

	mux.HandleFunc("GET /api/team", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.store.Team)
	})

	mux.HandleFunc("GET /api/staff", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, LoadStaff(s.store.Team, filepath.Join(s.records, "README.md")))
	})

	mux.HandleFunc("GET /api/usage", func(w http.ResponseWriter, r *http.Request) {
		rows, err := readUsage(filepath.Join(s.records, "usage.csv"))
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, append([]UsageRow{}, rows...))
	})

	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.refresh(); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		if r.URL.Query().Get("boot") != s.boot || after < 0 || after > len(s.events) {
			after = 0
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"boot": s.boot, "after": after, "next": len(s.events),
			"events": append([]Event{}, s.events[after:]...),
		})
	})

	mux.HandleFunc("POST /api/messages", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Room    string `json:"room"`
			Text    string `json:"text"`
			ReplyTo string `json:"reply_to"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		ev, err := s.store.Post(s.store.Team.Owner.ID, in.Room, in.Text, in.ReplyTo)
		reply(w, ev, err)
	})

	mux.HandleFunc("POST /api/reactions", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Target string `json:"target"`
			Emoji  string `json:"emoji"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		ev, err := s.store.React(s.store.Team.Owner.ID, in.Target, in.Emoji)
		reply(w, ev, err)
	})

	s.ticketRoutes(mux)
	return localOnly(mux)
}

// localOnly stops other websites open in the same browser from reading or posting:
// the Host check blocks DNS rebinding and the Origin check blocks cross-site requests.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopback(r.Host) {
			http.Error(w, "this chat only answers on localhost", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		// Browsers always name the page a POST came from. This stops careless scripts, not
		// a program that sets the header itself. The README says so.
		if r.Method != http.MethodGet && r.Header.Get("Origin") == "" {
			http.Error(w, "use the page", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: https://github.com https://avatars.githubusercontent.com; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/faces/") {
			h.Set("Cache-Control", "max-age=3600") // the chat redraws these often
		} else {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopback(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, errors.New("send application/json"))
		return false
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*maxText)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return false
	}
	return true
}

func reply(w http.ResponseWriter, ev *Event, err error) {
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, ev)
}

func writeError(w http.ResponseWriter, code int, err error) {
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *Server) ticketRoutes(mux *http.ServeMux) {
	owner := s.store.Team.Owner.ID
	done := func(w http.ResponseWriter, err error) {
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
	}
	number := func(r *http.Request) int {
		n, _ := strconv.Atoi(r.PathValue("n"))
		return n // 0 for nonsense, which is never a ticket
	}

	mux.HandleFunc("GET /api/tickets", func(w http.ResponseWriter, r *http.Request) {
		ts, err := s.store.Tickets()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, append([]Ticket{}, ts...))
	})
	mux.HandleFunc("POST /api/tickets", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Content
			Plan
		}
		if !readJSON(w, r, &in) {
			return
		}
		n, err := s.store.OpenTask(owner, Content{Title: in.Title, Text: in.Text}, in.Plan)
		if err != nil {
			done(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]int{"number": n})
	})
	mux.HandleFunc("POST /api/tickets/{n}/plan", func(w http.ResponseWriter, r *http.Request) {
		var in Plan
		if readJSON(w, r, &in) {
			done(w, s.store.UpdateTicket(owner, number(r), in))
		}
	})
	mux.HandleFunc("POST /api/tickets/{n}/comments", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Text string }
		if readJSON(w, r, &in) {
			done(w, s.store.CommentTicket(owner, number(r), in.Text))
		}
	})
	mux.HandleFunc("POST /api/tickets/{n}/decision", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Answer, Hash, Comment string }
		if readJSON(w, r, &in) {
			done(w, s.store.Decide(number(r), in.Answer, in.Hash, in.Comment))
		}
	})
}
