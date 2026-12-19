# Walkthrough: `/next/` Model-Quota Pause Hiding, Trigger Review Verdict Carry-Over, and 10k-Task Dispatch Scaling

- **Date:** 2026-12-18 (UTC)
- **Task:** task 17038, branch `grain-qa-stage/17038`, base `main`
- **Commit tested:** `574e65b8c` ("Merge pull request #2001")
- **Test plan:** `docs/test-plans/2026-12-18.md` §5 (PR #1949 `36e7abf3a`, PR #1953 `28dc1ca0c`, PR #1967 `4d590b955`)
- **Outcome:** **PASS — no bugs found.** All three areas verified end-to-end, with new automated regression coverage added for each:
  - Playwright E2E spec: `ui-ng/e2e/next-model-pause-hiding.spec.ts` (2 tests, 0 axe violations)
  - Real-orchestrator + bare-git-remote + fake-agent E2E walkthrough: `tests/e2e/path_trigger_carry_walkthrough_test.go`
  - PostgreSQL prepared-reads & `Store.Close` statement-hygiene regression test: `pkg/model/postgres/prepared_reads_test.go`

## Environment

| Component | Version / Configuration |
| --- | --- |
| OS / Arch | Debian GNU/Linux 13 (trixie), `Linux 6.12.122+deb13-amd64 x86_64` |
| Go | `go1.26.12 linux/amd64` |
| Node.js | `v24.22.2` |
| PostgreSQL | `17.12 (Debian 17.12-0+deb13u1)` (installed via `apt-get install -y postgresql`) |
| Browser | Playwright Chromium (`PLAYWRIGHT_BROWSERS_PATH=/var/cache/playwright`), headless, `1440×900` desktop |
| Server (UI E2E) | Real `grain demo` built from this checkout with `ui-ng` production bundle embedded in `pkg/ui/static-next` |

---

## 1. `/next/` Model-Quota Pause Hiding (PR #1949 `36e7abf3a`)

### Procedure & Stubs
- Built the production Angular bundle (`cd ui-ng && npm run build`) and ran Playwright against the real `grain demo` server serving `/next/`.
- Used `page.route` only to inject controlled `agentPause` / `pipelinePause` / `reconcilerDown` fields into `GET /api/config` responses, `warnings`/`scopes` into `GET /api/usage`, and to assert zero `DELETE /api/pause` requests. All UI state, `localStorage` persistence, routing, and DOM rendering ran in the real `/next/` Angular application.
- Also ran the existing Vitest unit tests (`hidden-pauses.service.spec.ts`, `dispatch-status.spec.ts`, `app.component.spec.ts` — 45/45 passed).

### Steps & Results

| Step | Expected | Observed |
| --- | --- | --- |
| Model-quota pause active with fallback model dispatching (`claude-main` · `claude-opus-4-6`) | Global dispatch banner (`is-warn`) and Tasks Backlog notice both offer **Hide until reset**; live pill shows `.is-paused-warn`. | ✅ Both banners visible with `Hide until reset`; live pill has `.is-paused-warn`. |
| Click **Hide until reset** on global banner | Banner hides; `DELETE /api/pause` is **not** called; `localStorage['grain.hiddenPauses']` written; Undo snackbar appears; live pill drops `.is-paused-warn`; Backlog shows `1 model pause warning hidden until reset.` + **Show**. | ✅ Verified all assertions; `deletePauseCalls === 0`; `localStorage['grain.hiddenPauses']` holds 1 entry. |
| Click **Undo** in snackbar | Global banner and `.is-paused-warn` restore; `localStorage['grain.hiddenPauses']` cleared. | ✅ Banner restored and `localStorage` key removed. |
| Hide from Backlog notice, then reload page | Hidden state persists across full browser reload; global banner stays hidden; live pill remains non-warning; Backlog shows hidden summary. | ✅ Persisted cleanly across `page.reload()`. |
| Open **Next up** popover while hidden and click **Show** | Popover displays pause note with `(warning hidden)` and **Show** button; clicking **Show** restores global banner, Backlog notice, and live pill warning tone. | ✅ Verified `next-up-paused-note`, `next-up-show-pauses`, and full restoration. |
| Hide again, then click **Show** from Backlog | Global banner reappears. | ✅ Restored immediately. |
| Advance reset window beyond 5m jitter tolerance (`+120m` → `+300m`) | Banner reappears for the new reset window. | ✅ Banner reappeared showing the new window reason. |
| Hide new window, then escalate to connection-wide pause (omit `model`) | Banner reappears in error tone (`is-error`) and live pill switches to `.is-paused-error`. | ✅ Reappeared in error tone. |
| Non-hideable states: no fallback model remaining (`falls back to nothing`), deployment `pipelinePause`, and `reconcilerDown` | None of these offer **Hide until reset** on the global banner or Tasks Backlog notice. | ✅ `dispatch-banner-hide` and `backlog-dispatch-hide` have count `0` in all three states. |
| Accessibility (`axe()`) | 0 violations. | ✅ `axe()` returned `[]`. |

**Regression spec added:** `ui-ng/e2e/next-model-pause-hiding.spec.ts` (`2 passed (22.3s)`).

---

## 2. Trigger Review Verdict Carry-Over (PR #1953 `28dc1ca0c`)

### Procedure
- Ran end-to-end against the real orchestrator (`orchestrator.RunCycle`), real declaration sync (`repodecl.Load` reading `.grain/triggers/` and `.grain/templates/` off `main`), real local bare git remote, `githubsim`, and scripted fake agent (`tests/e2e/path_trigger_carry_walkthrough_test.go`, `go test -v -race`).
- Configured two gating pull-request path triggers:
  - `.grain/triggers/docs.yml`: `paths: [docs/**]`, `gate: true`, `template: docs-review`
  - `.grain/triggers/config.yml`: `paths: [config/**]`, `gate: true`, `sensitive: true`, `human: required`, `approvers: [team:default, alice]`, `template: config-review`

### Steps & Results

| Step | Expected | Observed |
| --- | --- | --- |
| Initial PR commit (`head1`) touching `docs/guide.md`, `docs/notes.md`, and `config/app.yaml` | Both `docs-review` (#4) and `config-review` (#3) are filed and finish clean; `path-trigger-reviewed` records both at `head1`; PR remains in `awaiting_submit` with `trigger:config` pending human approval. | ✅ 1 review per kind; both recorded at `head1`; state `awaiting_submit` with `trigger:config=team:default,alice` pending. |
| Follow-up commit (`head2`) touching only `config/app.yaml` | `docs-review` verdict carries (`docs-review=4@<head2>`, no new `docs-review` task dispatched); `config-review` dispatches incremental re-review (#5) after debounce; `human: required` still gates (`state=awaiting_submit`, `auto_merge=false`). | ✅ Logged `review 4's clean verdict carries`; `docs-review` count stayed `1`; `config-review` count became `2` (#5); `awaiting_submit` + `auto_merge=false` preserved. |
| Third commit (`head3`) reverting `docs/notes.md` back to `main` (while `docs/guide.md` remains modified) | `docs-review` does **not** carry and dispatches re-review (#6) naming `docs/notes.md` in its delta body; `config-review` carries (#5 at `head3`). | ✅ `docs-review` count became `2` (#6) mentioning `docs/notes.md`; `config-review` carried `5@<head3>` (count stayed `2`). |
| Human `Submit` by `owner` on `head3` | Releases `human: required` gate and PR merges cleanly. | ✅ Merged cleanly (`TestPathTriggerVerdictCarryOverWalkthrough`, `27.22s`, `-race` clean). |

**Regression test added:** `tests/e2e/path_trigger_carry_walkthrough_test.go`.

---

## 3. 10,000-Task Dispatch Scaling & `preparedReads` Hygiene (PR #1967 `4d590b955`)

### Note on Test Package Path
- `docs/test-plans/2026-12-18.md` §5 lists `./pkg/orchestrator` as the package for `TestScalabilityLimits/OrchestratorMetadataScalability`; the test actually lives in `./tests/e2e` (`tests/e2e/scalability_test.go`).

### 10,000-Task Dispatch Benchmark (`GRAIN_SCALABILITY_TEST=1`)
Command:
```bash
GRAIN_SCALABILITY_TEST=1 go test -v ./tests/e2e -run TestScalabilityLimits/OrchestratorMetadataScalability -timeout 10m
```

| Metric | Measured | Budget / Target |
| --- | --- | --- |
| Task population (10,000 tasks) | `7.17s` (`1,394.9 tasks/sec`) | — |
| `RunCycle` latency (10 ticks) | min `2.65s`, **p50 `2.97s`**, p90/p95/p99/**max `4.23s`**, avg `3.04s` | `< 30s` (7× headroom on max, 10× on p50) |
| Dispatch wait within tick (10 ticks) | min `313.6ms`, p50 `333.5ms`, max `374.0ms`, avg `335.3ms` | — |
| Last-cycle `dispatch` reconciler | `2.33s` of `2.65s` total | — |

### `preparedReads` & `Store.Close` Hygiene (SQLite + PostgreSQL)
- **SQLite:** `go test -v ./pkg/model -run TestPreparedReads` → `TestPreparedReadsSeeLaterWrites` passed (`0.04s`).
- **PostgreSQL 17 (`GRAIN_REQUIRE_POSTGRES=1`):**
  - Existing Postgres store tests (`TestTaskRoundTripsWithEveryCollection`, `TestDrivenTaskStatesOnPostgres`, `TestSchemaAppliesAndIsIdempotent`) all passed.
  - Added `TestPreparedReadsSeeLaterWritesAndClose` in `pkg/model/postgres/prepared_reads_test.go` pinning a single pooled connection and inspecting `pg_prepared_statements` before and after `Store.Close()`:
    - Before `Store.Close()`: 13 explicit `stmt_*` statements created by `preparedReads` (alongside 31 implicit `pgx/v5` `stmtcache_*` entries).
    - After `Store.Close()`: **0** explicit `stmt_*` statements remaining (all 13 cleanly deallocated, no leaked statements), and a subsequent `GetTask` cleanly re-prepares and sees the latest write.
    - Verified with `GRAIN_REQUIRE_POSTGRES=1 go test -v -race -count=2 ./pkg/model/postgres -run TestPreparedReadsSeeLaterWritesAndClose` (passed).

## Findings & Follow-Ups
- **Bugs found:** None.
- **Minor doc note:** `TestScalabilityLimits/OrchestratorMetadataScalability` is in `./tests/e2e` rather than `./pkg/orchestrator` (noted above; no code change needed).
- **Environment note:** `postgresql` is not preinstalled in the stock sandbox image and was installed via `sudo apt-get update && sudo apt-get install -y postgresql` to run PostgreSQL-backed store verification with `GRAIN_REQUIRE_POSTGRES=1`.
