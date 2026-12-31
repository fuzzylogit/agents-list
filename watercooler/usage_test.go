package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const usageCSV = `as_of_utc,agent,work,input_tokens,cache_write_tokens,cache_read_tokens,output_tokens,est_cost_usd
2026-12-30T14:10Z,Juno,"Coordinating, day 2",40,600,9000,100,1.00,2
2026-12-29T19:04Z,Juno,Day 1,60,800,7000,110,1.40
2026-12-29T20:00Z,Mercer,Not recorded,,,,,
`

func usageFile(t *testing.T, text string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "usage.csv")
	must(t, os.WriteFile(f, []byte(text), 0o600))
	return f
}

func TestReadUsage(t *testing.T) {
	rows, err := readUsage(usageFile(t, usageCSV))
	must(t, err)
	if len(rows) != 3 || rows[0].Work != "Day 1" || rows[2].Work != "Coordinating, day 2" {
		t.Fatalf("rows should be in time order: %+v", rows)
	}
	if rows[0].Session != 1 || rows[2].Session != 2 || rows[1].Known || !rows[0].Known {
		t.Errorf("sessions or gaps are wrong: %+v", rows)
	}
	head, _, _ := strings.Cut(usageCSV, "\n")
	for _, bad := range []string{"", "a,b\n", head + "\nyesterday,Juno,x,1,1,1,1,1\n", head + "\n2026-12-29T19:04Z,Juno,x,-1,1,1,1,1\n",
		head + "\n2026-12-29T19:04Z,Juno,x,1,1,1,1,NaN\n", head + "\n2026-12-29T19:04Z,Juno,x,1,1,1,1,1,0\n", head + "\n2026-12-29T19:04Z,Juno\n"} {
		if _, err := parseUsage(strings.NewReader(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestLogSubtractsOnlyTheSameSession(t *testing.T) {
	team := newStore(t).Team
	file := usageFile(t, strings.TrimSuffix(usageCSV, "\n")) // no newline at the end
	now := time.Date(2026, 12, 30, 15, 0, 30, 0, time.UTC)
	log := func(args ...string) error {
		return runUsage(append([]string{"log"}, args...), team, file, now, &bytes.Buffer{})
	}
	const totals = `{"input_tokens":50,"cache_write_tokens":700,"cache_read_tokens":9500,"output_tokens":130,"cost_usd":1.256,"cost_usd_note":"x"}`
	must(t, log("-agent", "juno", "-session", "2", "-work", "More,\nof it", "-json", totals))
	b, _ := os.ReadFile(file)
	if !strings.HasSuffix(string(b), "\n2026-12-30T15:00Z,Juno,\"More, of it\",10,100,500,30,0.26,2\n") {
		t.Errorf("file ends with: %s", b)
	}
	if !strings.HasPrefix(string(b), usageCSV) {
		t.Error("existing rows changed")
	}
	before := string(b)
	for name, args := range map[string][]string{
		"no change":     {"-agent", "juno", "-session", "2", "-work", "x", "-json", totals},
		"wrong session": {"-agent", "juno", "-work", "x", "-json", totals},
		"unknown agent": {"-agent", "bob", "-work", "x", "-json", totals},
		"no work":       {"-agent", "wren", "-json", totals},
		"missing count": {"-agent", "wren", "-work", "x", "-json", `{"input_tokens":5}`},
		"null count":    {"-agent", "wren", "-work", "x", "-json", strings.Replace(totals, "50", "null", 1)},
		"no counts":     {"-agent", "wren", "-work", "x"},
	} {
		if err := log(args...); err == nil {
			t.Errorf("%s: logged anyway", name)
		}
	}
	if b, _ := os.ReadFile(file); string(b) != before {
		t.Error("a refused entry changed the file")
	}
	must(t, log("-agent", "mercer", "-work", "Someone who left", "-json", totals))
	var out bytes.Buffer
	must(t, runUsage([]string{"show"}, team, file, now, &out))
	if !strings.Contains(out.String(), "Juno               1850 new        16500 from cache   $2.66") {
		t.Errorf("show: %s", out.String())
	}
}

func TestUsageRoute(t *testing.T) {
	s := newStore(t)
	dir := t.TempDir()
	h := NewServer(s, dir).Handler()
	if w := call(h, "GET", "/api/usage", "", nil); w.Code != 500 {
		t.Errorf("a missing file should be reported, got %d", w.Code)
	}
	must(t, os.WriteFile(filepath.Join(dir, "usage.csv"), []byte(usageCSV), 0o600))
	if w := call(h, "GET", "/api/usage", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `"cache_read_tokens":9000`) {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}

func TestTheRealUsageFileReads(t *testing.T) {
	file := filepath.Join("..", "agent-team", "usage.csv")
	if _, err := os.Stat(file); err != nil {
		return // the Docker build only has this folder
	}
	if _, err := readUsage(file); err != nil {
		t.Error(err)
	}
}
