// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package postgres_test

import (
	"testing"

	"github.com/ai-on-gke/grain/pkg/model"
)

func TestPreparedReadsSeeLaterWritesAndClose(t *testing.T) {
	t.Parallel()
	st, db, ctx := openStore(t)

	// Pin a single pooled connection so pg_prepared_statements observes the
	// same PostgreSQL session before and after Store.Close.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	tsk := task("pg-prepared-1", true)
	tsk.Title = "first"
	if err := st.PutTask(ctx, tsk); err != nil {
		t.Fatalf("PutTask: %v", err)
	}
	for _, want := range []string{"first", "second", "third"} {
		if want != "first" {
			tsk.Title = want
			if err := st.PutTask(ctx, tsk); err != nil {
				t.Fatalf("PutTask: %v", err)
			}
		}
		got, err := st.GetTask(ctx, tsk.ID)
		if err != nil || got == nil {
			t.Fatalf("GetTask = %v, %v", got, err)
		}
		if got.Title != want {
			t.Fatalf("GetTask title = %q after writing %q", got.Title, want)
		}
	}

	if ready, err := st.IsReady(ctx, tsk.ID); err != nil || !ready {
		t.Fatalf("IsReady = %v, %v; want true", ready, err)
	}
	if streak, err := st.FailureStreak(ctx, tsk.ID); err != nil || streak != nil {
		t.Fatalf("FailureStreak = %+v, %v; want nil", streak, err)
	}
	if w, err := st.GrantWaitOf(ctx, tsk.ID); err != nil || w != nil {
		t.Fatalf("GrantWaitOf before wait = %v, %v", w, err)
	}
	if err := st.SetGrantWait(ctx, model.GrantWait{
		TaskID:     tsk.ID,
		Capability: model.QuotaWaitCapability,
		Resource:   "full",
		WaitingAt:  now,
	}); err != nil {
		t.Fatalf("SetGrantWait: %v", err)
	}
	if w, err := st.GrantWaitOf(ctx, tsk.ID); err != nil || w == nil || w.Resource != "full" {
		t.Fatalf("GrantWaitOf after SetGrantWait = %+v, %v", w, err)
	}
	if err := st.ClearGrantWait(ctx, tsk.ID); err != nil {
		t.Fatalf("ClearGrantWait: %v", err)
	}
	if w, err := st.GrantWaitOf(ctx, tsk.ID); err != nil || w != nil {
		t.Fatalf("GrantWaitOf after ClearGrantWait = %+v, %v", w, err)
	}

	// pgx names explicit sql.Stmt preparations "stmt_<hash>" (distinct from
	// its own implicit "stmtcache_<hash>" query cache). Confirm explicit
	// prepared statements were created and then fully deallocated by Close.
	const countExplicitPrepared = `SELECT COUNT(*) FROM pg_prepared_statements WHERE name LIKE 'stmt\_%' ESCAPE '\'`
	var before int
	if err := db.QueryRowContext(ctx, countExplicitPrepared).Scan(&before); err != nil {
		t.Fatalf("query pg_prepared_statements before Close: %v", err)
	}
	if before == 0 {
		t.Fatalf("expected explicit prepared statements before Store.Close, got 0")
	}

	if err := st.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}

	var after int
	if err := db.QueryRowContext(ctx, countExplicitPrepared).Scan(&after); err != nil {
		t.Fatalf("query pg_prepared_statements after Close: %v", err)
	}
	if after != 0 {
		t.Fatalf("explicit pg_prepared_statements after Store.Close = %d, want 0 (had %d before Close)", after, before)
	}

	// Re-reading after Close re-prepares cleanly and sees the latest write.
	if got, err := st.GetTask(ctx, tsk.ID); err != nil || got == nil || got.Title != "third" {
		t.Fatalf("GetTask after Close = %v, %v", got, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("second Store.Close: %v", err)
	}
}
