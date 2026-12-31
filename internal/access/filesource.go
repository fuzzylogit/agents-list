package access

import (
	"context"
	"encoding/json"
	"os"
	"time"
)

// FileSource reads access state from a JSON file, a list of updates. It stands
// in for the control plane in local tests and must not be used for real jobs.
// Replace the file by renaming a new one over it.
type FileSource struct {
	Path  string
	Every time.Duration // default 100 ms
}

func (f FileSource) Snapshot(context.Context) ([]Update, error) {
	b, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, err
	}
	var us []Update
	return us, json.Unmarshal(b, &us)
}

func (f FileSource) Watch(ctx context.Context) (<-chan Update, error) {
	every := f.Every
	if every <= 0 {
		every = 100 * time.Millisecond
	}
	ch := make(chan Update)
	go func() {
		defer close(ch)
		last := map[string]Update{}
		for n := 0; ; n++ {
			us, err := f.Snapshot(ctx)
			if err != nil {
				return // broken: no heartbeat without a good read
			}
			if n%10 == 0 {
				us = append(us, Update{})
			}
			for _, u := range us {
				if u.JobID != "" && last[u.JobID] == u {
					continue
				}
				last[u.JobID] = u
				select {
				case ch <- u:
				case <-ctx.Done():
					return
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
		}
	}()
	return ch, nil
}
