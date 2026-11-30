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
	"sync"

	"github.com/ai-on-gke/grain/pkg/model"
)

// This file is what keeps a run's finish path (afterAgentRun) and the
// reconcile loop off each other's work on the same pull request.
//
// RunDispatch closes a run's row before it returns, and everything
// ProcessResult then does -- opening or updating the pull request,
// classifying it against the trust boundary, judging it against the
// repository's triggers -- happens with no live run to show for it. The
// merge queue's own pass (SyncPullRequests) read "no run on this task" in
// that window and judged the same head itself, at the same time: both
// passed every "has this head been reviewed" read before either had
// written its answer, both filed a review of the same (pull request, head,
// kind), and whichever recorded its gate second orphaned the other's
// review in the queue. Three things close it, any one of which would have
// been enough for the case seen and each of which covers a caller the
// others do not:
//
//   - finishingRuns: a task whose run is being finished still reads as
//     running to the merge queue, which leaves a branch somebody is
//     writing to alone.
//   - pathTriggerJudging: one judgement of a task's pull request at a
//     time, with the task read again inside it, so the second caller finds
//     the head already judged (judgePullRequestTriggers).
//   - coalescedFiling: one filing under a coalescing tag at a time, so two
//     callers can never both find the tag empty (fileCoalesced,
//     filePullRequestReview).
//
// All three are in-process, which is all there is to guard: one daemon
// reconciles a store (a run another daemon started is adopted by the next,
// never run beside it).

// storeScopedKey names something in one store. Keyed by the store as well as
// the name so that two stores in one process -- every test's -- do not
// wait on each other's task "1".
type storeScopedKey struct {
	store *model.Store
	key   string
}

// keyedLocks is a mutex per key, kept only while somebody holds or waits
// for it.
type keyedLocks struct {
	mu    sync.Mutex
	locks map[storeScopedKey]*keyedLock
}

type keyedLock struct {
	mu sync.Mutex
	// waiters counts the holder and everybody waiting, under
	// keyedLocks.mu: the entry is dropped when it reaches zero.
	waiters int
}

// lock takes key's mutex in store and returns what releases it.
func (k *keyedLocks) lock(store *model.Store, key string) (unlock func()) {
	sk := storeScopedKey{store: store, key: key}
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[storeScopedKey]*keyedLock{}
	}
	l := k.locks[sk]
	if l == nil {
		l = &keyedLock{}
		k.locks[sk] = l
	}
	l.waiters++
	k.mu.Unlock()

	l.mu.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Unlock()
			k.mu.Lock()
			if l.waiters--; l.waiters == 0 {
				delete(k.locks, sk)
			}
			k.mu.Unlock()
		})
	}
}

// pathTriggerJudging serializes judgePullRequestTriggers per task.
var pathTriggerJudging keyedLocks

// coalescedFiling serializes filing under one coalescing tag
// (fileCoalesced).
var coalescedFiling keyedLocks

// finishingRuns counts, per task, the runs whose agent has come back (or
// is about to) and whose results are still being processed.
var finishingRuns = struct {
	mu sync.Mutex
	n  map[storeScopedKey]int
}{n: map[storeScopedKey]int{}}

// markRunFinishing records that a run of taskID is being finished, until
// the func it returns is called. Marked before the run's row can close
// (RunDispatch closes it) and cleared after afterAgentRun returns, so
// there is no moment between the two at which the task reads as idle.
func markRunFinishing(store *model.Store, taskID string) (done func()) {
	if store == nil || taskID == "" {
		return func() {}
	}
	sk := storeScopedKey{store: store, key: taskID}
	finishingRuns.mu.Lock()
	finishingRuns.n[sk]++
	finishingRuns.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			finishingRuns.mu.Lock()
			if finishingRuns.n[sk]--; finishingRuns.n[sk] <= 0 {
				delete(finishingRuns.n, sk)
			}
			finishingRuns.mu.Unlock()
		})
	}
}

// runFinishing reports whether a run of taskID is being finished: its row
// may already read finished, and ProcessResult is still writing to its
// branch, its pull request and the task (queueEntry.running).
func runFinishing(store *model.Store, taskID string) bool {
	finishingRuns.mu.Lock()
	defer finishingRuns.mu.Unlock()
	return finishingRuns.n[storeScopedKey{store: store, key: taskID}] > 0
}
