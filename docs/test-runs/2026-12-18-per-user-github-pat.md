# Test Run: Per-User GitHub PAT Ownership, Author Signing, and Task Holds (2026-12-18 §2)

**Date:** 2026-12-18 (UTC)
**Test plan:** `docs/test-plans/2026-12-18.md` §2 (PR #1032 `768a0ea4b`, commits `c3637bfc8`, `50350ddcd`, `33421661d`, `cba73da8a`)
**Branch:** `grain-qa-stage/17035`

---

## Summary

End-to-end walkthrough of per-user GitHub PAT registration, per-task credential isolation, `Signed by <Author> (via Grain)` attribution, task-author PAT enforcement holds (`userGitCredentialTaskHold`), pre-filing reachability with per-user-only PATs (`Reach.UserRefusal`), PR review-comment reply PAT attribution, and `/next/settings/git` UI parity.

- **Steps 1, 2, and 4 passed** against a live `grain daemon` + mock OIDC JWKS provider + local mock GitHub HTTP/Git server + real `grain` and `grain-sandbox` CLIs + stub agent.
- **Step 3 (pre-filing reachability) revealed a notable behavior difference vs. the test plan:** with only per-user PATs configured (no deployment-wide default), `Reach.UserRefusal` uses Alice's PAT for Alice (succeeding on reachable repos and refusing `acme/unreachable` with an actionable error), but for Carol (who has no PAT) `Store.UserGitCredentialOn` intentionally falls back to `MatchTeamGitConnection` → Alice's PAT (commit `cba73da8a`) so Carol's task can enter the queue and be held by `userGitCredentialTaskHold`. See **Finding F2** below.
- **Step 5 (`/next/settings/git` parity) confirmed a UI gap (Finding F1) and fixed it in this PR:** PR #1032 updated only classic `ui/src/components/settings/GitConnections.jsx`, leaving Angular `/next/settings/git` (`ui-ng/src/app/settings/settings-code.component.ts`) without a `User` column, without the `Require per-user GitHub token` switch, and without the `User (task author)` input on the Add Git connection form. Added full parity in `ui-ng/` with Vitest and Playwright E2E regression tests.

---

## Environment & Harness

1. **Daemon & Auth:** Real `grain daemon` (`daemon.Run`) backed by a fresh SQLite data directory, with RS256 OIDC ID token verification against a local mock JWKS server (`UiOAuthClientID`, `UiOAuthCLIClientID`, `UiOAuthKeysURL`, `UiOAuthHostedDomains: "example.com"`, `UiAllowedPrincipals` granting `admin` to `alice@example.com`, `bob@example.com`, and `carol@example.com`).
2. **Mock GitHub REST + Git HTTP Server:** Loopback HTTP server serving `git-http-backend` for `/acme/widgets.git/...` and `githubsim.Sim` + `/user` + `/user/repos` for GitHub REST/GraphQL APIs, rejecting unauthenticated/unknown tokens with `401` and recording the `Authorization` token on every git and REST request.
   - `ghp_alice_pat_...` → `{login: "alice-gh", name: "Alice Example"}`
   - `ghp_bob_pat_...` → `{login: "bob-gh", name: "Bob Example"}`
   - `ghp_carol_pat_...` → `{login: "carol-gh", name: "Carol Example"}`
   - `ghp_default_pat_...` → `{login: "default-bot", name: "Default Bot"}`
3. **Real CLIs & Stub Agent:** Compiled `./cmd/grain` (host CLI) and `./cmd/grain-sandbox` (sandbox CLI) binaries; stub `claude` agent committing and pushing branches and calling `grain-sandbox pr reply --comment-id <id>` during PR review-comment follow-ups.
4. **Browser E2E:** Playwright (`@playwright/test` 1.62.1) with Chromium against a live `grain demo` server serving the rebuilt Angular bundle (`/next/settings/git`).

---

## Walkthrough Execution & Results

### Step 1: Per-User PAT Registration & Isolation — PASS
- Ran `grain git-login -with-token -host <mock> -base-url <url> -user alice@example.com` and `-user bob@example.com` and `-default` using Alice's OAuth Bearer token:
  - Alice: `Authenticated to <mock> as Alice Example for user alice@example.com: this deployment now clones, pushes, and signs new pull requests and comments as "Signed by Alice Example (via Grain)".`
  - Bob: `Authenticated to <mock> as Bob Example for user bob@example.com: this deployment now clones, pushes, and signs new pull requests and comments as "Signed by Bob Example (via Grain)".`
  - Default (`-default`): `Authenticated to <mock> as Default Bot: ...` (unbound to any user).
- Verified `grain git-connections` printed `(user: alice@example.com)`, `(user: bob@example.com)`, and the unbound default connection without a `(user: ...)` suffix.
- Removed the `-default` connection so only per-user PATs remained.
- Filed and ran Alice's task (`owner="alice@example.com"`): all 18 recorded mock GitHub requests (git clone, git push, PR creation `#9000`) authenticated strictly with Alice's PAT; PR body contained `Signed by Alice Example (via Grain)`.
- Filed and ran Bob's task (`owner="bob@example.com"`): all git clone/push and PR creation (`#9001`) requests authenticated strictly with Bob's PAT; PR body contained `Signed by Bob Example (via Grain)`. Neither leaked credentials across tasks.

### Step 2: Task-Author PAT Ownership Hold & Unblock — PASS
- Enabled `requireUserGitCredential: true` via `PUT /api/deployment`.
- Filed a task authored by Carol (`carol@example.com`, no PAT) and seeded an unassigned task (`#9901`, no `Owner`, `Creator`, or human `Filing` actor).
- Verified `userGitCredentialTaskHold` held both tasks in `queued` state with `team-setup` waits and neither dispatched:
  - Carol's task: `task author carol@example.com has no GitHub credential -- add a git connection for carol@example.com in Settings -> Git (/settings/git)`
  - Unassigned task: `this task has no attributed author and therefore has no GitHub credential -- sign in with a verified identity and add a git connection in Settings -> Git (/settings/git)`
- Registered Carol's PAT via `grain git-login -with-token -user carol@example.com`.
- Confirmed Carol's hold cleared on the next orchestrator tick, her task dispatched and opened PR `#9002` with `Signed by Carol Example (via Grain)`, while the unassigned task `#9901` remained held in `queued` state.

### Step 3: Pre-Filing Reachability with Per-User-Only PATs — PASS WITH OBSERVATION (F2)
- With no deployment-wide PAT configured (only Alice's and Bob's personal PATs):
  - Alice filing against `acme/widgets` succeeded via `Reach.UserRefusal` using Alice's PAT.
  - Alice filing against `acme/unreachable` was refused with an actionable error: `the deployment's GitHub credential "grain-git-c-..." cannot push to acme/unreachable (its target repository) -- give the credential access on GitHub, or choose another in Settings → Git (/settings/git), then file this again.`
  - Carol filing against `acme/widgets` was **accepted into the queue** (not refused at filing time) and then held by `userGitCredentialTaskHold` (see F2).

### Step 4: PR Review-Comment Reply PAT Attribution — PASS
- Seeded an inline review comment (`#501`) from `reviewer-ext` on Alice's open PR `#9000`.
- Orchestrator detected the new review comment (polling with Alice's PAT) and dispatched a follow-up run on Alice's task.
- The stub agent executed `grain-sandbox pr reply "Addressed review feedback" --comment-id 501`, routing through `PullRequestOpener.reviewTool` → `github.ForTask`.
- Verified `POST /repos/acme/widgets/pulls/9000/comments/501/replies` on the mock GitHub server authenticated with Alice's PAT (`patAlice`).

### Step 5: `/next/settings/git` UI Parity Check — GAP FOUND & FIXED (F1)
- Inspected `ui-ng/src/app/settings/settings-code.component.ts` and verified in Playwright that `/next/settings/git` lacked:
  1. The `User` column on the Git connections table (`c.user` vs `Default`).
  2. The `Require per-user GitHub token` enforcement switch (`PUT /api/deployment` `{ requireUserGitCredential }`).
  3. The `User (task author)` input (`taskUser` in `POST /api/deployment/git-connections`) and its required validation when `requireUserGitCredential` is enabled.
- Implemented all three in `ui-ng/src/app/settings/settings-code.component.ts`, added unit test coverage in `ui-ng/src/app/settings/settings-page.component.spec.ts`, rebuilt `pkg/ui/static-next`, and verified live in Chromium via `ui-ng/e2e/next-per-user-git-pat.spec.ts`.

---

## Findings

### F1 (Fixed): `/next/settings/git` Missing Per-User Git PAT Controls & Display
- **Root cause:** PR #1032 updated classic React `ui/src/components/settings/GitConnections.jsx` and `ui/src/gitConnections.js` without updating Angular `ui-ng/src/app/settings/settings-code.component.ts`.
- **Fix:** Updated `settings-code.component.ts` to:
  - Render a `User` column in the Git connections table showing `c.user` or `Default`.
  - Add the `Require per-user GitHub token` switch (`data-testid="require-user-git-credential-switch"`) calling `PUT /api/deployment` with `{ requireUserGitCredential }`.
  - Add the `User (task author)` input (`data-testid="input-git-conn-user"`) sending `taskUser` on `POST /api/deployment/git-connections` and gating submit when `requireUserGitCredential` is enabled.
- **Tests:** `ui-ng/src/app/settings/settings-page.component.spec.ts` (39/39 passing) and `ui-ng/e2e/next-per-user-git-pat.spec.ts` (1/1 passing in Chromium).

### F2 (Design Observation): Pre-Filing Reachability Falls Back to Another User's PAT When Only Per-User PATs Exist
- **Observed behavior:** In `pkg/model/store.go` (`UserGitCredentialOn`), when a user without a PAT (Carol) files a task and no deployment-wide default PAT exists, `UserGitCredentialOn` falls back to `GitConnectionOn` → `MatchTeamGitConnection`, which returns `bestAny` (Alice's personal PAT) per commit `cba73da8a` (`TestAddTeamGitConnectionPerUserPATAndReplaceScoping`).
- **Implication:** This intentionally allows Carol to file a task that then waits on `userGitCredentialTaskHold` instead of failing at filing time. However, it also means Carol's pre-filing reachability check probes GitHub using Alice's personal PAT (and if unreachable, quotes Alice's credential ID in the refusal text). Left unchanged here because `cba73da8a` explicitly unit-tested this behavior; operators requiring strict per-user isolation during pre-filing reachability should consider skipping `Reach` or refusing at filing time when `EnforcesUserGitCredentialOn` is true and the filing user has no PAT.

---

## Verification & Regression Tests

- `go test -v -timeout 180s ./tests/e2e -run TestPerUserGitHubPATWalkthrough` — **PASS** (44.75s)
- `go test ./tests/hygiene/...` — **PASS**
- `cd ui-ng && npx vitest run src/app/settings/settings-page.component.spec.ts` — **PASS** (39 tests)
- `cd ui-ng && npm run lint && npx prettier --check ...` — **PASS**
- `cd ui-ng && npm run build && PLAYWRIGHT_BROWSERS_PATH=/var/cache/playwright npx playwright test e2e/next-per-user-git-pat.spec.ts --project=desktop` — **PASS** (5.8s)
