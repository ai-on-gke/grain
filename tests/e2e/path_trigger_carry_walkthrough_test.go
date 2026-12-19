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

package e2e

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-on-gke/grain/pkg/model"
)

// TestPathTriggerVerdictCarryOverWalkthrough exercises docs/test-plans/2026-12-18.md §5
// (PR #1953) end-to-end against the real orchestrator, local bare git remote,
// githubsim, and scripted agent:
//  1. Two gating path triggers: docs/** (automated) and config/** (human: required).
//  2. Initial PR touches both docs/** (two files) and config/**; both reviews finish clean.
//  3. Follow-up commit touches only config/**: docs/** verdict carries (same review ID,
//     path-trigger-reviewed link advances to head2, no new docs review dispatched), while
//     config/** re-reviews and human: required still gates on Submit.
//  4. Third commit reverts one docs/** file back to main: docs/** does NOT carry and
//     dispatches a re-review naming the reverted file, while config/** carries.
func TestPathTriggerVerdictCarryOverWalkthrough(t *testing.T) {
	t.Parallel()

	w := newTriggerWorld(t, map[string]string{
		"docs/guide.md":   "# Guide\ninitial\n",
		"docs/notes.md":   "# Notes\ninitial\n",
		"config/app.yaml": "mode: prod\n",
		".grain/triggers/docs.yml": strings.Join([]string{
			"on: pull_request",
			"paths: [docs/**]",
			"gate: true",
			"template: docs-review",
			"",
		}, "\n"),
		".grain/templates/docs-review.yml": strings.Join([]string{
			"name: Docs review",
			"title: \"Review docs changes\"",
			"body: |",
			"  Review docs changes for {{paths}}.",
			"",
		}, "\n"),
		".grain/triggers/config.yml": strings.Join([]string{
			"on: pull_request",
			"paths: [config/**]",
			"gate: true",
			"sensitive: true",
			"human: required",
			"approvers: [team:default, alice]",
			"template: config-review",
			"",
		}, "\n"),
		".grain/templates/config-review.yml": strings.Join([]string{
			"name: Config review",
			"title: \"Review config changes\"",
			"body: |",
			"  Review config changes for {{paths}}.",
			"",
		}, "\n"),
	})

	rules, err := w.store.PathTriggersOf(w.ctx, widgets)
	if err != nil || len(rules) != 2 {
		t.Fatalf("declaration sync stored %d triggers (err=%v), want 2", len(rules), err)
	}

	// Step 1: Push a PR touching both docs/** (2 files) and config/**.
	subject := w.create("update docs and config", true, nil)
	w.workThenReview(subject.ID,
		"printf '# Guide\\nv2\\n' > docs/guide.md && "+
			"printf '# Notes\\nv2\\n' > docs/notes.md && "+
			"printf 'mode: staging\\n' > config/app.yaml",
		nil,
	)

	w.cycle()
	branch := model.BranchName(subject.ID)
	head1 := w.head(branch)

	// Approve and run both initial trigger reviews to clean completion.
	w.reviewsFinished(subject.ID)
	w.cycle()

	reviewsOfKind := func(kind string) []model.Task {
		all, err := w.store.ListTasks(w.ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []model.Task
		for _, tsk := range all {
			if !hasTagE2E(tsk, model.PathTriggerMarkerTag) {
				continue
			}
			for _, tg := range tsk.Tags {
				if strings.HasSuffix(tg, ":"+kind) {
					out = append(out, tsk)
					break
				}
			}
		}
		return out
	}

	lastReviewedLink := func(tsk model.Task, kind string) (reviewID, head string, ok bool) {
		prefix := kind + "="
		for _, l := range tsk.Links {
			if l.Kind != model.LinkPathTriggerReviewed || !strings.HasPrefix(l.Target, prefix) {
				continue
			}
			rest := strings.TrimPrefix(l.Target, prefix)
			id, sha, found := strings.Cut(rest, "@")
			if found {
				return id, sha, true
			}
		}
		return "", "", false
	}

	const (
		docsKind   = "repo:template:acme:widgets:docs-review"
		configKind = "repo:template:acme:widgets:config-review"
	)

	got1 := w.task(subject.ID)
	docsID1, docsHead1, ok := lastReviewedLink(got1, docsKind)
	if !ok || docsHead1 != head1 {
		t.Fatalf("after head1: docs-review link = (%q, %q, %v), want head1=%s (links: %+v)", docsID1, docsHead1, ok, head1, got1.Links)
	}
	cfgID1, cfgHead1, ok := lastReviewedLink(got1, configKind)
	if !ok || cfgHead1 != head1 {
		t.Fatalf("after head1: config-review link = (%q, %q, %v), want head1=%s (links: %+v)", cfgID1, cfgHead1, ok, head1, got1.Links)
	}
	if len(reviewsOfKind(docsKind)) != 1 || len(reviewsOfKind(configKind)) != 1 {
		t.Fatalf("after head1: docs reviews=%d, config reviews=%d; want 1 each",
			len(reviewsOfKind(docsKind)), len(reviewsOfKind(configKind)))
	}
	if st := w.state(subject.ID); st != model.StateAwaitingSubmit {
		t.Fatalf("after head1 reviews: state = %q, want awaiting_submit (human: required on config)", st)
	}
	if p := pendingRules(got1); !slices.Contains(p, "trigger:config=team:default,alice") {
		t.Fatalf("after head1: pending approvals = %v, want trigger:config", p)
	}

	// Step 2: Push a follow-up commit touching ONLY config/**.
	pushCommit := func(msg string, fn func(dir string)) string {
		dir := filepath.Join(t.TempDir(), "b")
		run(t, filepath.Dir(dir), "git", "clone", "-q", "-b", branch, w.remote, dir)
		run(t, dir, "git", "config", "user.email", "dev@example.com")
		run(t, dir, "git", "config", "user.name", "dev")
		fn(dir)
		run(t, dir, "git", "add", "-A")
		run(t, dir, "git", "commit", "-q", "-m", msg)
		run(t, dir, "git", "push", "-q", "origin", branch)
		return w.head(branch)
	}

	head2 := pushCommit("update config only", func(dir string) {
		mustWriteFile(t, filepath.Join(dir, "config/app.yaml"), "mode: canary\n")
	})

	// Run a cycle to observe head2, then advance past reviewDebounce (3m) so
	// the config re-review dispatches and finishes.
	w.cycle()
	w.now = w.now.Add(4 * time.Minute)
	w.reviewsFinished(subject.ID)
	w.cycle()

	got2 := w.task(subject.ID)
	docsID2, docsHead2, ok := lastReviewedLink(got2, docsKind)
	if !ok || docsID2 != docsID1 || docsHead2 != head2 {
		t.Fatalf("after head2 (config-only): docs-review link = (%q, %q, %v), want carried (%q, %q)",
			docsID2, docsHead2, ok, docsID1, head2)
	}
	if n := len(reviewsOfKind(docsKind)); n != 1 {
		t.Fatalf("after head2 (config-only): docs-review count = %d, want 1 (verdict should carry without new review)", n)
	}
	cfgID2, cfgHead2, ok := lastReviewedLink(got2, configKind)
	if !ok || cfgID2 == cfgID1 || cfgHead2 != head2 {
		t.Fatalf("after head2 (config-only): config-review link = (%q, %q, %v), want new review != %q at %q",
			cfgID2, cfgHead2, ok, cfgID1, head2)
	}
	if n := len(reviewsOfKind(configKind)); n != 2 {
		t.Fatalf("after head2 (config-only): config-review count = %d, want 2", n)
	}
	if st := w.state(subject.ID); st != model.StateAwaitingSubmit {
		t.Fatalf("after head2: state = %q, want awaiting_submit (human: required still gates)", st)
	}
	if got2.AutoMerge {
		t.Fatalf("after head2: auto_merge = true, want false while human: required trigger is unsubmitted")
	}
	if p := pendingRules(got2); !slices.Contains(p, "trigger:config=team:default,alice") {
		t.Fatalf("after head2: pending approvals = %v, want trigger:config", p)
	}

	// Step 3: Push a commit reverting docs/notes.md back to main (docs/guide.md stays modified).
	head3 := pushCommit("revert docs/notes.md to main", func(dir string) {
		mustWriteFile(t, filepath.Join(dir, "docs/notes.md"), "# Notes\ninitial\n")
	})

	w.cycle()
	w.now = w.now.Add(4 * time.Minute)
	w.reviewsFinished(subject.ID)
	w.cycle()

	got3 := w.task(subject.ID)
	docsID3, docsHead3, ok := lastReviewedLink(got3, docsKind)
	if !ok || docsID3 == docsID1 || docsHead3 != head3 {
		t.Fatalf("after head3 (revert docs/notes.md): docs-review link = (%q, %q, %v), want new review != %q at %q",
			docsID3, docsHead3, ok, docsID1, head3)
	}
	if n := len(reviewsOfKind(docsKind)); n != 2 {
		t.Fatalf("after head3 (revert docs/notes.md): docs-review count = %d, want 2", n)
	}
	docsReview2 := w.task(docsID3)
	if !strings.Contains(docsReview2.Body, "docs/notes.md") {
		t.Errorf("docs re-review body does not mention reverted file docs/notes.md:\n%s", docsReview2.Body)
	}
	// Config was untouched in head3, so its clean verdict from head2 should carry!
	cfgID3, cfgHead3, ok := lastReviewedLink(got3, configKind)
	if !ok || cfgID3 != cfgID2 || cfgHead3 != head3 {
		t.Fatalf("after head3: config-review link = (%q, %q, %v), want carried (%q, %q)",
			cfgID3, cfgHead3, ok, cfgID2, head3)
	}
	if n := len(reviewsOfKind(configKind)); n != 2 {
		t.Fatalf("after head3: config-review count = %d, want 2 (should carry)", n)
	}

	// Human Submit releases the human: required gate and allows merge.
	if err := w.ui.Submit(w.as("owner"), subject.ID); err != nil {
		t.Fatalf("human Submit after head3: %v", err)
	}
	w.markAllClean()
	w.cycles(5, func() bool { return w.merged(branch) })
	if !w.merged(branch) {
		t.Fatalf("PR did not merge after human Submit on head3 (state=%s, comments=%s)",
			w.state(subject.ID), w.comments(subject.ID))
	}
}
