package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	moodDir = "moods"
	// A mood holds for one chat. Asking again within this time gives the same one.
	chatLength = 3 * time.Hour
)

// Mood is how an agent feels during one chat. Both values run from -2 to 2.
type Mood struct {
	At      time.Time `json:"at"`
	Spirits int       `json:"spirits"`
	Energy  int       `json:"energy"`
}

var (
	spiritWords = [5]string{"grumpy", "a bit flat", "even-keeled", "cheerful", "delighted"}
	energyWords = [5]string{"worn out", "slow", "steady", "lively", "buzzing"}
)

func (m Mood) String() string {
	return spiritWords[m.Spirits+2] + " and " + energyWords[m.Energy+2]
}

// drift moves one value on from the last chat: at most one step up or down, with a
// pull back toward the middle so that strong moods pass. roll is in [0, 10).
func drift(last, roll int) int {
	step := 0
	switch {
	case roll < 3:
		step = -1
	case roll >= 7:
		step = 1
	}
	if (last > 0 && roll < 5) || (last < 0 && roll >= 5) {
		step = -sign(last)
	}
	return max(-2, min(2, last+step))
}

func sign(n int) int { return max(-1, min(1, n)) }

// Mood returns the member's mood for this chat, starting a new one if the last chat is over.
func (s *Store) Mood(member string, now time.Time) (Mood, error) {
	dir := filepath.Join(s.Dir, moodDir, member)
	last, err := lastMood(dir)
	if err != nil {
		return Mood{}, err
	}
	if age := now.Sub(last.At); !last.At.IsZero() && age >= 0 && age < chatLength {
		return last, nil
	}
	m := Mood{At: now.UTC(), Spirits: drift(last.Spirits, rand.IntN(10)), Energy: drift(last.Energy, rand.IntN(10))}
	return m, writeFile(dir, newID(now), m)
}

// lastMood reads the newest mood that parses. With none, it is the zero Mood: the middle.
func lastMood(dir string) (Mood, error) {
	entries, err := os.ReadDir(dir) // sorted by name, so by time
	if errors.Is(err, fs.ErrNotExist) {
		return Mood{}, nil
	}
	if err != nil {
		return Mood{}, err
	}
	for _, e := range slices.Backward(entries) {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !eventID.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var m Mood
		if json.Unmarshal(b, &m) == nil && max(m.Spirits, -m.Spirits, m.Energy, -m.Energy) <= 2 {
			return m, nil
		}
	}
	return Mood{}, nil
}
