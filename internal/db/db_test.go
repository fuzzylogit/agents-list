package db_test

import (
	"sync"
	"testing"

	"github.com/fuzzylogit/agents-list/internal/db"
	"github.com/fuzzylogit/agents-list/internal/db/dbtest"
)

func TestMigrateAgainChangesNothing(t *testing.T) {
	pool := dbtest.New(t) // already migrated once
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if err := db.Migrate(t.Context(), pool); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

func TestJobEventsCannotBeRewritten(t *testing.T) {
	pool := dbtest.New(t)
	seed := dbtest.Fill(t, pool, 1)
	if _, err := pool.Exec(t.Context(), `
		WITH j AS (
		  INSERT INTO jobs (id, user_account_id, state, location, shared_summary, policy)
		  VALUES (gen_random_uuid(), $1, 'draft', 'platform', 'x', '{}') RETURNING id)
		INSERT INTO job_events (job_id, seq, type, actor, data, at) SELECT id, 0, 'created', 'test', '{}'::jsonb, now() FROM j`,
		seed.User); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`UPDATE job_events SET type = 'other'`, `DELETE FROM job_events`} {
		if _, err := pool.Exec(t.Context(), sql); err == nil {
			t.Errorf("%s was allowed", sql)
		}
	}
}
