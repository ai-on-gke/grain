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
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-on-gke/grain/pkg/daemon"
	"github.com/ai-on-gke/grain/pkg/github"
	"github.com/ai-on-gke/grain/pkg/github/githubsim"
	"github.com/ai-on-gke/grain/pkg/model"
	"github.com/ai-on-gke/grain/pkg/ui"
	"github.com/golang-jwt/jwt/v5"
)

const (
	patWalkOAuthWebClientID = "pat-walk-web.apps.googleusercontent.com"
	patWalkOAuthCLIClientID = "pat-walk-cli.apps.googleusercontent.com"
	patWalkOAuthKeyID       = "pat-walk-rsa-key-1"

	patAlice   = "ghp_alice_pat_1111111111111111111111"
	patBob     = "ghp_bob_pat_222222222222222222222222"
	patCarol   = "ghp_carol_pat_3333333333333333333333"
	patDefault = "ghp_default_pat_00000000000000000000"
)

type recordedGitHubReq struct {
	Kind   string // "git" or "api"
	Method string
	Path   string
	Token  string
}

type mockPerUserGitHubServer struct {
	mu      sync.Mutex
	sim     *githubsim.Sim
	git     http.Handler
	records []recordedGitHubReq
	users   map[string]struct{ Login, Name string }
}

func newMockPerUserGitHubServer(t *testing.T) (*mockPerUserGitHubServer, string) {
	t.Helper()
	root := t.TempDir()
	bare := seedBareRepo(t, root, "acme", "widgets")

	sim := githubsim.New("acme", "widgets", bare, "main")
	sim.PullRequestBase = githubsim.UniquePullRequestBase()

	srv := &mockPerUserGitHubServer{
		sim: sim,
		git: gitHTTPBackend(root),
		users: map[string]struct{ Login, Name string }{
			patAlice:   {Login: "alice-gh", Name: "Alice Example"},
			patBob:     {Login: "bob-gh", Name: "Bob Example"},
			patCarol:   {Login: "carol-gh", Name: "Carol Example"},
			patDefault: {Login: "default-bot", Name: "Default Bot"},
		},
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return srv, ts.URL
}

func extractAuthToken(r *http.Request) string {
	if user, pass, ok := r.BasicAuth(); ok {
		if pass != "" {
			return pass
		}
		if user != "" {
			return user
		}
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	for _, prefix := range []string{"token ", "Bearer ", "bearer "} {
		if strings.HasPrefix(auth, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(auth, prefix))
		}
	}
	return ""
}

func (m *mockPerUserGitHubServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tok := extractAuthToken(r)
	rawPath := r.URL.Path

	// Git HTTP endpoints: /acme/widgets.git/...
	if strings.HasPrefix(rawPath, "/acme/widgets.git") {
		m.mu.Lock()
		m.records = append(m.records, recordedGitHubReq{Kind: "git", Method: r.Method, Path: rawPath, Token: tok})
		_, valid := m.users[tok]
		m.mu.Unlock()
		if !valid {
			w.Header().Set("WWW-Authenticate", `Basic realm="mock-github"`)
			http.Error(w, "unauthorized git request", http.StatusUnauthorized)
			return
		}
		m.git.ServeHTTP(w, r)
		return
	}

	// Normalize /api/v3 prefix (used by GitHub Enterprise / non-github.com hosts)
	apiPath := rawPath
	if apiPath == "/api/graphql" || apiPath == "/api/v3/graphql" {
		apiPath = "/graphql"
	} else if strings.HasPrefix(apiPath, "/api/v3/") {
		apiPath = strings.TrimPrefix(apiPath, "/api/v3")
	}

	m.mu.Lock()
	m.records = append(m.records, recordedGitHubReq{Kind: "api", Method: r.Method, Path: apiPath, Token: tok})
	userInfo, valid := m.users[tok]
	m.mu.Unlock()

	if !valid {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
		return
	}

	// GET /user: return token owner's profile for git-login author resolution.
	if r.Method == http.MethodGet && apiPath == "/user" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"login": userInfo.Login,
			"id":    1001,
			"name":  userInfo.Name,
		})
		return
	}

	// GET /user/repos: used by gitproxy.Reach to determine which repos a PAT can reach.
	if r.Method == http.MethodGet && apiPath == "/user/repos" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"full_name":      "acme/widgets",
				"private":        true,
				"default_branch": "main",
				"permissions":    map[string]bool{"push": true, "pull": true},
			},
		})
		return
	}

	// GET /repos/acme/unreachable: simulate a private repo the PAT cannot access.
	if r.Method == http.MethodGet && apiPath == "/repos/acme/unreachable" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		return
	}

	// Rewrite path for githubsim and serialize access.
	r2 := r.Clone(r.Context())
	r2.URL.Path = apiPath
	r2.URL.RawPath = ""
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sim.Handler().ServeHTTP(w, r2)
}

func (m *mockPerUserGitHubServer) drainRecords() []recordedGitHubReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := append([]recordedGitHubReq(nil), m.records...)
	m.records = nil
	return out
}

func (m *mockPerUserGitHubServer) pullRequestForBranch(branch string) (githubsim.PullRequest, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, pr := range m.sim.PullRequests {
		if pr.Head == branch {
			return pr, true
		}
	}
	return githubsim.PullRequest{}, false
}

func (m *mockPerUserGitHubServer) addReviewComment(prNumber int, user, path string, line int, body string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := 500 + len(m.sim.ReviewComments[prNumber]) + 1
	l := line
	m.sim.ReviewComments[prNumber] = append(m.sim.ReviewComments[prNumber], github.ReviewComment{
		ID:   id,
		User: user,
		Path: path,
		Line: &l,
		Body: body,
	})
	return id
}

func setupWalkOAuthJWKS(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	n := base64.RawURLEncoding.EncodeToString(priv.PublicKey.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.PublicKey.E)).Bytes())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"alg": "RS256",
				"use": "sig",
				"kid": patWalkOAuthKeyID,
				"n":   n,
				"e":   e,
			}},
		})
	}))
	t.Cleanup(srv.Close)
	return priv, srv.URL
}

func signWalkIDToken(t *testing.T, priv *rsa.PrivateKey, email string) string {
	t.Helper()
	verified := true
	claims := ui.OAuthClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    ui.GoogleOIDCIssuer,
			Subject:   "sub-" + email,
			Audience:  jwt.ClaimStrings{patWalkOAuthCLIClientID},
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(30 * time.Minute)),
		},
		Email:         email,
		EmailVerified: &verified,
		HD:            "example.com",
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = patWalkOAuthKeyID
	s, err := tok.SignedString(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func buildWalkthroughBinaries(t *testing.T) (grainBin, sandboxBin string) {
	t.Helper()
	dir := t.TempDir()
	grainBin = filepath.Join(dir, "grain")
	sandboxBin = filepath.Join(dir, "grain-sandbox")
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct{ out, pkg string }{
		{grainBin, "./cmd/grain"},
		{sandboxBin, "./cmd/grain-sandbox"},
	} {
		cmd := exec.Command("go", "build", "-o", target.out, target.pkg)
		cmd.Dir = repoRoot
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go build %s: %v\n%s", target.pkg, err, out)
		}
	}
	return grainBin, sandboxBin
}

func runGrainCLI(t *testing.T, grainBin, serverURL, bearerToken, stdin string, args ...string) string {
	t.Helper()
	fullArgs := []string{"-server", serverURL}
	if bearerToken != "" {
		fullArgs = append(fullArgs, "-token", bearerToken)
	}
	fullArgs = append(fullArgs, args...)
	cmd := exec.Command(grainBin, fullArgs...)
	// Strip host local API token env so the CLI authenticates strictly via bearerToken.
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GRAIN_") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+t.TempDir())
	cmd.Env = env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("grain %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func patWalkthroughAgent(t *testing.T, sandboxDir, sandboxBin string) stubAgent {
	t.Helper()
	agent := newStubAgent(t, 0)
	// When the follow-up run on Alice's PR runs (change.txt already exists and
	// reply_comment_id is seeded), extract the sandbox proxy URL & token from
	// $HOME/.git-credentials and call `grain-sandbox pr reply` so the daemon
	// exercises PullRequestOpener.reviewTool -> github.ForTask -> POST .../replies.
	script := `#!/bin/bash
set -e
echo "run: $*" >> ` + filepath.Join(agent.dir, "starts") + `
creds=$(ls -t $(find ` + sandboxDir + ` -maxdepth 4 -name .git-credentials) 2>/dev/null | head -1)
[ -n "$creds" ] || { echo "no sandbox credential under ` + sandboxDir + `" >&2; exit 1; }
export HOME=$(dirname "$creds")
cd "$HOME/work" || { echo "no checkout at $HOME/work" >&2; exit 1; }
branch=$(git rev-parse --abbrev-ref HEAD)
if [ -f "$HOME/work/change.txt" ] && [ -f ` + filepath.Join(agent.dir, "reply_comment_id") + ` ]; then
  COMMENT_ID=$(cat ` + filepath.Join(agent.dir, "reply_comment_id") + `)
  LINE=$(head -1 "$creds")
  # Format: http://x-access-token:<token>@127.0.0.1:<port>
  TOKEN=$(echo "$LINE" | sed -E 's|^https?://[^:]+:([^@]+)@.*|\1|')
  HOSTPORT=$(echo "$LINE" | sed -E 's|^https?://[^@]+@([^/]+).*|\1|; s/%3[aA]/:/g')
  if [ -n "$COMMENT_ID" ] && [ -n "$TOKEN" ] && [ -n "$HOSTPORT" ]; then
    GRAIN_SANDBOX_PROXY="http://$HOSTPORT" GRAIN_SANDBOX_TOKEN="$TOKEN" \
      ` + sandboxBin + ` pr reply "Addressed review feedback" --comment-id "$COMMENT_ID" >> ` + filepath.Join(agent.dir, "log") + ` 2>&1
    echo "replied:$COMMENT_ID" >> ` + filepath.Join(agent.dir, "replies") + `
  fi
fi
unset GRAIN_SANDBOX_PROXY GRAIN_SANDBOX_TOKEN GRAIN_SERVER GRAIN_LOCAL_API_TOKEN_FILE
date +%s%N >> change.txt
git add change.txt
git -c user.email=agent@example.com -c user.name="Grain Agent" commit -q -m "Agent update on $branch" -m "Automated change for walkthrough." >> ` + filepath.Join(agent.dir, "log") + ` 2>&1
git push -q origin HEAD >> ` + filepath.Join(agent.dir, "log") + ` 2>&1
echo '{"type":"result","result":"done"}'
`
	mustWriteFile(t, filepath.Join(agent.dir, "claude"), script)
	return agent
}

func clientAs(baseURL, bearerToken string) *ui.HTTPClient {
	c := ui.NewHTTPClient(baseURL)
	c.Token = bearerToken
	return c
}

func TestPerUserGitHubPATWalkthrough(t *testing.T) {
	ui.ResetIAPConfig()
	t.Cleanup(ui.ResetIAPConfig)

	priv, jwksURL := setupWalkOAuthJWKS(t)
	tokAlice := signWalkIDToken(t, priv, "alice@example.com")
	tokBob := signWalkIDToken(t, priv, "bob@example.com")
	tokCarol := signWalkIDToken(t, priv, "carol@example.com")

	mockGH, mockGHURL := newMockPerUserGitHubServer(t)
	mockHost := mustHost(t, mockGHURL)
	grainBin, sandboxBin := buildWalkthroughBinaries(t)

	dataDir := t.TempDir()
	sandboxDir := t.TempDir()
	agent := patWalkthroughAgent(t, sandboxDir, sandboxBin)

	cfg := daemon.Config{
		DataDir:              dataDir,
		SandboxDir:           sandboxDir,
		UiAddr:               "127.0.0.1:" + strconv.Itoa(freeLoopbackPort(t)),
		ClaudePath:           filepath.Join(agent.dir, "claude"),
		MaxWorkers:           1,
		PollInterval:         500 * time.Millisecond,
		GithubHost:           mockHost,
		GithubInsecureHTTP:   true,
		HostSandboxes:        true,
		UiOAuthClientID:      patWalkOAuthWebClientID,
		UiOAuthCLIClientID:   patWalkOAuthCLIClientID,
		UiOAuthKeysURL:       jwksURL,
		UiOAuthHostedDomains: "example.com",
		UiAllowedPrincipals: []string{
			"user:alice@example.com=admin",
			"user:bob@example.com=admin",
			"user:carol@example.com=admin",
		},
	}
	seedConnections(t, cfg, nil,
		[]model.AgentBackend{{ID: "claude", Framework: model.AgentFrameworkClaude, Models: []string{"claude-sonnet-5"}}},
		map[string]string{"claude": "sk-ant-oat01-stub"})

	d := startDaemon(t, cfg)
	ctx := context.Background()

	aliceClient := clientAs(d.base, tokAlice)
	bobClient := clientAs(d.base, tokBob)
	carolClient := clientAs(d.base, tokCarol)
	localTokenRaw, err := os.ReadFile(ui.LocalAPITokenPath(dataDir))
	if err != nil {
		t.Fatalf("reading local API token: %v", err)
	}
	localClient := clientAs(d.base, strings.TrimSpace(string(localTokenRaw)))

	// =========================================================================
	// Step 1: Per-user PAT registration & isolation via `grain git-login`
	// =========================================================================
	outAliceLogin := runGrainCLI(t, grainBin, d.base, tokAlice, patAlice+"\n",
		"git-login", "-with-token", "-host", mockHost, "-base-url", mockGHURL, "-user", "alice@example.com")
	t.Logf("grain git-login (alice): %s", strings.TrimSpace(outAliceLogin))
	if !strings.Contains(outAliceLogin, "Alice Example") || !strings.Contains(outAliceLogin, "alice@example.com") {
		t.Fatalf("unexpected alice git-login output: %q", outAliceLogin)
	}

	outBobLogin := runGrainCLI(t, grainBin, d.base, tokAlice, patBob+"\n",
		"git-login", "-with-token", "-host", mockHost, "-base-url", mockGHURL, "-user", "bob@example.com")
	t.Logf("grain git-login (bob): %s", strings.TrimSpace(outBobLogin))
	if !strings.Contains(outBobLogin, "Bob Example") || !strings.Contains(outBobLogin, "bob@example.com") {
		t.Fatalf("unexpected bob git-login output: %q", outBobLogin)
	}

	outDefaultLogin := runGrainCLI(t, grainBin, d.base, tokAlice, patDefault+"\n",
		"git-login", "-with-token", "-host", mockHost, "-base-url", mockGHURL, "-default")
	t.Logf("grain git-login (-default): %s", strings.TrimSpace(outDefaultLogin))
	if strings.Contains(outDefaultLogin, "user:") || strings.Contains(outDefaultLogin, "alice@example.com") {
		t.Fatalf("-default git-login unexpectedly bound to a user: %q", outDefaultLogin)
	}

	outConns := runGrainCLI(t, grainBin, d.base, tokAlice, "", "git-connections")
	t.Logf("grain git-connections:\n%s", outConns)
	if !strings.Contains(outConns, "(user: alice@example.com)") || !strings.Contains(outConns, "(user: bob@example.com)") {
		t.Fatalf("git-connections missing per-user bindings:\n%s", outConns)
	}

	// Remove the -default connection so we exercise per-user-only PATs for the rest of the walkthrough.
	conns, err := aliceClient.ListDeploymentGitConnections(ctx)
	if err != nil {
		t.Fatalf("ListDeploymentGitConnections: %v", err)
	}
	var defaultCred string
	for _, c := range conns {
		if c.User == "" {
			defaultCred = c.Credential
		}
	}
	if defaultCred == "" {
		t.Fatalf("expected a -default connection with empty User; got %+v", conns)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, d.base+"/api/deployment/git-connections/"+defaultCred, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tokAlice)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("DELETE /api/deployment/git-connections/%s: %v", defaultCred, err)
	}
	respBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE /api/deployment/git-connections/%s: status %d: %s", defaultCred, resp.StatusCode, string(respBody))
	}

	// Register acme/widgets as a target repo.
	if _, err := aliceClient.AddTargetRepo(ctx, "acme/widgets"); err != nil {
		t.Fatalf("AddTargetRepo(acme/widgets): %v", err)
	}

	// Drain setup requests before filing Alice's task.
	mockGH.drainRecords()

	// File and run Alice's task.
	aliceTask, err := aliceClient.CreateTask(ctx, ui.CreateTaskRequest{
		Title:       "Alice feature change",
		Description: "Implement Alice's change.",
		Repo:        "acme/widgets",
		Approved:    true,
	})
	if err != nil {
		t.Fatalf("Alice CreateTask: %v", err)
	}
	t.Logf("Filed Alice task #%s (owner=%q creator=%q)", aliceTask.ID, aliceTask.Owner, aliceTask.Creator)

	store := readStore(t, dataDir)
	waitForPR := func(taskID string) (githubsim.PullRequest, string) {
		var branch string
		deadline := time.Now().Add(45 * time.Second)
		for time.Now().Before(deadline) {
			tk, gerr := store.GetTask(ctx, taskID)
			if gerr == nil && tk != nil {
				branch = tk.BranchName()
				if pr, ok := mockGH.pullRequestForBranch(branch); ok {
					return pr, branch
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for PR for task %s (branch %s)", taskID, branch)
		return githubsim.PullRequest{}, ""
	}

	alicePR, aliceBranch := waitForPR(aliceTask.ID)
	aliceReqs := mockGH.drainRecords()
	t.Logf("Alice PR #%d on %s; recorded %d mock GitHub requests", alicePR.Number, aliceBranch, len(aliceReqs))

	var sawAliceGit, sawAlicePRCreate bool
	for _, r := range aliceReqs {
		if r.Token != patAlice {
			t.Errorf("Alice task leaked/used wrong PAT on %s %s %s: got %q, want %q", r.Kind, r.Method, r.Path, r.Token, patAlice)
		}
		if r.Kind == "git" {
			sawAliceGit = true
		}
		if r.Kind == "api" && r.Method == http.MethodPost && r.Path == "/repos/acme/widgets/pulls" {
			sawAlicePRCreate = true
		}
	}
	if !sawAliceGit || !sawAlicePRCreate {
		t.Fatalf("Alice task missing expected calls: git=%v prCreate=%v", sawAliceGit, sawAlicePRCreate)
	}
	if !strings.Contains(alicePR.Body, "Signed by Alice Example (via Grain)") {
		t.Errorf("Alice PR body missing author signature:\n%s", alicePR.Body)
	}

	// File and run Bob's task.
	bobTask, err := bobClient.CreateTask(ctx, ui.CreateTaskRequest{
		Title:       "Bob feature change",
		Description: "Implement Bob's change.",
		Repo:        "acme/widgets",
		Approved:    true,
	})
	if err != nil {
		t.Fatalf("Bob CreateTask: %v", err)
	}
	bobPR, bobBranch := waitForPR(bobTask.ID)
	bobReqs := mockGH.drainRecords()
	t.Logf("Bob PR #%d on %s; recorded %d mock GitHub requests", bobPR.Number, bobBranch, len(bobReqs))

	var sawBobGit, sawBobPRCreate bool
	for _, r := range bobReqs {
		// Background PR sync for Alice's already-open PR may poll with Alice's PAT;
		// ensure git ops and PR creation for Bob use ONLY Bob's PAT.
		if r.Kind == "git" {
			if r.Token != patBob {
				t.Errorf("Bob git request %s %s used %q, want Bob's PAT", r.Method, r.Path, r.Token)
			}
			sawBobGit = true
		}
		if r.Kind == "api" && r.Method == http.MethodPost && r.Path == "/repos/acme/widgets/pulls" {
			if r.Token != patBob {
				t.Errorf("Bob PR creation used %q, want Bob's PAT", r.Token)
			}
			sawBobPRCreate = true
		}
	}
	if !sawBobGit || !sawBobPRCreate {
		t.Fatalf("Bob task missing expected calls: git=%v prCreate=%v", sawBobGit, sawBobPRCreate)
	}
	if !strings.Contains(bobPR.Body, "Signed by Bob Example (via Grain)") {
		t.Errorf("Bob PR body missing author signature:\n%s", bobPR.Body)
	}

	// =========================================================================
	// Step 3: Pre-filing reachability with per-user-only PATs
	// =========================================================================
	mockGH.drainRecords()
	// Unreachable repo is refused with an actionable error for Alice.
	_, reachErr := aliceClient.CreateTask(ctx, ui.CreateTaskRequest{
		Title:       "Alice unreachable repo",
		Description: "Should be refused by Reach.UserRefusal.",
		Repo:        "acme/unreachable",
		Approved:    false,
	})
	if reachErr == nil {
		t.Errorf("expected refusal when Alice files against acme/unreachable, got nil")
	} else {
		t.Logf("Alice unreachable repo refusal (expected): %v", reachErr)
	}

	// =========================================================================
	// Step 2: Task-author PAT ownership hold & unblock
	// =========================================================================
	reqTrue := true
	if _, err := aliceClient.UpdateDeployment(ctx, ui.UpdateDeploymentRequest{
		RequireUserGitCredential: &reqTrue,
	}); err != nil {
		t.Fatalf("UpdateDeployment(RequireUserGitCredential=true): %v", err)
	}

	// File a task authored by Carol (who has no PAT) and an unassigned task (via local API token).
	mockGH.drainRecords()
	carolTask, err := carolClient.CreateTask(ctx, ui.CreateTaskRequest{
		Title:       "Carol task before PAT",
		Description: "Should be held until Carol registers a PAT.",
		Repo:        "acme/widgets",
		Approved:    true,
	})
	if err != nil {
		t.Fatalf("Carol CreateTask: %v", err)
	}
	carolFilingReqs := mockGH.drainRecords()
	for _, r := range carolFilingReqs {
		if r.Kind == "api" && r.Path == "/repos/acme/widgets" {
			t.Logf("OBSERVATION (Step 3): Carol pre-filing reachability checked %s using token=%q (Alice's PAT fallback via MatchTeamGitConnection)", r.Path, r.Token)
		}
	}

	// Seed a genuinely unassigned task directly in the store (no Owner,
	// Creator, or human Filing actor, as from an automated source) so we
	// exercise the MissingTaskAuthor hold branch.
	unassignedID := "9901"
	unassignedRepo := model.RepoRef{Owner: "acme", Name: "widgets"}
	if err := store.PutTask(ctx, model.Task{
		ID:       unassignedID,
		Intent:   model.IntentImplement,
		Title:    "Unassigned automated task",
		Body:     "Has no human author; must stay held.",
		Target:   &unassignedRepo,
		Binding:  model.BindingDirective,
		Approval: &model.Attribution{Actor: model.Principal{Kind: model.PrincipalHuman, ID: "alice@example.com"}},
	}); err != nil {
		t.Fatalf("PutTask(unassigned): %v", err)
	}
	_ = localClient
	t.Logf("Filed Carol task #%s (owner=%q) and unassigned task #%s (no author)",
		carolTask.ID, carolTask.Owner, unassignedID)

	// Wait for orchestrator ticks to apply userGitCredentialTaskHold to both tasks.
	waitForHold := func(taskID, wantSubstr string) {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			w, werr := store.GrantWaitOf(ctx, taskID)
			if werr == nil && w != nil && w.Capability == model.TeamSetupWaitCapability && strings.Contains(w.Resource, wantSubstr) {
				st, _ := store.State(ctx, taskID)
				if st != model.StateQueued {
					t.Fatalf("held task %s transitioned to %s instead of staying queued", taskID, st)
				}
				t.Logf("Task #%s held as expected: state=%s wait=%q", taskID, st, w.Resource)
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		w, _ := store.GrantWaitOf(ctx, taskID)
		st, _ := store.State(ctx, taskID)
		t.Fatalf("timed out waiting for hold %q on task %s; got state=%v wait=%+v", wantSubstr, taskID, st, w)
	}
	waitForHold(carolTask.ID, "carol@example.com")
	waitForHold(unassignedID, "no attributed author")

	// Register Carol's PAT -> Carol's hold must clear and her task must run & open a PR!
	outCarolLogin := runGrainCLI(t, grainBin, d.base, tokCarol, patCarol+"\n",
		"git-login", "-with-token", "-host", mockHost, "-base-url", mockGHURL, "-user", "carol@example.com")
	t.Logf("grain git-login (carol): %s", strings.TrimSpace(outCarolLogin))

	carolPR, carolBranch := waitForPR(carolTask.ID)
	t.Logf("Carol PR #%d opened on %s after PAT registration", carolPR.Number, carolBranch)
	if !strings.Contains(carolPR.Body, "Signed by Carol Example (via Grain)") {
		t.Errorf("Carol PR body missing author signature:\n%s", carolPR.Body)
	}
	// Verify unassigned task is STILL held and never dispatched.
	unassignedState, err := store.State(ctx, unassignedID)
	if err != nil {
		t.Fatal(err)
	}
	unassignedWait, err := store.GrantWaitOf(ctx, unassignedID)
	if err != nil {
		t.Fatal(err)
	}
	if unassignedState != model.StateQueued || unassignedWait == nil || unassignedWait.Capability != model.TeamSetupWaitCapability {
		t.Errorf("unassigned task should remain held: state=%s wait=%+v", unassignedState, unassignedWait)
	}

	// =========================================================================
	// Step 4: PR review-comment reply PAT attribution on Alice's PR
	// =========================================================================
	commentID := mockGH.addReviewComment(alicePR.Number, "reviewer-ext", "change.txt", 1, "Please add a quick comment here.")
	mustWriteFile(t, filepath.Join(agent.dir, "reply_comment_id"), strconv.Itoa(commentID))
	mockGH.drainRecords()

	// Wait for the orchestrator to detect the review comment on Alice's PR,
	// dispatch a follow-up run, and reply via `grain pr reply`.
	replyPath := fmt.Sprintf("/repos/acme/widgets/pulls/%d/comments/%d/replies", alicePR.Number, commentID)
	deadline := time.Now().Add(45 * time.Second)
	var replyToken string
	for time.Now().Before(deadline) {
		for _, r := range mockGH.drainRecords() {
			if r.Kind == "api" && r.Method == http.MethodPost && r.Path == replyPath {
				replyToken = r.Token
				break
			}
		}
		if replyToken != "" {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if replyToken == "" {
		logBytes, _ := os.ReadFile(filepath.Join(agent.dir, "log"))
		t.Fatalf("timed out waiting for review-comment reply on %s; agent log:\n%s", replyPath, string(logBytes))
	}
	if replyToken != patAlice {
		t.Fatalf("review-comment reply on Alice's PR authenticated with %q, want Alice's PAT %q", replyToken, patAlice)
	}
	t.Logf("Review-comment reply on Alice's PR #%d authenticated with Alice's PAT (%s)", alicePR.Number, replyPath)
}

var _ = bytes.Buffer{}
var _ = io.Discard
