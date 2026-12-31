package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const ticketUsage = `watercooler ticket: tasks, and proposals for the product owner to decide

  ticket list    -as NAME [-mine] [-all]
  ticket show    -as NAME -n N
  ticket open    -as NAME -title T [-to NAME] [-sprint S] [-done "DONE WHEN"] TEXT
  ticket move    -as NAME -n N STATUS          todo, doing, review, done or dropped
  ticket assign  -as NAME -n N -to NAME
  ticket comment -as NAME -n N TEXT
  ticket propose -as NAME -title T -cost C -undo U -denied D -file FILE.md
  ticket revise  -as NAME -n N -file FILE.md [-title T] [-cost C] [-undo U] [-denied D]
  ticket record  -as NAME -n N -hash HASH -quote "THEIR WORDS" ANSWER

Flags go before the text. record is for an answer the product owner gave outside the
site: approve, deny or changes. Copy the hash from ticket show. It must be the text
they were asked about.
`

func runTicket(args []string, team *Team, s *Store, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" {
		fmt.Fprint(out, ticketUsage)
		return nil
	}
	fl := flag.NewFlagSet("ticket", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	var c Content
	var p Plan
	as := fl.String("as", "", "")
	n := fl.Int("n", 0, "")
	mine := fl.Bool("mine", false, "")
	all := fl.Bool("all", false, "")
	file := fl.String("file", "", "")
	hash := fl.String("hash", "", "")
	quote := fl.String("quote", "", "")
	fl.StringVar(&c.Title, "title", "", "")
	fl.StringVar(&c.Cost, "cost", "", "")
	fl.StringVar(&c.Undo, "undo", "", "")
	fl.StringVar(&c.Denied, "denied", "", "")
	fl.StringVar(&p.Assignee, "to", "", "")
	fl.StringVar(&p.Sprint, "sprint", "", "")
	fl.StringVar(&p.DoneWhen, "done", "", "")
	if err := fl.Parse(args[1:]); err != nil {
		return fmt.Errorf("%w (run watercooler ticket help)", err)
	}
	me, err := agentID(team, *as)
	if err != nil {
		return err
	}
	p.Assignee = strings.ToLower(p.Assignee)
	text := strings.Join(fl.Args(), " ")
	if *file != "" {
		b, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		text = strings.ReplaceAll(string(b), "\r\n", "\n")
	}

	switch args[0] {
	case "list":
		ts, err := s.Tickets()
		if err != nil {
			return err
		}
		for _, t := range ts {
			closed := t.Status == "done" || t.Status == "dropped"
			if (closed && !*all) || (*mine && t.Assignee != me && t.From != me) {
				continue
			}
			printTicketLine(out, &t)
		}
		return nil
	case "show":
		t, err := s.Ticket(*n)
		if err != nil {
			return err
		}
		printTicket(out, t)
		return nil
	case "open":
		c.Text = text
		num, err := s.OpenTask(me, c, p)
		if err == nil {
			fmt.Fprintf(out, "Opened ticket %d\n", num)
		}
		return err
	case "propose":
		c.Text = text
		num, err := s.Propose(me, c)
		if err == nil {
			fmt.Fprintf(out, "Proposed as ticket %d\n", num)
		}
		return err
	case "move":
		if !slices.Contains(taskStatuses, text) {
			return fmt.Errorf("the status must be one of %s", strings.Join(taskStatuses, ", "))
		}
		return s.UpdateTicket(me, *n, Plan{Status: text})
	case "assign":
		if p.Assignee == "" {
			return errors.New("say who with -to")
		}
		return s.UpdateTicket(me, *n, Plan{Assignee: p.Assignee})
	case "comment":
		return s.CommentTicket(me, *n, text)
	case "revise":
		t, err := s.Ticket(*n)
		if err != nil {
			return err
		}
		next := t.Content
		for to, v := range map[*string]string{&next.Title: c.Title, &next.Text: text, &next.Cost: c.Cost, &next.Undo: c.Undo, &next.Denied: c.Denied} {
			if v != "" {
				*to = v
			}
		}
		return s.Revise(me, *n, next)
	case "record":
		return s.RecordDecision(me, *n, text, *hash, *quote)
	}
	return fmt.Errorf("unknown ticket command %q (run watercooler ticket help)", args[0])
}

func printTicketLine(out io.Writer, t *Ticket) {
	who := t.Assignee
	if t.Proposal {
		who = "proposed by " + t.From
	} else if who == "" {
		who = "nobody yet"
	}
	fmt.Fprintf(out, "#%-4d %-9s %s (%s)\n", t.Number, t.StatusText(), oneLine(t.Title), who)
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", "\n    ")
}

func printTicket(out io.Writer, t *Ticket) {
	printTicketLine(out, t)
	for _, f := range [][2]string{{"Sprint", t.Sprint}, {"Done when", t.DoneWhen}, {"Cost", t.Cost}, {"Can be undone", t.Undo}, {"If denied", t.Denied}} {
		if f[1] != "" {
			fmt.Fprintf(out, "%s: %s\n", f[0], oneLine(f[1]))
		}
	}
	if t.Proposal {
		fmt.Fprintf(out, "Hash: %s\n", t.Hash)
	}
	if t.Text != "" {
		fmt.Fprintln(out, indent(t.Text))
	}
	for _, e := range t.Events[1:] {
		fmt.Fprintf(out, "%s  %s  ", e.At.Format("2006-01-02 15:04Z"), e.From)
		switch e.Kind {
		case "plan":
			fmt.Fprintln(out, "changed:", oneLine(strings.Join([]string{e.Plan.Status, e.Plan.Assignee, e.Plan.Sprint, e.Plan.DoneWhen}, " ")))
		case "revise":
			fmt.Fprintln(out, "changed the proposal")
		case "comment":
			fmt.Fprintln(out, "commented")
			fmt.Fprintln(out, indent(e.Comment))
		case "decide":
			d := e.Decision
			fmt.Fprintf(out, "decision (%s): %s", d.Where, d.Answer)
			if d.Hash != t.Hash {
				fmt.Fprint(out, ", on an earlier version of the text")
			}
			fmt.Fprintln(out)
			if d.Quote != "" {
				fmt.Fprintln(out, indent("product owner, quoted: "+d.Quote))
			}
			if d.Comment != "" {
				fmt.Fprintln(out, indent(d.Comment))
			}
		}
	}
}
