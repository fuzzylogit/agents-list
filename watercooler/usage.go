package main

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// UsageRow is one line of agent-team/usage.csv: what an agent used since its last line.
type UsageRow struct {
	At      time.Time `json:"at"`
	Agent   string    `json:"agent"`
	Work    string    `json:"work"`
	Session int       `json:"session"` // 1 for an agent's first session, then 2, 3 and so on
	// Known is false when nobody recorded the counts. They are never estimated.
	Known bool `json:"known"`
	Counts
}

// Counts has the same field names as a session's recorded usage.
type Counts struct {
	Input      int64   `json:"input_tokens"`
	CacheWrite int64   `json:"cache_write_tokens"`
	CacheRead  int64   `json:"cache_read_tokens"`
	Output     int64   `json:"output_tokens"`
	Cost       float64 `json:"cost_usd"`
}

const usageTime = "2006-01-02T15:04Z"

var usageHeader = []string{"as_of_utc", "agent", "work", "input_tokens", "cache_write_tokens", "cache_read_tokens", "output_tokens", "est_cost_usd", "session"}

func parseUsage(r io.Reader) ([]UsageRow, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = -1 // the session column is newer than some rows
	recs, err := cr.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("usage.csv: %w", err)
	}
	if len(recs) == 0 || len(recs[0]) < 8 || !slices.Equal(recs[0][:8], usageHeader[:8]) {
		return nil, errors.New("usage.csv: the first line isn't the expected header")
	}
	var out []UsageRow
	for i, rec := range recs[1:] {
		bad := func(err error) error { return fmt.Errorf("usage.csv, entry %d: %w", i+1, err) }
		if len(rec) < 8 {
			return nil, bad(errors.New("too few columns"))
		}
		row := UsageRow{Agent: rec[1], Work: rec[2], Session: 1, Known: true}
		if row.At, err = time.Parse(usageTime, rec[0]); err != nil {
			return nil, bad(err)
		}
		if len(rec) > 8 && rec[8] != "" {
			if row.Session, err = strconv.Atoi(rec[8]); err != nil || row.Session < 1 {
				return nil, bad(fmt.Errorf("bad session %q", rec[8]))
			}
		}
		for j, to := range []*int64{&row.Input, &row.CacheWrite, &row.CacheRead, &row.Output} {
			if rec[3+j] == "" {
				row.Known = false
			} else if *to, err = strconv.ParseInt(rec[3+j], 10, 64); err != nil || *to < 0 {
				return nil, bad(fmt.Errorf("bad count %q", rec[3+j]))
			}
		}
		if rec[7] == "" {
			row.Known = false
		} else if row.Cost, err = strconv.ParseFloat(rec[7], 64); err != nil || !(row.Cost >= 0 && row.Cost < 1e9) {
			return nil, bad(fmt.Errorf("bad cost %q", rec[7]))
		}
		if !row.Known {
			row.Counts = Counts{}
		}
		out = append(out, row)
	}
	slices.SortStableFunc(out, func(a, b UsageRow) int { return a.At.Compare(b.At) })
	return out, nil
}

func readUsage(file string) ([]UsageRow, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseUsage(f)
}

// sinceLast turns a session's running totals into what is new since the last entry.
func sinceLast(rows []UsageRow, agent string, session int, total Counts) (Counts, error) {
	for _, r := range rows {
		if strings.EqualFold(r.Agent, agent) && r.Session == session {
			total.Input -= r.Input
			total.CacheWrite -= r.CacheWrite
			total.CacheRead -= r.CacheRead
			total.Output -= r.Output
			total.Cost -= r.Cost
		}
	}
	// The file rounds cost to a cent, so a tiny negative there is only rounding.
	if min(total.Input, total.CacheWrite, total.CacheRead, total.Output) < 0 || total.Cost < -0.05 {
		return Counts{}, fmt.Errorf("these totals are lower than what is logged for %s, session %d. If this is a newer session, use the next -session number", agent, session)
	}
	total.Cost = max(total.Cost, 0)
	if total.Input+total.CacheWrite+total.CacheRead+total.Output == 0 {
		return Counts{}, errors.New("nothing new since the last entry")
	}
	return total, nil
}

const usageUsage = `watercooler usage: what each agent has used, in agent-team/usage.csv

  usage show
  usage log -agent NAME -work "WHAT IT WAS FOR" [-session N] -json '{"input_tokens":...}'

-json takes the "usage" part of the session's record exactly as it is: running totals
for the whole session. log subtracts what is already in the file. Never estimate counts.
Use -session 2 for an agent's second session, then 3 and so on.
`

func runUsage(args []string, team *Team, file string, now time.Time, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" {
		fmt.Fprint(out, usageUsage)
		return nil
	}
	fl := flag.NewFlagSet("usage", flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	agent := fl.String("agent", "", "")
	work := fl.String("work", "", "")
	session := fl.Int("session", 1, "")
	raw := fl.String("json", "", "")
	if err := fl.Parse(args[1:]); err != nil {
		return fmt.Errorf("%w (run watercooler usage help)", err)
	}
	rows, err := readUsage(file)
	if err != nil {
		return err
	}
	switch args[0] {
	case "show":
		showUsage(rows, out)
		return nil
	case "log":
	default:
		return fmt.Errorf("unknown usage command %q (run watercooler usage help)", args[0])
	}

	name := ""
	if m := team.Agent(strings.ToLower(*agent)); m != nil {
		name = m.Name
	}
	for _, r := range rows { // someone who has left can still be logged
		if strings.EqualFold(r.Agent, *agent) {
			name = r.Agent
		}
	}
	switch {
	case name == "":
		return fmt.Errorf("-agent must be on the team, not %q", *agent)
	case strings.TrimSpace(*work) == "":
		return errors.New("say what the work was with -work")
	case *session < 1:
		return errors.New("-session starts at 1")
	}
	total, err := parseCounts(*raw)
	if err != nil {
		return err
	}
	add, err := sinceLast(rows, name, *session, total)
	if err != nil {
		return err
	}
	if err := appendUsage(file, UsageRow{At: now, Agent: name, Work: oneLine(*work), Session: *session, Counts: add}); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %d new tokens, %d re-read from cache, about $%.2f\n", name, add.Input+add.CacheWrite+add.Output, add.CacheRead, add.Cost)
	return nil
}

// parseCounts insists on every field, so a missing one is never logged as zero.
func parseCounts(raw string) (Counts, error) {
	var c Counts
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		return c, fmt.Errorf("-json: %w", err)
	}
	for _, k := range []string{"input_tokens", "cache_write_tokens", "cache_read_tokens", "output_tokens", "cost_usd"} {
		if v, ok := got[k]; !ok || string(v) == "null" {
			return c, fmt.Errorf("-json has no %s", k)
		}
	}
	return c, json.Unmarshal([]byte(raw), &c)
}

func appendUsage(file string, r UsageRow) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var line strings.Builder
	if len(b) > 0 && b[len(b)-1] != '\n' {
		line.WriteByte('\n')
	}
	session := ""
	if r.Session > 1 {
		session = strconv.Itoa(r.Session)
	}
	w := csv.NewWriter(&line)
	w.Write([]string{r.At.UTC().Format(usageTime), r.Agent, r.Work,
		strconv.FormatInt(r.Input, 10), strconv.FormatInt(r.CacheWrite, 10), strconv.FormatInt(r.CacheRead, 10), strconv.FormatInt(r.Output, 10),
		strconv.FormatFloat(r.Cost, 'f', 2, 64), session})
	w.Flush()
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(line.String())
	return errors.Join(err, f.Close())
}

func showUsage(rows []UsageRow, out io.Writer) {
	totals := map[string]*Counts{}
	all := Counts{}
	for _, r := range rows {
		if totals[r.Agent] == nil {
			totals[r.Agent] = &Counts{}
		}
		for _, c := range []*Counts{totals[r.Agent], &all} {
			c.Input += r.Input
			c.CacheWrite += r.CacheWrite
			c.CacheRead += r.CacheRead
			c.Output += r.Output
			c.Cost += r.Cost
		}
	}
	line := func(name string, c Counts) {
		fmt.Fprintf(out, "%-10s %12d new %12d from cache   $%.2f\n", name, c.Input+c.CacheWrite+c.Output, c.CacheRead, c.Cost)
	}
	names := make([]string, 0, len(totals))
	for n := range totals {
		names = append(names, n)
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Compare(a, b) })
	for _, n := range names {
		line(n, *totals[n])
	}
	line("Total", all)
}
