# 2026-12-18 Walkthrough: Actions Container Jobs Package-Cache CA Trust and Guest Node Runtime

Task 17036 executes **§3 Grain CI Actions Container Jobs: Package-Cache CA Trust and Guest Node Runtime** from [docs/test-plans/2026-12-18.md](../test-plans/2026-12-18.md) covering PR #1968 (`da39455eb`, commit `374a63798`) and PR #1991 (`5000d8128`, commits `0517c378d`, `7fd822330`).

Every scenario ran end to end through `pkg/workflows` (`Parse` + `PlanRun`), `pkg/grit/actions` (`ActScriptForContainer`), a patched `act` binary built from `github.com/nektos/act@v0.2.98` with `Granulefile.act-container-node.patch`, and a real Docker daemon executing `debian:bookworm-slim` and `node:20-slim` containers.

**Result: no new defects.** Every positive check, negative control, and unit test passed on `574e65b8c`. The change this run lands is this report.

## 1. Environment and Commit Tested

| Item | Value |
| --- | --- |
| Commit | `574e65b8c` (`main`, 2026-12-18; includes PR #1968 `da39455eb` and PR #1991 `5000d8128`) |
| Toolchain | Go `1.26.12` (`linux/amd64`), guest Node `v24.22.2` (`/usr/local/bin/node`), Docker Engine `29.10.2` |
| Patched `act` | Built from `github.com/nektos/act@v0.2.98` + `Granulefile.act-container-node.patch` (`act version 0.2.98-patched`); `TestFallbackNodeTool` passed; `act --help` advertises `--container-node` |
| Preinstalled `act` | `/usr/local/bin/act` (`0.2.99`, unpatched; used as the negative-control baseline and backward-compatibility check) |
| Container images | `debian:bookworm-slim` (`sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e`, no `node`, no `curl`), `node:20-slim` (`sha256:2cf067cfed83d5ea958367df9f966191a942351a2df77d6f0193e162b5febfc0`, `/usr/local/bin/node` `v20.20.2`) |
| Local HTTPS endpoint | Python `http.server` + TLS on `127.0.0.1:18443`, signed by a generated test root CA (`CN=Grain Walkthrough Test Root CA`) temporarily added to `/usr/local/share/ca-certificates/grain-ca.crt` and `/etc/ssl/certs/ca-certificates.crt` (restored after the test) |
| Live package-cache endpoint | `https://deb.debian.org/debian/dists/bookworm/Release`, intercepted by the sandbox's active Grain package cache (`subject=O=Grain, CN=deb.debian.org`, `issuer=O=Grain, CN=Grain Internal Root CA`) |

All scratch artifacts (patched `act` build, test CA, local HTTPS server, temporary git repository, and Go planner driver) stayed under `/tmp` outside the repository, and the guest's CA store was restored cleanly via `update-ca-certificates --fresh` before running the live `deb.debian.org` check.

## 2. Planning and Script Generation (`pkg/workflows` + `pkg/grit/actions`)

A temporary git repository was created with a local `node20` JavaScript action (`.github/actions/hello-js/action.yml` + `index.js` printing `process.execPath`, `process.version`, all four CA env vars, and performing an `https.get` against `https://127.0.0.1:18443/pkg`) and workflows for Jobs A, B, and C. Planning via `workflows.Parse` and `workflows.PlanRun` produced:

| Job | Container | Planned `ContainerCAEnv` | Planned `ContainerNode` | Script / Fingerprint Check |
| --- | --- | --- | --- | --- |
| `job-a-slim` | `debian:bookworm-slim` | `[SSL_CERT_FILE REQUESTS_CA_BUNDLE CURL_CA_BUNDLE NODE_EXTRA_CA_CERTS]` | `true` | Generated script copies trust store + guest Node to `act-toolcache` and passes all 4 `--env` flags + `--container-node` |
| `job-b-node` | `node:20-slim` (workflow `env: SSL_CERT_FILE: /custom/ca.pem`) | `[REQUESTS_CA_BUNDLE CURL_CA_BUNDLE NODE_EXTRA_CA_CERTS]` | `true` | `SSL_CERT_FILE` omitted from Grain `--env` flags; remaining 3 CA vars and `--container-node` passed |
| `job-c-host` | *(none)* | `[]` | `false` | Byte-identical to `actions.ActScript(".github/workflows/walkthrough-slim.yml", "job-c-host", "push")`; marshaled job JSON contains neither `ContainerCAEnv` nor `ContainerNode` |

## 3. End-to-End Execution Results

### 3.1 Job A — `container: debian:bookworm-slim` (Local Test CA + Guest Node)
Executed the generated script with patched `act` (`PATH="/tmp/act-build:$PATH"`):

- **JS action (`uses: ./.github/actions/hello-js`, `using: node20`):**
  - `act` probed `node` in `debian:bookworm-slim` during `Set up job` (not found), and automatically fell back to `--container-node`:
    `docker exec cmd=[/opt/hostedtoolcache/.grain-node/bin/node /tmp/walkthrough-repo/.github/actions/hello-js/index.js]`
  - Output:
    - `JS_ACTION_EXEC_PATH=/opt/hostedtoolcache/.grain-node/bin/node`
    - `JS_ACTION_NODE_VERSION=v24.22.2`
    - `JS_ACTION_SSL_CERT_FILE=/opt/hostedtoolcache/.grain-ca/ca-certificates.crt`
    - `JS_ACTION_CURL_CA_BUNDLE=/opt/hostedtoolcache/.grain-ca/ca-certificates.crt`
    - `JS_ACTION_REQUESTS_CA_BUNDLE=/opt/hostedtoolcache/.grain-ca/ca-certificates.crt`
    - `JS_ACTION_NODE_EXTRA_CA_CERTS=/opt/hostedtoolcache/.grain-ca/grain-ca.crt`
    - `JS_ACTION_HTTPS_STATUS=200` / `JS_ACTION_HTTPS_BODY=ok-from-grain-test-pkgcache` (confirming `NODE_EXTRA_CA_CERTS` trusted the test root CA inside the JS action).
  - Step succeeded (exit 0).
- **CA trust and `curl` step:**
  - Verified `/opt/hostedtoolcache/.grain-ca/ca-certificates.crt` (`0644`), `/opt/hostedtoolcache/.grain-ca/grain-ca.crt` (`0644`), and `/opt/hostedtoolcache/.grain-node/bin/node` (`0755`, 126,881,248 bytes) inside the container (and verified `/opt/hostedtoolcache/.grain-ca/*` on the guest itself for host-fallback safety).
  - Installed `curl` and `ca-certificates` via `apt-get`, then ran `curl -fsS https://127.0.0.1:18443/pkg`: returned `ok-from-grain-test-pkgcache` (exit 0).
  - Negative control inside the same container (`env -u CURL_CA_BUNDLE -u SSL_CERT_FILE curl -fsS https://127.0.0.1:18443/pkg`): failed with `curl: (60) SSL certificate problem: unable to get local issuer certificate` (`NEGATIVE_CONTROL_CURL_EXIT=60`).
- **PATH isolation step (`command -v node`):**
  - Exited `127` (`COMMAND_V_NODE_EXIT=127`), confirming the container's `PATH` was not polluted by `/opt/hostedtoolcache/.grain-node/bin`.
- **Verdict:** `Job succeeded`.

### 3.2 Job B — `container: node:20-slim` (Image Node Preservation + Workflow `env:` Precedence)
Executed the generated script with patched `act` against a workflow setting `env: SSL_CERT_FILE: /custom/ca.pem`:

- **JS action (`uses: ./.github/actions/hello-js`):**
  - `act` resolved the image's own Node: `docker exec cmd=[/usr/local/bin/node /tmp/walkthrough-repo/.github/actions/hello-js/index.js]`.
  - Output:
    - `JS_ACTION_EXEC_PATH=/usr/local/bin/node`
    - `JS_ACTION_NODE_VERSION=v20.20.2` (image Node, not guest `v24.22.2`)
    - `JS_ACTION_SSL_CERT_FILE=/custom/ca.pem` (workflow-authored value preserved)
    - `JS_ACTION_CURL_CA_BUNDLE=/opt/hostedtoolcache/.grain-ca/ca-certificates.crt`
    - `JS_ACTION_REQUESTS_CA_BUNDLE=/opt/hostedtoolcache/.grain-ca/ca-certificates.crt`
    - `JS_ACTION_NODE_EXTRA_CA_CERTS=/opt/hostedtoolcache/.grain-ca/grain-ca.crt`
    - `JS_ACTION_HTTPS_STATUS=200` / `JS_ACTION_HTTPS_BODY=ok-from-grain-test-pkgcache`
- **Shell step (`command -v node && node -v` + env assertions):**
  - `STEP_WHICH_NODE=/usr/local/bin/node`, `STEP_NODE_VERSION=v20.20.2`, `STEP_SSL_CERT_FILE=/custom/ca.pem`.
  - Remaining three CA env vars pointed to `/opt/hostedtoolcache/.grain-ca/...`.
- **Verdict:** `Job succeeded`.

### 3.3 Job C — Host Job (No `container:`)
Executed the generated script with patched `act`:

- `HOST_JOB_OK=1`; all four CA env vars (`SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`) were unset/empty.
- Script matched `actions.ActScript` byte-for-byte with no `act-toolcache` setup and no `--container-node` flag.
- **Verdict:** `Job succeeded`.

### 3.4 Negative Control — Job A with Unpatched `act` (`0.2.99`)
Re-ran `job-a-slim.sh` with `PATH="/usr/local/bin:/usr/bin:/bin"` (unpatched `act 0.2.99` without `--container-node`):

- `containerNodeScript()` detected that `act --help` did not advertise `--container-node` and omitted the flag (no `unknown flag` error).
- `act` invoked `docker exec cmd=[node /tmp/walkthrough-repo/.github/actions/hello-js/index.js]`, which failed as expected with:
  `OCI runtime exec failed: exec failed: unable to start container process: exec: "node": executable file not found in $PATH` (`exitcode '127'`).

### 3.5 Live Package-Cache Verification (`https://deb.debian.org/debian/dists/bookworm/Release`)
After restoring the guest's pristine `/usr/local/share/ca-certificates/grain-ca.crt` and `/etc/ssl/certs/ca-certificates.crt`, ran a `container: debian:bookworm-slim` job curling the real `https://deb.debian.org/debian/dists/bookworm/Release` endpoint intercepted by this sandbox's Grain package cache (`issuer=O=Grain, CN=Grain Internal Root CA`):

- With Grain's injected CA env: `curl -fsSI https://deb.debian.org/debian/dists/bookworm/Release` returned `HTTP/2 200`.
- With `env -u CURL_CA_BUNDLE -u SSL_CERT_FILE`: failed with `curl: (60) SSL certificate problem: self-signed certificate in certificate chain` (`REAL_PKGCACHE_NEGATIVE_EXIT=60`).
- **Verdict:** `Job succeeded`.

### 3.6 Idempotent Guest Node Copy Check
Re-ran `job-b-node.sh` 2 seconds after the initial run and compared `stat -c %Y` on `/var/lib/docker/volumes/act-toolcache/_data/.grain-node/bin/node`:

- `NODE_MTIME_BEFORE=1797568738`, `NODE_MTIME_AFTER=1797568738` — `cmp -s` confirmed the ~126 MB Node binary was not rewritten on subsequent jobs.

## 4. Unit Tests Run

- `go test ./pkg/grit/actions ./pkg/workflows ./pkg/ci` — all passed (`pkg/grit/actions` 0.05s, `pkg/workflows` 0.01s, `pkg/ci` 23.0s).
- `go test ./pkg/runner -run TestFallbackNodeTool -v` inside the patched `act@v0.2.98` tree — passed (`no flag`, `job container`, `host`).

## 5. Observations (Non-Defects)

1. **Sandbox image `act` version:** The running sandbox guest still ships unpatched `/usr/local/bin/act` (`0.2.99`, without `--container-node`), so `containerNodeScript()` cleanly fell back to upstream behavior until the patched `act` built from `Granulefile.act-container-node.patch` was placed first on `PATH`. Once a guest image built from `Granulefile` at `>= 5000d8128` rolls out, `--container-node` is active automatically.
2. **Local actions in `container:` jobs under `act`:** Without a preceding `uses: actions/checkout@v4` step (which `act` handles by copying the local repo into the container workspace), a `container:` job cannot read `./.github/actions/...` from the empty container workdir. Adding `uses: actions/checkout@v4` matches real GitHub Actions workflows and worked cleanly.
