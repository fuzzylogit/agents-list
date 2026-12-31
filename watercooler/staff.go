package main

import (
	"os"
	"regexp"
	"strings"
)

type Staff struct {
	Member
	Title     string `json:"title"`
	Expertise string `json:"expertise"`
	Produced  string `json:"produced"`
}

var mdLink = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)

// LoadStaff reads the "Who does what" table in the team README each time, so the page
// never drifts from it. Everyone in team.json is listed, in the table's order, and
// anyone the table doesn't mention falls back to their short role.
func LoadStaff(t *Team, readme string) []Staff {
	b, _ := os.ReadFile(readme) // missing if this folder was split out: use the fallback
	byName := map[string]Member{strings.ToLower(t.Owner.Name): t.Owner}
	for _, a := range t.Agents {
		byName[strings.ToLower(a.Name)] = a
	}
	var out []Staff
	for line := range strings.Lines(string(b)) {
		cells := strings.Split(strings.TrimSpace(line), "|")
		if len(cells) != 6 { // four columns plus the empty ends
			continue
		}
		for i, c := range cells {
			cells[i] = strings.TrimSpace(mdLink.ReplaceAllString(c, "$1"))
		}
		key := strings.ToLower(strings.Trim(cells[1], "*"))
		if m, ok := byName[key]; ok {
			out = append(out, Staff{m, cells[2], cells[3], cells[4]})
			delete(byName, key)
		}
	}
	for _, m := range append([]Member{t.Owner}, t.Agents...) {
		if _, left := byName[strings.ToLower(m.Name)]; left {
			out = append(out, Staff{Member: m, Title: m.Role})
		}
	}
	return out
}
