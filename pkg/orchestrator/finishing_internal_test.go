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

package orchestrator

import (
	"testing"
	"time"
)

// runFinishTime stays on the timeline the run was dispatched on: the
// configured clock when there is one and it has moved on, the dispatch
// instant when that clock is behind it, and the dispatch instant plus the
// time the dispatch really took when there is no clock at all.
func TestRunFinishTimeStaysOnTheDispatchTimeline(t *testing.T) {
	t.Parallel()
	dispatched := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	clockAt := func(at time.Time) Config { return Config{Now: func() time.Time { return at }} }

	later := dispatched.Add(20 * time.Minute)
	if got := runFinishTime(clockAt(later), dispatched, time.Now()); !got.Equal(later) {
		t.Errorf("with the clock at %s: %s, want the clock's reading", later, got)
	}
	behind := dispatched.Add(-time.Hour)
	if got := runFinishTime(clockAt(behind), dispatched, time.Now()); !got.Equal(dispatched) {
		t.Errorf("with the clock behind the dispatch: %s, want the dispatch instant %s", got, dispatched)
	}

	// No clock: a dispatch that began twenty minutes ago by the wall
	// clock finished twenty minutes after the instant it was dispatched
	// at, whatever timeline that instant is on.
	began := time.Now().Add(-20 * time.Minute)
	got := runFinishTime(Config{}, dispatched, began)
	if got.Before(dispatched.Add(20*time.Minute)) || got.After(dispatched.Add(21*time.Minute)) {
		t.Errorf("with no clock, 20m into the dispatch: %s, want about %s", got, dispatched.Add(20*time.Minute))
	}
}
