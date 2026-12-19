# Walkthrough: Per-Repository `system:repo-reflection` System Schedule (2026-12-18)

- **Date:** 2026-12-18 (UTC)
- **Task:** [Task #17037](/tasks/17037), branch `grain-qa-stage/17037`, base `main`
- **Plan reference:** `docs/test-plans/2026-12-18.md` §4 (PR #1972 `c06558ea4`)
- **Commit tested:** `574e65b8c` (`origin/main`) before fixes; re-verified after applying both scoped fixes below.
- **Environment:**
  - Debian Linux (`linux/amd64`), Go `1.26.12`, Node.js `v24.22.2`, Playwright `1.62.1` + headless Chromium (`/var/cache/playwright`, viewport `1440×900`).
  - Built Angular UI (`npm run build` in `ui-ng/`) and `grain` + `grain-sandbox` binaries from source.
  - Local loopback Git + minimal GitHub API simulator (`127.0.0.1:18080`) serving bare repositories `acme/repo-a.git` and `acme/repo-b.git` (`main` branch).
  - Real `grain daemon` initialized with `grain init workstation -non-interactive -sandbox-backend host -model-backend agy` against a fresh data directory (embedded SQLite store, internal state repository `grain/config`, `directConfigWrites: true`, `-poll-interval 2s`, `-github-host 127.0.0.1:18080 -github-insecure-http -sandbox-port-base=0`).
  - Antigravity fake-agent script (`fake-agent`) configured via `PUT /api/settings` (`models: ["fake-model"]`) capable of inspecting grants (`grain api routes`, `grain ls src://`), writing `grain-improvement-proposals` via `grain memory doc-write`, and emitting `propose_task` + `comment_on_issue` or `nothing_needed`.

---

## Walkthrough Results

### 1. Automatic schedule seeding & state-repo exclusion — PASS

- **Baseline (0 configured repos, state repo `grain/config` active):**
  - `GET /api/schedules` listed the 5 global system schedules (`system:steward-audit`, `system:release-notes`, `system:pipeline-steward`, `system:memory-agent`, `system:infra-review`) and **no** `system:repo-reflection:grain/config` row.
- **Seeding Repo A via settings & Repo B via task:**
  - Added `acme/repo-a` via `PUT /api/repos/acme/repo-a/settings` (`{"ciMode":"grain"}`).
  - Filed a task targeting `acme/repo-b` via `POST /api/tasks` (`{"title":"Seed task for repo-b","repo":"acme/repo-b","approve":false}` → Task #2).
  - After one reconciliation tick (~2s), `GET /api/schedules` returned both `system:repo-reflection:acme/repo-a` and `system:repo-reflection:acme/repo-b` with:
    - `recurrence`: `{"kind": "everyNMinutes", "everyNMinutes": 4320}` (3 days)
    - `enabled`: `true`
    - `autoApproveProposals`: `true`
    - `system`: `true`
    - `reads`: `["grain/config"]`
    - `capabilities`: `["https://grain.dev/capabilities/api#memory", "https://grain.dev/capabilities/api#self-debug", "https://grain.dev/capabilities/grain#source={}"]`
  - `grain/config` still had no reflection schedule (`[]`).
- **Playwright on `/next/processes`:**
  - Both `acme/repo-a` and `acme/repo-b` reflection rows rendered with zero console or page errors; no `grain/config` reflection row appeared.

### 2. Operator override persistence across restarts — BUGS FOUND & FIXED, THEN PASS

- **Before fix:**
  - On `/next/processes`, the schedule detail pane (`<dl class="g-attrs">`) did **not** show `Auto-approve proposals`, and the **Edit schedule** dialog for `system:repo-reflection:acme/repo-a` had **no** `Auto-approve proposals` switch at all (only Model, Cadence, and Overlap policy) — see **Bug 1** below.
  - Editing cadence to `Daily at 09:00 (UTC)` in `/next/processes` succeeded (`PATCH /api/schedules/system:repo-reflection:acme%2Frepo-a`).
  - Updating `{"autoApproveProposals": false, "enabled": false}` via `PATCH` succeeded; after stopping and restarting `grain daemon` and letting multiple reconciliation ticks run, `enabled: false`, `autoApproveProposals: false`, and `recurrence: daily 09:00 UTC` all persisted untouched.
  - Sending `{"templateId": "system:repo-reflection:acme/repo-b", "autoApproveProposals": false}` via `PATCH` unexpectedly wiped `templateId` to `null` — see **Bug 2** below.
- **After fix (rebuilt UI + daemon):**
  - On `/next/processes`, `system:repo-reflection:acme/repo-a` displayed `Auto-approve proposals: on` (`[data-testid="sched-auto-approve-proposals-val"]`).
  - Opening **Edit** showed the `Auto-approve proposals` switch (`[data-testid="sched-auto-approve-proposals"]`, `aria-checked="true"`). Toggling it off and saving updated the detail pane to `off`, persisted across page reload and daemon restart, with zero page errors.
  - Re-testing `PATCH /api/schedules/system:repo-reflection:acme%2Frepo-b` with `{"templateId": "system:repo-reflection:acme/repo-b", "autoApproveProposals": true}` preserved `templateId: "system:repo-reflection:acme/repo-b"` and set `autoApproveProposals: true`.

### 3. Run-now firing, proposal approval modes, `nothing_needed`, and Memory ledger — PASS (with workstation policy observation)

- **Observation on stock `grain init workstation` policy:**
  - On the first **Run now** firing (Task #3 for `acme/repo-a`), the task remained `queued` because the starter `grain_policy.yml` generated by `grain init workstation` allows `api#self-debug` and `grain#source={}` but omits `https://grain.dev/capabilities/api#memory`. Daemon log:
    `dispatch: candidate 3 skipped: held by local policy: local policy does not allow capability "https://grain.dev/capabilities/api#memory"`
  - Adding `"https://grain.dev/capabilities/api#memory"` to `grain_policy.yml` and restarting unblocked dispatch immediately. (Documented here rather than altering default workstation policy.)
- **Grants verification inside the sandbox (Task #3):**
  - `grain api routes` confirmed the task held `api#self-debug` scopes (`tasks:read`, `deployment:read`, `sandboxes:read`) and `api#memory` scopes (`memory:read`, `memory:write`).
  - `grain ls src://docs/` was authorized by `grain#source` (returning `not found: src:// is not configured on this daemon` rather than `forbidden`, since `-upgrade-src-dir` was unset).
  - `grain memory doc-write grain-improvement-proposals --repo acme/repo-a ...` succeeded (`updatedBy: "3"`, `updatedByKind: "agent"`).
- **Repo A (`autoApproveProposals: false`, Task #3):**
  - Proposed Task #4 (`Add lint check for recurring friction in acme/repo-a`) was held as `state: "proposed"`, `approved: null`, `autoMerge: false`, and surfaced in `/next/inbox`.
- **Repo B (`autoApproveProposals: true`, Task #6):**
  - Proposed Task #7 (`Add lint check for recurring friction in acme/repo-b`) was queued immediately (`state: "queued"`, `approved: true`, `autoMerge: false`, `autoApproveProposals: false` — confirming `autoApproveProposals` does not transitively leak to child tasks and never enables `autoMerge`).
  - Wrote `grain-improvement-proposals` memory document for `acme/repo-b` (`updatedBy: "6"`, `updatedByKind: "agent"`).
- **`nothing_needed` firing (Task #9 on Repo A):**
  - Fake agent called `nothing_needed`; Task #9 closed cleanly (`state: "closed"`, `nothingNeededAction: "close"`, `attempts[0].outcome: "nothing_needed"`, comments recording the reason and `"Closed: the agent found nothing needed."`).
- **Context / Memory UI verification (Playwright):**
  - Navigated to `/next/context`, selected `acme/repo-a`, opened the **Memory Documents (Packs)** tab, and verified `grain-improvement-proposals` rendered with its summary (`Queue of grain-level friction items...`) and full Markdown body (`Grain Improvement Proposals for acme/repo-a`).

### 4. Repository removal pruning — PASS

- Added a settings-only repository `acme/repo-d` (`PUT /api/repos/acme/repo-d/settings` with `{"promptExtension":"temporary note"}`); confirmed `system:repo-reflection:acme/repo-d` was seeded on the next tick.
- Cleared `acme/repo-d` back to empty defaults (`{"promptExtension":""}`), which deleted its `repo_config` row (`RepoConfig.Empty() == true`).
- On the next reconciliation tick, `system:repo-reflection:acme/repo-d` was pruned cleanly from `GET /api/schedules` with daemon log:
  `orchestrator: deleted schedule system:repo-reflection:acme/repo-d: this deployment no longer works in its repository`
- Note: setting `ciMode` to `"github"` stores an explicit non-empty `ci_mode: "github"` string on `repo_config`, which keeps `RepoConfig.Empty()` false until cleared; and tasks cannot be deleted via HTTP (`DELETE /api/tasks/{id}` returns 405), so a repo with historical tasks keeps its reflection schedule (as noted in `docs/repo-reflection.md` §"Left open").

---

## Bugs Found and Fixed

### Bug 1: `/next/processes` did not display or allow editing `autoApproveProposals` on schedules

- **Symptom:** Although `docs/repo-reflection.md` states that each schedule's **auto-approve proposals** switch is editable in Schedules and `processes.models.ts` already typed `autoApproveProposals`, `ui-ng/src/app/processes/processes-page.component.ts` neither rendered `Auto-approve proposals` in the schedule detail pane nor provided a toggle in the Edit/New schedule dialog, nor included `autoApproveProposals` in `POST`/`PATCH /api/schedules` payloads.
- **Fix (`ui-ng/src/app/processes/processes-page.component.ts`):**
  - Display `Auto-approve proposals` (`on`/`off`, `data-testid="sched-auto-approve-proposals-val"`) in the schedule detail pane for non-suite, non-workflow schedules.
  - Add an `Auto-approve proposals` switch (`data-testid="sched-auto-approve-proposals"`) to the schedule create/edit dialog (including built-in system schedules), update the system-schedule banner copy, wire `sDraftAutoApproveProposals` into dirty-tracking, and include `autoApproveProposals` in create and change-only `PATCH` payloads.
- **Regression test:** Added `displays and toggles autoApproveProposals on a system repo-reflection schedule` in `ui-ng/src/app/processes/processes-page.component.spec.ts`.

### Bug 2: `PATCH /api/schedules/{id}` detached system `templateId` on resend and dropped `autoApproveProposals` on template-backed schedules

- **Symptom:**
  1. In `pkg/ui/schedules.go` (`UpdateSchedule`), resending a system schedule's own `templateId` (explicitly allowed as a no-op when resolving `attaching`) left `attaching == nil`, causing the `else` branch's `if req.TemplateID != nil` check to treat it as an explicit detach and wipe `s.TemplateID = nil`.
  2. Applying `req.AutoApproveProposals` lived inside the `else` branch, so a `PATCH` that resent a non-system schedule's `templateId` alongside `autoApproveProposals` entered `else if attaching != nil` and silently dropped `autoApproveProposals`.
- **Fix (`pkg/ui/schedules.go`):**
  - Apply `if req.AutoApproveProposals != nil { s.AutoApproveProposals = *req.AutoApproveProposals }` outside the `SuiteID` / `attaching` / `else` branch.
  - Guard template detachment with `if req.TemplateID != nil && wanted == ""` so a non-empty system `templateId` resend leaves `s.TemplateID` intact.
- **Regression test:** Strengthened `TestASystemSchedulesCadenceOverlapAndSwitchAreTheDeploymentsOwn` and added `TestUpdateScheduleAutoApproveProposalsPreservesTemplateID` in `pkg/ui/system_schedule_test.go`.

---

## Verification

- `go test -v ./pkg/ui -run "TestASystemSchedule|TestUpdateScheduleAutoApproveProposals"` — PASS
- `go test ./pkg/model ./pkg/orchestrator` — PASS (`pkg/model` 21.1s, `pkg/orchestrator` 132.6s)
- `cd ui-ng && npx vitest run src/app/processes/processes-page.component.spec.ts` — PASS (32/32 tests)
- `cd ui-ng && npm run lint` — PASS
- `cd ui-ng && PLAYWRIGHT_BROWSERS_PATH=/var/cache/playwright npx playwright test e2e/next-processes-back-and-footer.spec.ts` — PASS (3/3 tests)
- Live Playwright + `curl` re-verification against rebuilt `grain daemon` — PASS (zero console/page errors).
