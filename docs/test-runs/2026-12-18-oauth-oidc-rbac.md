# Walkthrough: Direct Google OAuth 2.0 / OIDC Login, CLI PKCE Flow, and RBAC Allowlist

**Date:** 2026-12-18  
**Test plan:** `docs/test-plans/2026-12-18.md` §1 (PR #1032 `768a0ea4b`, PR #1975 `f048f7f91`)  
**Outcome:** Passed with one scoped bug fixed and regression-tested (`pkg/ui/auth_whoami.go`, `pkg/ui/oauth_test.go`).

## Environment

- **Repository:** `ai-on-gke/grain`, branch `grain-qa-stage/17034`, base `574e65b8c` (`origin/main`).
- **Build:** `ui-ng` built with `npm ci && npm run build` into `pkg/ui/static-next`, then `CGO_ENABLED=0 go build ./cmd/grain` (rebuilt and re-verified after applying the fix).
- **Mock OIDC provider:** standalone Go HTTP server on `http://127.0.0.1:18080` serving:
  - `GET /jwks` (2048-bit RSA public key, `alg: RS256`, `kid: mock-oidc-key-1`)
  - `GET /authorize` (verifies `client_id`, `redirect_uri`, `code_challenge_method=S256`, issues auth code and redirects with `code` + `state`)
  - `POST /token` (verifies PKCE S256 `code_verifier`, supports `authorization_code` and `refresh_token` grants, issues RS256-signed ID tokens with configurable `email`, `hd`, `aud`, `exp`, `iss`, and `email_verified`)
- **Daemon:** real `grain daemon` against a fresh SQLite data directory (`-db-driver sqlite -ui-addr 127.0.0.1:14242 -disable-native-sandboxes -disable-self-upgrade -sandbox-port-base 0`) with:
  - `GRAIN_REQUIRE_OAUTH=true`
  - `GRAIN_OAUTH_CLIENT_ID=mock-web-client.apps.googleusercontent.com`
  - `GRAIN_OAUTH_CLIENT_SECRET=mock-web-secret`
  - `GRAIN_OAUTH_CLI_CLIENT_ID=mock-cli-client.apps.googleusercontent.com`
  - `GRAIN_OAUTH_CLI_CLIENT_SECRET=mock-cli-secret`
  - `GRAIN_OAUTH_ISSUER=http://127.0.0.1:18080`
  - `GRAIN_OAUTH_KEYS_URL=http://127.0.0.1:18080/jwks`
  - `GRAIN_OAUTH_AUTH_URL=http://127.0.0.1:18080/authorize`
  - `GRAIN_OAUTH_TOKEN_URL=http://127.0.0.1:18080/token`
  - `GRAIN_OAUTH_HOSTED_DOMAINS=example.com`
  - `GRAIN_ALLOWED_PRINCIPALS` configuring:
    - `user:admin@example.com=admin`
    - `user:maintainer@example.com=maintainer`
    - `user:dev-a@example.com=developer@owner/repo-a`
    - `user:viewer@example.com=viewer`
    - `serviceAccount:ci-bot@my-proj.iam.gserviceaccount.com=developer@owner/repo-a`
- **Browser:** Playwright headless Chromium (`@playwright/test` from `ui-ng/node_modules`, `PLAYWRIGHT_BROWSERS_PATH=/var/cache/playwright`) sending `X-Forwarded-For: 203.0.113.10` to exercise network/forwarded OAuth enforcement.

## Walkthrough Results

### 1. Browser OAuth Login & Session Persistence (Playwright against `/next/`)

| Check | Result | Notes |
| --- | --- | --- |
| Unauthenticated forwarded `GET /next/` | PASS | Returned `401 Unauthorized` with the "Sign in with Google" page linking to `/api/auth/oauth/login?next=%2Fnext%2F`. |
| Redirect through `/api/auth/oauth/login` -> mock OIDC `/authorize` -> `/api/auth/oauth/callback` | PASS | Exchanged PKCE auth code at `/token`, verified RS256 ID token against `/jwks`, redirected to `/next/inbox`, rendered Angular `<g-root>`. |
| Session & state cookies | PASS | `grain_oauth_session` set with `HttpOnly=true`, `SameSite=Lax`, `Path=/`; `grain_oauth_state` cleared after callback. `GET /api/auth/user` returned `authenticated: true`, `user: "admin@example.com"`, `authMethod: "oauth"`, `roles: ["admin"]`, `scopes: ["*"]`. |
| Daemon restart without `GRAIN_OAUTH_SESSION_KEY` (derived key) | PASS | Browser session survived full daemon restart (`GET /next/` returned `200`, `GET /api/auth/user` remained `admin@example.com`). Note: when `GRAIN_OAUTH_SESSION_KEY` is unset, `oauthSessionKeyFor` derives from `GRAIN_OAUTH_CLIENT_SECRET` first and falls back to `<data-dir>/local-api-token` when no client secret is set. |
| Daemon restart with explicit `GRAIN_OAUTH_SESSION_KEY` | PASS | Switching to an explicit key invalidated the previously derived cookie (`401`); re-signing in produced a cookie that survived a subsequent daemon restart with the same key (`200`). |
| Tampered session cookie | PASS | Modifying `grain_oauth_session` caused immediate `401` rejection on `/next/`. |
| `POST /api/auth/logout` | PASS | Returned `200 {"loggedOut":true}`, cleared `grain_oauth_session`, and subsequent reload of `/next/` returned `401`. |
| Failure modes: wrong `hd` domain & unlisted principal | PASS | `outsider@other.org` (`hd: other.org`) rejected with `401` (`OAuth hosted domain "other.org" is not in allowed domains (example.com)`); `unlisted@example.com` rejected with `403` ("Not allowed on this grain"). |
| Browser RBAC check across roles in `/next/` | PASS | Signed in via Playwright as `viewer@example.com`, `dev-a@example.com`, and `maintainer@example.com`: `/next/inbox` loaded for all three; `GET /api/settings` returned `200` for `viewer`/`maintainer` and `403` for `dev-a`. |

### 2. CLI PKCE Flow (`grain oauth-login` / `grain oauth-logout`)

| Check | Result | Notes |
| --- | --- | --- |
| Discovery via `GET /api/auth/oauth/cli-config` | PASS | Ran `grain oauth-login -no-browser -server http://127.0.0.1:14242` with all `GRAIN_OAUTH_*` env vars unset in the CLI process; discovered `cliClientId`, `cliClientSecret`, `authUrl`, `tokenUrl`, and `hostedDomains: ["example.com"]`. |
| Loopback PKCE callback & credential storage | PASS | Completed callback against the ephemeral `127.0.0.1:<port>/callback` listener; printed `Logged in to http://127.0.0.1:14242 as admin@example.com (roles: admin).` and saved mode `0600` credentials to `$GRAIN_OAUTH_CREDENTIALS_FILE`. |
| Bearer ID token auth (`grain whoami`, `grain list`) | PASS (bug found & fixed) | `grain whoami` authenticated as `human:admin@example.com` and `grain list` succeeded. However, `grain whoami -json` exposed Bug #1 below (`acceptedAuth` omitted `"oauth"`). |
| Automatic ID token refresh on expiry | PASS | Logged in with a 1s-lived ID token, waited 2s, ran `grain whoami`: CLI automatically called `POST /token` with `grant_type=refresh_token` and succeeded. |
| `grain oauth-logout` | PASS | Cleared stored credentials (`{"servers":{}}`); subsequent `grain list` failed authentication as expected. |

### 3. RBAC Allowlist Enforcement

| Principal | Check | Result | Notes |
| --- | --- | --- | --- |
| `viewer@example.com` (`viewer`) | `GET /api/tasks`, `/api/logs`, `/api/ci/runs` | PASS (`200`) | Read-only scopes enforced. |
| `viewer@example.com` (`viewer`) | `POST /api/tasks`, `PUT /api/settings`, `POST /api/tasks/2/approve` | PASS (`403`) | Missing `tasks:write`, `settings:write`, `tasks:admin`. |
| `dev-a@example.com` (`developer@owner/repo-a`) | `POST /api/tasks/2/comments` (in `owner/repo-a`), `POST /api/tasks` (in `owner/repo-a`) | PASS | Comment on `owner/repo-a` task succeeded (`200`); `POST /api/tasks` in `owner/repo-a` passed RBAC (reached GitHub credential reachability check with `400`, not `403`). Note: `developer` holds `tasks:write` rather than `tasks:admin`, so `POST /api/tasks/{id}/approve` returns `403` for `developer` and `200` for `maintainer`/`admin`. |
| `dev-a@example.com` (`developer@owner/repo-a`) | `POST /api/tasks` in `owner/repo-b`, `noRepo: true`, `GET/PUT /api/settings` | PASS (`403`) | Repo-scoped refusal (`holds tasks:write, but not on repository owner/repo-b`) and missing `settings:read`/`settings:write`. |
| `maintainer@example.com` (`maintainer`) | `POST /api/tasks/2/approve`, `POST /api/tasks` (`noRepo: true`), `GET /api/settings` | PASS (`200`/`201`) | Full repo/task admin and settings read. |
| `maintainer@example.com` (`maintainer`) | `GET /api/access/principals`, `GET /api/secrets` | PASS (`403`) | Restricted to `admin`. |
| `admin@example.com` (`admin`) | `GET /api/settings`, `/api/access/principals`, `/api/secrets`, `POST /api/tasks` (`noRepo: true`) | PASS (`200`/`201`) | Full unrestricted access (`scopes: ["*"]`). |
| `serviceAccount:ci-bot@my-proj.iam.gserviceaccount.com` (`developer@owner/repo-a`, no `hd`) | `GET /api/auth/user`, `POST /api/tasks` (`owner/repo-a`), `POST /api/tasks` (`owner/repo-b`) | PASS (`200` / `201` / `403`) | Exempt from `GRAIN_OAUTH_HOSTED_DOMAINS`; repo-scoped RBAC enforced. Exposed Bug #1 on `GET /api/auth/whoami` (fixed). |
| Token/domain rejections | Mismatched `hd` (`other.org`), unlisted service account, expired token, wrong `aud`, `email_verified=false` | PASS | Rejected with `401` (token/domain validation) or `403` (unlisted principal). Note: when `hd` is omitted on a human token, `checkOAuthHostedDomain` falls back to the verified email's domain, so `admin@example.com` without `hd` is accepted while `user@other.org` without `hd` is rejected. |

### 4. Access-Code Lockout & Loopback Break-Glass (`GRAIN_REQUIRE_OAUTH=true`)

| Check | Result | Notes |
| --- | --- | --- |
| Forwarded (`X-Forwarded-For: 203.0.113.10`) `Authorization: Bearer <access-code>` on `GET /api/tasks` | PASS (`401`) | Rejected with OAuth-required error message. |
| Forwarded `POST /api/auth/access-code` with valid access code | PASS (`403`) | Rejected with OAuth-required error message. |
| Unforwarded loopback (`127.0.0.1`) `Authorization: Bearer <access-code>` on `GET /api/tasks` | PASS (`200`) | Break-glass preserved. |
| Unforwarded loopback `Authorization: Bearer <local-api-token>` on `GET /api/tasks` | PASS (`200`) | Break-glass preserved. |
| Unforwarded loopback `POST /api/auth/access-code` | PASS (`303`) | Redirected to `/next/` and set `grain_access` cookie. |

## Bug Found & Fixed

### Bug #1: `GET /api/auth/whoami` omitted `"oauth"` from `acceptedAuth` and reported `authenticated: false` for OAuth service accounts

- **Reproduction:**
  1. Start `grain daemon` with `GRAIN_REQUIRE_OAUTH=true`, OAuth client IDs configured, and `GRAIN_ALLOWED_PRINCIPALS` containing `serviceAccount:ci-bot@my-proj.iam.gserviceaccount.com=developer@owner/repo-a`.
  2. Send an unauthenticated forwarded request `GET /api/auth/whoami` (`X-Forwarded-For: 203.0.113.10`): before the fix, the response returned `"acceptedAuth": []` (empty), causing `grain whoami` to print `not signed in to <url> (it accepts ): run grain login <url>`.
  3. Send an authenticated `GET /api/auth/whoami` with a valid RS256 OIDC Bearer token for `ci-bot@my-proj.iam.gserviceaccount.com`: before the fix, `handleAuthWhoami` only matched `p.Kind == model.PrincipalHuman`, so it returned `{"acceptedAuth":[],"authenticated":false}` even though the caller was authenticated and authorized on `GET /api/auth/user` and `POST /api/tasks`.
- **Fix (`pkg/ui/auth_whoami.go`):**
  - Append `"oauth"` to `resp.AcceptedAuth` whenever `len(oauthAudiencesFor(r.Context())) > 0`.
  - Accept both `model.PrincipalHuman` and `model.PrincipalService` in `handleAuthWhoami`, formatting `resp.Principal` as `string(p.Kind) + ":" + p.ID` (`human:<email>` or `service:<email>`).
- **Regression test (`pkg/ui/oauth_test.go`):**
  - Added `TestOAuthAuthWhoamiAcceptedAuthAndServiceAccount` covering unauthenticated forwarded requests under `RequireOAuth`, authenticated human OAuth Bearer callers, and authenticated allowlisted `serviceAccount:` OAuth Bearer callers.
- **Verification:**
  - `go test -v ./pkg/ui -run 'TestOAuth|TestWhoami|TestValidateAllowedPrincipals'` — PASS
  - `go test -v ./pkg/cli -run TestCLIOAuth` — PASS
  - `go test ./tests/security -run TestRouteAuthorizationMatrix` — PASS
  - Rebuilt `grain` binary and re-verified `GET /api/auth/whoami` live against the running daemon for unauthenticated forwarded, human Bearer, and serviceAccount Bearer requests — all returned `"acceptedAuth": ["oauth"]` and accurate `authenticated`/`principal` values.
