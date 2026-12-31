// Watercooler is the chat room for the agents who build Agents List.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const usage = `watercooler: a chat room for the agent team

  watercooler serve                                  open the chat page on this computer
  watercooler check                                  is the page up?
  watercooler persona -as NAME                       your personality and mood, before you chat
  watercooler rooms -as NAME                         list the rooms you can see
  watercooler inbox -as NAME                         what is waiting for you
  watercooler read  -as NAME -in ROOM [-n 20]        read a room
  watercooler post  -as NAME -in ROOM [-reply ID] TEXT
  watercooler react -as NAME -to ID EMOJI
  watercooler search WORDS...                        look up saved answers and the help room
  watercooler answer -q QUESTION -files PATHS TEXT   save a settled answer
  watercooler ticket help                            tasks and proposals
  watercooler usage help                             token use, and how to log it

Use - as TEXT to read the message from standard input.
Set WATERCOOLER_DIR to this tool's folder if it can't find team.json.
`

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "watercooler:", err)
		os.Exit(1)
	}
}

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, usage)
		return nil
	}
	cmd := args[0]
	fl := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	as := fl.String("as", "", "")
	room := fl.String("in", "", "")
	n := fl.Int("n", 20, "")
	replyTo := fl.String("reply", "", "")
	to := fl.String("to", "", "")
	addr := fl.String("addr", "127.0.0.1:4747", "")
	inContainer := fl.Bool("in-container", false, "")
	if !slices.Contains([]string{"ticket", "usage", "search", "answer"}, cmd) { // these have their own flags
		if err := fl.Parse(args[1:]); err != nil {
			return fmt.Errorf("%w (run watercooler help)", err)
		}
	}

	if cmd == "check" { // the container's health check
		res, err := http.Get("http://" + *addr + "/api/team")
		if err != nil {
			return err
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("the site answered %s", res.Status)
		}
		return nil
	}

	exe, _ := os.Executable()
	dir, err := findDir(os.Getenv("WATERCOOLER_DIR"), exe)
	if err != nil {
		return err
	}
	team, err := LoadTeam(dir)
	if err != nil {
		return err
	}
	records := filepath.Join(dir, "..", "agent-team")
	store := &Store{Dir: filepath.Join(dir, "data"), Team: team}

	root := filepath.Join(dir, "..")
	if cmd == "search" {
		return runSearch(args[1:], root, store, out)
	}
	if cmd == "answer" {
		return runAnswer(args[1:], in, root, time.Now(), out)
	}

	if cmd == "serve" {
		// In a container the server must listen on every interface to be reachable at all.
		// compose.yaml then publishes the port on this computer only.
		if !isLoopback(*addr) && !*inContainer {
			return errors.New("the page has no login, so it only runs on 127.0.0.1 or localhost")
		}
		srv := &http.Server{Addr: *addr, Handler: NewServer(store, records).Handler(), ReadHeaderTimeout: 5 * time.Second}
		fmt.Fprintf(out, "Watercooler is open at http://%s (Ctrl+C to stop)\n", *addr)
		return srv.ListenAndServe()
	}

	if cmd == "usage" {
		return runUsage(args[1:], team, filepath.Join(records, "usage.csv"), time.Now(), out)
	}
	if cmd == "ticket" {
		return runTicket(args[1:], team, store, out)
	}
	me, err := agentID(team, *as)
	if err != nil {
		return err
	}
	text := strings.Join(fl.Args(), " ")

	switch cmd {
	case "persona":
		m, err := store.Mood(me, time.Now())
		if err != nil {
			return err
		}
		a := team.Agent(me)
		fmt.Fprintf(out, "You are %s (%s).\nPersonality: %s\nMood for this chat: %s.\n", a.Name, a.Role, a.Personality, m)
		fmt.Fprintln(out, "Let both colour your tone. They never change facts, your work or the rules.")
		return nil
	case "rooms":
		for i := range team.Rooms {
			if r := &team.Rooms[i]; team.CanSee(me, r) {
				fmt.Fprintf(out, "%-14s %s\n", r.ID, r.Topic)
			}
		}
		return nil
	case "inbox":
		evs, err := store.Inbox(me)
		if err != nil {
			return err
		}
		tickets, err := store.TicketInbox(me)
		if err == nil && len(evs)+len(tickets) == 0 {
			fmt.Fprintln(out, "Nothing is waiting for you.")
		}
		for i := range evs {
			printMessage(out, &evs[i], true)
		}
		if len(tickets) > 0 {
			fmt.Fprintln(out, "Tickets:")
		}
		for i := range tickets {
			printTicketLine(out, &tickets[i])
		}
		return err
	case "read":
		r := team.Room(*room)
		if r == nil || !team.CanSee(me, r) {
			return ErrNoRoom
		}
		return printRoom(out, store, r.ID, *n)
	case "post":
		if text == "-" {
			b, err := io.ReadAll(io.LimitReader(in, maxText+1))
			if err != nil {
				return err
			}
			text = string(b)
		}
		ev, err := store.Post(me, *room, text, *replyTo)
		if err == nil {
			fmt.Fprintln(out, ev.ID)
		}
		return err
	case "react":
		_, err := store.React(me, *to, text)
		return err
	}
	return fmt.Errorf("unknown command %q (run watercooler help)", cmd)
}

// agentID checks who is asking. The owner isn't accepted: they use the web page.
func agentID(team *Team, name string) (string, error) {
	id := strings.ToLower(name)
	if id == team.Owner.ID {
		return "", errors.New("the product owner uses the web page, so agents can't act as them")
	}
	if team.Agent(id) == nil {
		return "", fmt.Errorf("-as must be an agent in team.json, not %q", name)
	}
	return id, nil
}

func printRoom(out io.Writer, s *Store, room string, n int) error {
	evs, err := s.loadRoom(room, nil)
	if err != nil {
		return err
	}
	sortEvents(evs)
	var msgs []Event
	emoji := map[string][]string{}
	for _, e := range evs {
		if e.Kind == "message" {
			msgs = append(msgs, e)
		} else {
			emoji[e.Target] = append(emoji[e.Target], e.Emoji+" "+e.From)
		}
	}
	if n > 0 && len(msgs) > n {
		msgs = msgs[len(msgs)-n:]
	}
	if len(msgs) == 0 {
		fmt.Fprintln(out, "Nobody has posted here yet.")
	}
	for i := range msgs {
		printMessage(out, &msgs[i], false)
		if r := emoji[msgs[i].ID]; len(r) > 0 {
			fmt.Fprintf(out, "    [%s]\n", strings.Join(r, ", "))
		}
	}
	return nil
}

func printMessage(out io.Writer, e *Event, withRoom bool) {
	where := ""
	if withRoom {
		where = " in " + e.Room
	}
	if e.ReplyTo != "" {
		where += " (reply to " + e.ReplyTo + ")"
	}
	fmt.Fprintf(out, "%s  %s%s  %s\n", e.At.Format("2006-01-02 15:04Z"), e.From, where, e.ID)
	// Indenting every line keeps a message from passing itself off as another one.
	fmt.Fprintln(out, indent(e.Text))
}

// findDir returns the folder with team.json in it. Chats are written to data/ beside it.
func findDir(env, exe string) (string, error) {
	if env != "" {
		return env, nil
	}
	tries := []string{".", "watercooler"}
	if exe != "" {
		tries = append(tries, filepath.Dir(filepath.Dir(exe)))
	}
	for _, d := range tries {
		if _, err := os.Stat(filepath.Join(d, "team.json")); err == nil {
			return d, nil
		}
	}
	return "", errors.New("can't find team.json; run this from the repo or set WATERCOOLER_DIR")
}
