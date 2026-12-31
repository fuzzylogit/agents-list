package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDriftIsGradualAndReturnsToTheMiddle(t *testing.T) {
	for last := -2; last <= 2; last++ {
		toward, away := 0, 0
		for roll := range 10 {
			got := drift(last, roll)
			if got < -2 || got > 2 || got-last > 1 || last-got > 1 {
				t.Fatalf("drift(%d, %d) = %d", last, roll, got)
			}
			switch d := max(got, -got) - max(last, -last); {
			case d < 0:
				toward++
			case d > 0:
				away++
			}
		}
		if last != 0 && toward <= away {
			t.Errorf("from %d: %d rolls calm down and %d get stronger", last, toward, away)
		}
		if last == 0 && away == 0 {
			t.Error("a middle mood never changes")
		}
	}
}

func TestMoodHoldsForOneChatThenMovesOn(t *testing.T) {
	s := &Store{Dir: t.TempDir()}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	first, err := s.Mood("wren", now)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Mood("wren", now.Add(chatLength-time.Second))
	if err != nil || again != first {
		t.Fatalf("same chat: %v then %v, %v", first, again, err)
	}
	later, err := s.Mood("wren", now.Add(chatLength))
	if err != nil || !later.At.Equal(now.Add(chatLength)) {
		t.Fatalf("next chat kept the old mood: %v, %v", later, err)
	}
	files, err := os.ReadDir(filepath.Join(s.Dir, moodDir, "wren"))
	if err != nil || len(files) != 2 {
		t.Fatalf("want 2 mood files, got %d, %v", len(files), err)
	}
}

func TestBadMoodFileIsSkipped(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, newID(time.Now())+".json")
	if err := os.WriteFile(name, []byte(`{"spirits": 99}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := lastMood(dir)
	if err != nil || m != (Mood{}) {
		t.Fatalf("got %v, %v", m, err)
	}
}

func TestEveryAgentHasTheirOwnPersonality(t *testing.T) {
	team, err := LoadTeam(".")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, a := range team.Agents {
		if a.Personality == "" || seen[a.Personality] {
			t.Errorf("%s needs a personality of their own", a.ID)
		}
		seen[a.Personality] = true
	}
}
