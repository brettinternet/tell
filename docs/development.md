# Development

Go 1.27.3, urfave/cli v3, and strict YAML, matching Noon.

```sh
mise trust && mise exec -- task init   # pinned tools, Go modules, Lefthook hooks; starts nothing
```

## Tasks

| Task | Does |
| --- | --- |
| `task cli:build` | build `bin/tell` |
| `task cli:run -- --help` | run from source |
| `task macos:install` | build Tell.app, install it to `~/Applications`, request notification permission |
| `task linux:install` | register the PATH `tell` for GNOME notification clicks under `~/.local/share` |
| `task check` | gofmt, vet, Staticcheck, changelog generation |
| `task test` / `task race` | unit tests, with race detector |
| `task smoke` | test the built binary in an isolated environment |
| `task security` | Gitleaks over history, govulncheck |
| `task ci` | `security`, `check`, `race`, and `smoke` in parallel; CI runs it on Linux and `race`/`smoke` on macOS |
| `task check:staged` | format and re-stage Go, scan the staged snapshot |
| `task changelog` | write CHANGELOG.md from Conventional Commits |
| `task backlog` / `task backlog:next` | ready, unclaimed work |

Before committing: stage only intended files, run `task check:staged`, and use
a Conventional Commit. Never push or tag without instruction; pushing a stable
version tag publishes a release.

## Release packaging

```sh
VERSION=v1.0.0 task cli:package
# reproducible metadata overrides (defaults: HEAD and its commit time)
VERSION=v1.0.0 BUILD_COMMIT="$(git rev-parse HEAD)" BUILD_TIME=2026-10-16T00:00:00Z task cli:package
```

```text
dist/release/v1.0.0/
├── checksums.txt
├── tell-v1.0.0-linux-arm64.tar.gz    # bin/tell
├── tell-v1.0.0-linux-x64.tar.gz
├── tell-v1.0.0-macos-arm64.tar.gz    # bin/tell and universal Tell.app
└── tell-v1.0.0-macos-x64.tar.gz
```

Run from a clean checkout on macOS; Tell.app only builds there. `VERSION` must
be a stable `vX.Y.Z` (no prereleases). The task builds a universal Tell.app
stamped with the version, cross-compiles `tell` with CGO off and `-trimpath`,
verifies checksums and layout, and runs the host binary to check its version
metadata. It does not run the other architectures. Without
`DEVELOPER_ID_IDENTITY`, Tell.app is ad-hoc signed and the `tell` binaries are
left as the Go linker signed them; no credentials are needed.

### Signing and notarization

The release workflow sets `DEVELOPER_ID_IDENTITY` to
`Developer ID Application: Brett Gardiner (4NQM9EVPZ3)`. With it set,
`task cli:package` also requires `NOTARY_KEY_PATH`, `NOTARY_KEY_ID`, and
`NOTARY_ISSUER_ID`, and fails unless:

- Tell.app and both darwin `tell` binaries are signed by that identity with the hardened runtime and a secure timestamp;
- one notary submission of all three is `Accepted` (otherwise it prints the `notarytool log`);
- Tell.app is stapled, `codesign --verify --deep --strict` passes, and `spctl` reports `source=Notarized Developer ID`;
- each binary's notarization ticket is found online (a bare Mach-O cannot be stapled).

The `release` GitHub environment holds the secrets:

| Secret | Value |
| --- | --- |
| `DEVELOPER_ID_P12_BASE64` | base64 Developer ID Application certificate and private key (`.p12`) |
| `DEVELOPER_ID_P12_PASSWORD` | its export password |
| `NOTARY_KEY_P8_BASE64` | base64 App Store Connect API key (`.p8`) |
| `NOTARY_KEY_ID` | that key's ID |
| `NOTARY_ISSUER_ID` | its issuer ID |

`scripts/signing.sh import` puts the certificate in a job keychain with a
random password, adds no trust, confirms the identity with
`security find-identity -v -p codesigning`, and writes the notary key under
`$RUNNER_TEMP` with umask 077; an `always()` step runs `cleanup` to remove both.
The environment's deployment rules must allow `main` (the credential check)
and `v*` tags (releases).

### Releasing

Before tagging, run `task ci`, `task cli:package`, and
`actionlint .github/workflows/release.yaml`, then check the release
credentials without building or submitting anything:

```sh
gh workflow run release.yaml --ref main
gh run watch --exit-status   # pick the release run
```

None publishes. On a version-tag push, the release workflow, on macOS:

1. waits for that commit's `ci.yaml` run to pass;
2. imports the signing credentials, then builds, signs, notarizes, and checks the archives;
3. creates a GitHub Release with git-cliff notes, archives, checksums, and a full `CHANGELOG.md`, never overwriting an existing release;
4. installs latest with mise's GitHub backend on all four platforms, in fresh directories, and checks the version and, on macOS, that `tell doctor --via desktop` finds the bundled Tell.app.

Step 4 runs after publication and cannot roll it back; check its matrix results.
Actions are SHA-pinned and only the publishing job can write contents. The
[Homebrew tap](https://github.com/brettinternet/homebrew-tap) picks up new
releases every six hours and installs Tell.app into the keg beside `bin/tell`.

### Changelog

`cliff.toml` groups Conventional Commits into Added, Fixed, Performance,
Changed, Documentation, and Reverted; stable tags delimit releases. Run
`task changelog` to refresh and commit `CHANGELOG.md`; never hand-edit entries.
Releases regenerate it from history, and each release body holds only its own
changes (`git-cliff --current --strip header`).

## Layout

| Path | Owns |
| --- | --- |
| `cmd/tell` | process boundary, signals, linker-injected build metadata |
| `internal/cli` | urfave commands, flags/env, human and JSON output |
| `internal/config` | strict YAML, sources, precedence, validation; no CLI dependency |
| `internal/delivery` | routes, message preparation, outcomes, subprocesses |
| `internal/listen` | Slack and GitHub sources, admission/dedup, actions, output, recovery |
| `internal/mcp` | MCP stdio tools over the shared config and delivery operations |
| `integration/` | built-binary smoke tests (`smoke` build tag) |
| `scripts/` | development checks, release packaging and signing |
| `backlog/` | the work queue (native `bl`) |

Most providers are plain subprocess adapters (`apprise`, `osascript`,
`notify-send`, `Tell.app`, `herdr`, `hcom`, and `command`), with no plugins or
interface registry. Two notification routes are intentionally in-process:
`pushover` (direct HTTP for emergency receipts and tag cancellation) and
`shoutrrr` (embedded SDK for zero-runtime fan-out; note that upstream
`pkg/router/servicemap.go` statically imports all 30 services including XMPP,
MQTT, and WebSocket without build tags or a selective registry, so those
transitives remain while the `shoutrrr` route is supported); Linux GNOME desktop
delivery also speaks `org.gtk.Notifications` over the session D-Bus. New
in-process third-party provider SDKs are frozen; see the
[route policy](design.md#route-policy) for route-addition criteria. Secret
scanning uses a pure-Go scanner in `internal/delivery/secrets.go` with pinned
upstream Betterleaks rules embedded at `internal/delivery/gitleaks.toml`
(currently `v1.10.1`, named `gitleaks.toml` so Gitleaks' default allowlist
skips rule regexes). To refresh rules, copy upstream `config/betterleaks.toml`
into `internal/delivery/gitleaks.toml`, keep the provenance header, and run
`go test ./internal/delivery` to verify every rule and filter compiles. MCP uses
`github.com/modelcontextprotocol/go-sdk` v1.8.0 over stdio
and must call existing config and delivery operations; do not copy Noon's
scheduler, store, or HTTP layers, or add listener tools to MCP. Slack uses
coder/websocket with an internal fixture seam, never a public API URL option.
Follow the [listener contract](listening.md) for inbound work.

## Testing

Implement first, then test critical behavior: parsing, precedence, trust
boundaries, no-overwrite writes, and subprocess outcomes. Name the real failure
each test prevents. Use public interfaces, real temp files, and local fixture
executables, not network mocks.

Tests never read real user settings or contact real services: set HOME and
XDG_CONFIG_HOME and pass config explicitly.

| Area | Check |
| --- | --- |
| MCP | public protocol with fixture providers; default-deny/opt-in routing, body-free results, stdout/stderr isolation |
| listeners | `go test -race ./internal/listen ./internal/config ./internal/cli ./internal/delivery`: local HTTP/WebSocket auth and acks, malformed input, bounds, recovery, selectors, credential stripping |
| signals | `task smoke` sends real SIGINT/SIGTERM against a rejecting localhost proxy |

Print mode is sensitive export, so fixture diagnostics must never contain
body, token, or ticket sentinels.

## Backlog and worktrees

Use `mise exec -- bl` in the primary checkout. Claim work in one step with
`bl next --claim --start --session SESSION --json`; a status change is not a
claim. A ready task states scope, non-goals, file boundaries, dependencies,
and executable acceptance. Record each criterion's command and result with
`bl ac ID check N --evidence TEXT` before finishing with `bl done ID --session
SESSION`.

Work in the current checkout unless told otherwise. Review `.config/wt.toml`
before creating a Worktrunk worktree; its setup installs tools, modules, and
hooks only.
