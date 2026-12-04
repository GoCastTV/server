# Chromecast discovery fixes: implementation plan

Spec: inline below
Class: bounded
Repos and branches: /Users/k4/Workspace/go/gotv → feat/chromecast-discovery (base b6116c9)

## Spec

Problem: the discovery review found six issues in commit b6116c9 (alias autofill can
produce a backend-rejected alias, discovery failures are not logged, `!reset` needs a
newer Compose, `.plans/` is untracked, cosmetic churn obscures the diff, and a local
`devices` variable shadows the module-level one).

Goals:

1. **Use this** always fills an alias the backend accepts: at most 48 runes and no
   control characters. If the sanitized name is empty, leave the alias empty.
2. Discovery failures are logged at default `LOG_LEVEL=info` without changing the 503
   response body.
3. Tests cover the `discovery_unavailable` 503 path and the `instanceName` fallback.
4. README documents the Docker Compose v2.24+ requirement for `!reset`.
5. `.plans/` is ignored by git.
6. The branch diff no longer contains cosmetic changes unrelated to discovery.

Non-goals: no changes to the HTTP API contract, pairing storage, mDNS filtering rules,
or the UI layout. No new dependencies.

Acceptance criteria: `gofmt -l .` empty, `go vet ./...` clean, `go test ./...` green,
`node --check` passes, `docker compose config` passes for base and discovery override,
and `git diff main...HEAD` shows only the discovery feature plus these fixes.

## Global Constraints

- Commit convention: conventional commits, lowercase summary, no AI attribution and no
  `Co-Authored-By` trailers.
- Never push. Commit with explicit paths (`git commit -m "..." -- <paths>`), never
  `git add -A`. Never touch `.env`, `data/`, `.plans/`, or `.delivery/`.
- Do not modify files outside the task's `Files:` list.
- Work directly in the main checkout on branch `feat/chromecast-discovery`; do not
  create branches or worktrees.
- Go 1.27.4. JavaScript runs directly in the browser with no build step.
- Behaviour that must stay unchanged: the `/api/discover` JSON shape, the 503 body, the
  discovery filtering (port 6466, private IPv4, 4-label instance names) and the pairing
  flow.
- Write the task report to `.delivery/2026-12-04-chromecast-discovery-fixes/task-<N>-report.md`.

## Review Focus

- `internal/webui/assets/remote.js`: the alias path must match the server contract in
  `internal/remote/devices.go:136` (`normalizeAlias`: 48 runes, `unicode.IsControl`
  rejected). Display and `aria-label` keep the raw discovered name.
- `internal/api/api.go:58-78`: the new log line must not alter the response; 503 body
  stays `discovery_unavailable`.
- `internal/api/api_test.go` and `internal/discovery/discovery_test.go`: no network
  access, deterministic, table-driven where multiple cases exist.
- `internal/identity/*`, `internal/storage/storage_test.go`,
  `internal/remote/client_test.go`: Task 5 must only restore formatting; no semantic
  change is allowed there.

## Task order and parallelism

| Task | Depends on | Repo/files | May run in parallel with |
|---|---|---|---|
| 1 | none | internal/webui/assets/remote.js | none (same checkout) |
| 2 | Task 1 committed | internal/api/api.go, internal/api/api_test.go | none |
| 3 | Task 2 committed | internal/discovery/discovery_test.go | none |
| 4 | Task 3 committed | README.md, .gitignore | none |
| 5 | Task 4 committed | internal/identity/identity.go, identity_test.go, internal/storage/storage_test.go, internal/remote/client_test.go | none |

All tasks run sequentially in the main checkout.

## Tasks

### Task 1: Sanitize the discovered alias and rename the shadowed list
Model: standard   Repo: /Users/k4/Workspace/go/gotv   Files: internal/webui/assets/remote.js
Goal: acceptance criteria 1 and 6 (no shadowing).
Patch: none (implemented directly in the checkout)

Step 1: add the helper after `message()`:

```js
// The backend rejects aliases with control characters; strip them before proposing one.
function deviceAlias(name) {
  return [...name.replace(/\p{Cc}/gu, '')].slice(0, 48).join('').trim();
}
```

Step 2: in `scanDevices()`, rename the local list and use the helper:

```js
    const nearby = await request('discover', undefined, 'GET', controller.signal);
    if (controller.signal.aborted) return;
    if (!nearby.length) {
      message(byId('discovery-status'), 'No nearby Chromecasts found. Enter an IP address below.');
      return;
    }
    for (const device of nearby) {
```

```js
      choose.addEventListener('click', () => {
        ip.value = device.ip;
        byId('pair-alias').value = deviceAlias(device.name);
        ip.focus();
      });
```

Step 3: verify and commit:

```
node --check --input-type=module < internal/webui/assets/remote.js
git commit -m "fix(webui): sanitize discovered alias" -- internal/webui/assets/remote.js
```

Interfaces this task provides to later tasks: none.

### Task 2: Log discovery failures and cover the 503 path
Model: standard   Repo: /Users/k4/Workspace/go/gotv   Files: internal/api/api.go, internal/api/api_test.go
Goal: acceptance criteria 2 and 3 (API side).
Patch: none

Step 1: in `internal/api/api.go`, add `"log/slog"` to the imports (between `errors`
and `net`), then log before failing:

```go
		devices, err := discover(r.Context())
		if err != nil {
			slog.Warn("discovery failed", "error", err)
			writeFailure(w, failure{503, "discovery_unavailable", "Local device discovery is unavailable"})
			return
		}
```

Step 2: in `internal/api/api_test.go`, remove the blank lines that separate the first
`stubRemote` methods (they are not in `main`), add `"errors"` to the imports, and append:

```go
func TestDiscoverUnavailable(t *testing.T) {
	handler := newHandler(stubRemote{}, func(context.Context) ([]discovery.Device, error) {
		return nil, errors.New("discovery failed")
	})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/discover", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status: %d, want 503", response.Code)
	}
	if body := response.Body.String(); !strings.Contains(body, "discovery_unavailable") {
		t.Fatalf("body %q does not contain discovery_unavailable", body)
	}
}
```

Step 3: verify and commit:

```
gofmt -l internal/api
go test ./internal/api
git commit -m "feat(api): log discovery failures" -- internal/api/api.go internal/api/api_test.go
```

Interfaces this task provides to later tasks: none.

### Task 3: Cover the instance name fallback
Model: standard   Repo: /Users/k4/Workspace/go/gotv   Files: internal/discovery/discovery_test.go
Goal: acceptance criterion 3 (discovery side).
Patch: none

Step 1: add `"strings"` to the test imports and append:

```go
func TestInstanceNameFallback(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty name", "", "Chromecast"},
		{"oversized label", strings.Repeat("a", 64), "Chromecast"},
		{"escaped label", `Sal\195\179n._androidtvremote2._tcp.local.`, "Salón"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := instanceName(tt.in); got != tt.want {
				t.Fatalf("instanceName(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
```

Step 2: verify and commit:

```
gofmt -l internal/discovery
go test ./internal/discovery
git commit -m "test(discovery): cover instance name fallback" -- internal/discovery/discovery_test.go
```

Interfaces this task provides to later tasks: none.

### Task 4: Document the Compose requirement and ignore plans
Model: fast   Repo: /Users/k4/Workspace/go/gotv   Files: README.md, .gitignore
Goal: acceptance criteria 4 and 5.
Patch: none

Step 1: in `README.md`, after the `docker compose -f compose.yaml -f compose.discovery.yaml up -d`
code block inside *Discover nearby Chromecasts*, insert:

```
This override requires Docker Compose v2.24 or newer because it uses the `!reset`
tag.
```

Step 2: add `/.plans/` to `.gitignore` (below `/bin/`).

Step 3: verify and commit:

```
git check-ignore -v .plans
git status --short
git commit -m "docs: note compose version and ignore plans" -- README.md .gitignore
```

Interfaces this task provides to later tasks: none.

### Task 5: Drop unrelated formatting churn
Model: fast   Repo: /Users/k4/Workspace/go/gotv   Files: internal/identity/identity.go, internal/identity/identity_test.go, internal/storage/storage_test.go, internal/remote/client_test.go
Goal: acceptance criterion 6.
Patch: none

Step 1: restore the original literals and formatting:

- `internal/identity/identity.go`: `0o700` → `0700`, `0o600` → `0600`.
- `internal/identity/identity_test.go`: `0o700` → `0700`, `0o600` → `0600`.
- `internal/storage/storage_test.go`: three `0o600` → `0600`.
- `internal/remote/client_test.go`: restore the key table to its original form:

```go
		{"up", 19}, {"down", 20}, {"left", 21}, {"right", 22}, {"select", 23},
		{"back", 4}, {"home", 3}, {"power", 26}, {"volume_up", 24}, {"volume_down", 25},
```

Step 2: verify and commit:

```
gofmt -l internal/identity internal/storage internal/remote
go test ./internal/identity ./internal/storage ./internal/remote
git diff main...HEAD -- internal/identity internal/storage internal/remote/client_test.go
git commit -m "chore: drop unrelated formatting churn" -- internal/identity/identity.go internal/identity/identity_test.go internal/storage/storage_test.go internal/remote/client_test.go
```

Expected: the diff for those paths contains no cosmetic hunks.

Interfaces this task provides to later tasks: none.

## Merge and release

1. Full suites: `gofmt -l .`, `go vet ./...`, `go test -race -shuffle=on ./...`,
   `node --check --input-type=module < internal/webui/assets/remote.js`,
   `docker compose config --quiet`, and
   `docker compose -f compose.yaml -f compose.discovery.yaml config --quiet`.
2. Merge order: none yet; work stays on `feat/chromecast-discovery`.
3. Release: no version bump or tag in this delivery.
4. **Owner OK required before:** any push, tag, PR, deploy or merge to `main`.
5. Post-release checks: not applicable.
