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

package orchestrator_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-on-gke/grain/pkg/agent"
	"github.com/ai-on-gke/grain/pkg/github"
	"github.com/ai-on-gke/grain/pkg/model"
	"github.com/ai-on-gke/grain/pkg/orchestrator"
)

// cycleClock is Config.Now for a test that steps RunCycle through times of
// its own: Set names the instant a cycle runs at, and everything a run
// records when it finishes -- which is read from Config.Now, the wall
// clock when a test sets none -- lands on that timeline too.
type cycleClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *cycleClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// Set moves the clock to at and returns it, for the cycle to run at.
func (c *cycleClock) Set(at time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
	return at
}

// overlappingClient holds the first caller to read a pull request until a
// second has arrived to read it too (or a moment has passed, which is all
// that happens once the two are serialized), so that two judgements of
// one head started together are both past their first read before either
// files anything -- the window a run's finish path and the merge queue
// met in. It also counts the path-trigger hold notes posted on the pull
// request.
type overlappingClient struct {
	github.Client

	mu      sync.Mutex
	arrived int
	both    chan struct{}

	holdNotes atomic.Int32
}

func newOverlappingClient(inner github.Client) *overlappingClient {
	return &overlappingClient{Client: inner, both: make(chan struct{})}
}

func (c *overlappingClient) GetPullRequest(owner, repo string, number int) (github.PullRequestDetail, error) {
	c.mu.Lock()
	c.arrived++
	nth := c.arrived
	if nth == 2 {
		close(c.both)
	}
	c.mu.Unlock()
	if nth == 1 {
		select {
		case <-c.both:
		case <-time.After(300 * time.Millisecond):
		}
	}
	return c.Client.GetPullRequest(owner, repo, number)
}

func (c *overlappingClient) CreateComment(owner, repo string, number int, body string) (int, error) {
	if strings.Contains(body, "grain path-trigger hold") {
		c.holdNotes.Add(1)
	}
	return c.Client.CreateComment(owner, repo, number, body)
}

// reviewsOfHead is every review a gating trigger filed of reviewedID's
// pull request at head, whatever became of it.
func reviewsOfHead(t *testing.T, ctx context.Context, store *model.Store, reviewedID, head string) []model.Task {
	t.Helper()
	tasks, err := store.ListTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.Task
	for _, task := range tasks {
		if task.Parent() == reviewedID && slices.Contains(task.Tags, model.PathTriggerMarkerTag) &&
			slices.Contains(task.Tags, "path-trigger-head:"+strings.ToLower(head)) {
			out = append(out, task)
		}
	}
	return out
}

func holdNotesOn(t *testing.T, ctx context.Context, store *model.Store, taskID string) int {
	t.Helper()
	n := 0
	for _, body := range commentBodies(t, ctx, store, taskID) {
		if strings.Contains(body, "This change touches paths the repository's gating triggers watch") {
			n++
		}
	}
	return n
}

// A run's finish path and the merge queue judging the same new head at the
// same moment file one review of it between them. RunDispatch closes a
// run's row before ProcessResult has judged the pull request, so the merge
// queue read the task as idle and judged the head itself; both were past
// "is this head being reviewed?" before either had filed, each filed a
// review, and the one that recorded its gate second left the other's
// review queued with nothing pointing at it (task 594: four such pairs in
// fifteen hours, each closed by hand).
func TestAFinishingRunAndTheMergeQueueJudgingOneHeadFileOneReview(t *testing.T) {
	t.Parallel()
	ctx, store, sim, client, task := finishGated(t,
		[]model.PathTrigger{gateTrigger("secrets", model.TriggerHumanOnFindings, "config/secrets")},
		"config/secrets/prod.yml")
	// An earlier attempt's head was reviewed, and that review is over:
	// nothing is open under the review's tag for the new head to find.
	first := distinctGatingIDs(reloaded(t, ctx, store, task.ID))[0]
	completeReview(t, ctx, store, first)
	notesBefore := holdNotesOn(t, ctx, store, task.ID)

	pushFile(t, sim.BareRepo, model.BranchName(task.ID), "config/secrets/staging.yml", "new\n")
	head := branchSHA(t, sim.BareRepo, model.BranchName(task.ID))
	got := reloaded(t, ctx, store, task.ID)
	ref, err := model.ParsePullRequestRef(linkOf(got, model.LinkFixes))
	if err != nil {
		t.Fatal(err)
	}

	// Each caller holds its own read of the task, as the two paths do.
	queued := reloaded(t, ctx, store, task.ID)

	overlapping := newOverlappingClient(client)
	at := baseTime.Add(time.Hour)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		// The finish path: it reads the head itself.
		errs[0] = orchestrator.JudgeFinishedPullRequest(ctx, store, overlapping, got, ref, at)
	}()
	go func() {
		defer wg.Done()
		// The merge queue: it names the head it found.
		_, errs[1] = orchestrator.JudgePullRequestTriggers(ctx, store, overlapping, queued, ref, head, at)
	}()
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("judgement %d: %v", i, err)
		}
	}

	reviews := reviewsOfHead(t, ctx, store, task.ID, head)
	if len(reviews) != 1 {
		var ids []string
		for _, r := range reviews {
			ids = append(ids, r.ID)
		}
		t.Fatalf("want one review of %s, got %d (%v)", head, len(reviews), ids)
	}
	after := reloaded(t, ctx, store, task.ID)
	if ids := gatingIDs(after); len(ids) != 1 || ids[0] != reviews[0].ID {
		t.Errorf("the change waits on %v, want only the one review %s", ids, reviews[0].ID)
	}
	if v := linkOf(after, model.LinkPathTriggersRead); v != head {
		t.Errorf("triggers recorded as having read %q, want %s", v, head)
	}
	// Nothing queued that the change does not wait on.
	for _, open := range openReviews(t, ctx, store, task.ID) {
		if open.ID != first && open.ID != reviews[0].ID {
			t.Errorf("review %s is open and nothing waits on it", open.ID)
		}
	}
	if n := holdNotesOn(t, ctx, store, task.ID) - notesBefore; n != 1 {
		t.Errorf("the hold was noted on the task %d times for one head, want once", n)
	}
	if n := overlapping.holdNotes.Load(); n != 1 {
		t.Errorf("the hold was noted on the pull request %d times for one head, want once", n)
	}
	if body := reviews[0].Body; strings.Contains(body, "## Parallel reviews of this head") {
		t.Errorf("the one review is told of a twin:\n%s", body)
	}
}

// What a run leaves behind is stamped with when it finished, not when it
// was dispatched. runOne handed the cycle's instant -- the attempt's start
// -- to everything after the agent came back, so a re-review ProcessResult
// filed was created in the past, behind cursors already handed out, and
// its debounce (counted from its filing) had run out before it began:
// twenty minutes into a three-minute wait.
func TestWhatARunLeavesBehindIsStampedWhenItFinished(t *testing.T) {
	t.Parallel()
	// human: required, so nothing about the first review settling lets
	// the cycle below merge the change out from under the run.
	ctx, store, sim, client, task := finishGated(t,
		[]model.PathTrigger{gateTrigger("secrets", model.TriggerHumanRequired, "config/secrets")},
		"config/secrets/prod.yml")
	first := distinctGatingIDs(reloaded(t, ctx, store, task.ID))[0]
	completeReview(t, ctx, store, first)
	// Sent back for another attempt, its pull request still open.
	if err := store.Observe(ctx, model.Observation{TaskID: task.ID}); err != nil {
		t.Fatal(err)
	}

	dispatched := baseTime.Add(time.Hour)
	const ran = 20 * time.Minute
	finished := dispatched.Add(ran)
	var mu sync.Mutex
	clock := dispatched
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return clock
	}
	pushes := agentFunc(func(ctx context.Context, cfg agent.RunConfig) (*agent.Result, error) {
		pushFile(t, sim.BareRepo, model.BranchName(task.ID), "config/secrets/staging.yml", "new\n")
		mu.Lock()
		clock = finished
		mu.Unlock()
		return &agent.Result{ToolCalls: []agent.ToolCall{{Name: "run_command", Text: "pushed"}}}, nil
	})
	deps := orchestrator.Deps{
		Store: store, Client: client, Sandboxes: orchestrator.NewHostSandboxes(t.TempDir()),
		Framework:  orchestrator.StaticFramework(pushes),
		MaxWorkers: 1,
		Config:     orchestrator.Config{Now: now},
	}
	if err := orchestrator.RunCycle(ctx, deps, dispatched); err != nil {
		t.Fatalf("RunCycle: %v", err)
	}

	obs, err := store.GetObservation(ctx, task.ID)
	if err != nil || obs == nil {
		t.Fatalf("reading the task's observation: %v, %v", obs, err)
	}
	if obs.CompletedAt == nil || !obs.CompletedAt.Equal(finished) {
		t.Errorf("completed at %v, want when the run finished (%s), not when it was dispatched (%s)",
			obs.CompletedAt, finished, dispatched)
	}

	head := branchSHA(t, sim.BareRepo, model.BranchName(task.ID))
	reviews := reviewsOfHead(t, ctx, store, task.ID, head)
	if len(reviews) != 1 {
		t.Fatalf("want one re-review of the head the run pushed (%s), got %d", head, len(reviews))
	}
	review := reviews[0]
	if !review.CreatedAt.Equal(finished) {
		t.Errorf("the re-review was created at %s, want when the run finished (%s)", review.CreatedAt, finished)
	}
	if review.DeferredUntil == nil || !review.DeferredUntil.Equal(finished.Add(orchestrator.ReviewDebounce)) {
		t.Errorf("the re-review is deferred until %v, want %s after the run finished (%s)",
			review.DeferredUntil, orchestrator.ReviewDebounce, finished.Add(orchestrator.ReviewDebounce))
	}
}

// The merge queue leaves a pull request alone while its task's run is
// being finished, as it does while the run is live: the run's row closes
// before ProcessResult has opened, classified and judged the pull request,
// and a queue reading "no run" in between did all three beside it.
func TestTheMergeQueueLeavesAPullRequestAloneWhileItsRunIsBeingFinished(t *testing.T) {
	t.Parallel()
	ctx, store, sim, client, task := finishGated(t,
		[]model.PathTrigger{gateTrigger("secrets", model.TriggerHumanRequired, "config/secrets")},
		"config/secrets/prod.yml")
	judged := branchSHA(t, sim.BareRepo, model.BranchName(task.ID))
	pushFile(t, sim.BareRepo, model.BranchName(task.ID), "config/secrets/staging.yml", "new\n")
	head := branchSHA(t, sim.BareRepo, model.BranchName(task.ID))

	done := orchestrator.MarkRunFinishing(store, task.ID)
	if err := orchestrator.SyncPullRequests(ctx, store, client, baseTime.Add(time.Hour)); err != nil {
		t.Fatalf("SyncPullRequests while the run is being finished: %v", err)
	}
	if v := linkOf(reloaded(t, ctx, store, task.ID), model.LinkPathTriggersRead); v != judged {
		t.Errorf("the queue judged %q while the task's run was being finished, want it left at %s", v, judged)
	}
	if n := len(reviewsOfHead(t, ctx, store, task.ID, head)); n != 0 {
		t.Errorf("the queue filed %d review(s) of %s while the task's run was being finished", n, head)
	}

	// And picks it up once the run is over, had the finish path not.
	done()
	if err := orchestrator.SyncPullRequests(ctx, store, client, baseTime.Add(2*time.Hour)); err != nil {
		t.Fatalf("SyncPullRequests once the run is over: %v", err)
	}
	if v := linkOf(reloaded(t, ctx, store, task.ID), model.LinkPathTriggersRead); v != head {
		t.Errorf("triggers recorded as having read %q once the run was over, want %s", v, head)
	}
	if n := len(reviewsOfHead(t, ctx, store, task.ID, head)); n != 1 {
		t.Errorf("want one review of %s once the run was over, got %d", head, n)
	}
}
