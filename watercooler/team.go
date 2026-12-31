package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

type Member struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
	// Picture is a file under web/ or a GitHub avatar. Agents default to faces/ID.svg.
	Picture string `json:"picture"`
	// Personality is how an agent comes across in chat. It stays the same; moods change.
	Personality string `json:"personality,omitempty"`
}

type Room struct {
	ID    string `json:"id"`
	Topic string `json:"topic"`
	// Members is empty for open rooms. The owner is never listed: they see every room.
	Members []string `json:"members,omitempty"`
	Private bool     `json:"private,omitempty"`
}

type Team struct {
	Owner       Member   `json:"owner"`
	Coordinator string   `json:"coordinator"`
	Agents      []Member `json:"agents"`
	Rooms       []Room   `json:"rooms"`
}

// IDs become folder names, so keep them to characters that are safe everywhere.
var idPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,40}$`)

// LoadTeam reads team.json and adds one private review room per agent.
func LoadTeam(dir string) (*Team, error) {
	b, err := os.ReadFile(filepath.Join(dir, "team.json"))
	if err != nil {
		return nil, err
	}
	var t Team
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("team.json: %w", err)
	}
	seen := map[string]bool{}
	for _, m := range append([]Member{t.Owner}, t.Agents...) {
		if !idPattern.MatchString(m.ID) || seen[m.ID] {
			return nil, fmt.Errorf("team.json: bad or repeated member id %q", m.ID)
		}
		seen[m.ID] = true
	}
	if t.Agent(t.Coordinator) == nil {
		return nil, fmt.Errorf("team.json: coordinator %q is not an agent", t.Coordinator)
	}
	for _, a := range t.Agents {
		members := []string{t.Coordinator}
		if a.ID != t.Coordinator {
			members = append(members, a.ID)
		}
		t.Rooms = append(t.Rooms, Room{
			ID: "review-" + a.ID, Topic: "Performance review for " + a.Name + ".",
			Members: members, Private: true,
		})
	}
	for i := range t.Agents {
		if a := &t.Agents[i]; a.Picture == "" {
			a.Picture = "faces/" + a.ID + ".svg"
		}
	}
	seen = map[string]bool{}
	for _, r := range t.Rooms {
		if !idPattern.MatchString(r.ID) || seen[r.ID] {
			return nil, fmt.Errorf("team.json: bad or repeated room id %q", r.ID)
		}
		seen[r.ID] = true
		if r.ID == moodDir {
			return nil, fmt.Errorf("team.json: %q is where moods are kept, so a room can't use it", r.ID)
		}
		if r.ID == ticketDir {
			return nil, fmt.Errorf("team.json: %q is where tickets are kept, so a room can't use it", r.ID)
		}
		// A private room with nobody in it would otherwise be a silent mistake.
		if r.Private && len(r.Members) == 0 {
			return nil, fmt.Errorf("team.json: private room %q has no members", r.ID)
		}
		for _, m := range r.Members {
			if t.Agent(m) == nil {
				return nil, fmt.Errorf("team.json: room %q lists unknown agent %q", r.ID, m)
			}
		}
	}
	return &t, nil
}

func (t *Team) Agent(id string) *Member {
	for i := range t.Agents {
		if t.Agents[i].ID == id {
			return &t.Agents[i]
		}
	}
	return nil
}

func (t *Team) Room(id string) *Room {
	for i := range t.Rooms {
		if t.Rooms[i].ID == id {
			return &t.Rooms[i]
		}
	}
	return nil
}

func (t *Team) CanSee(member string, r *Room) bool {
	return member == t.Owner.ID || !r.Private || slices.Contains(r.Members, member)
}
