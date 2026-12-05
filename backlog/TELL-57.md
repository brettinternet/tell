---
id: TELL-57
title: Consolidate listener runner, restore Slack fatal reasons, and add WebSocket keepalive
status: done
type: bug
priority: high
labels: [listen]
created: 2026-12-05T17:42:57Z
updated: 2026-12-05T18:05:34Z
---

## Context

Three closely coupled defects exist across `internal/listen` and `internal/cli/listen.go`:

1. **Duplicate listener runner and lost Slack fatal error reasons**:
   - `internal/listen/slack.go:97-98` (`Slack()` -> `run()`) duplicates the admission/output/diagnostics loop in `internal/listen/capture.go:53` (`runSources`).
   - `slack_test.go` exercises `run()`, while production `tell listen slack` calls `Capture()` -> `runSources()` (`capture.go:182`), which discards Slack's safe fatal error reasons (`invalid_auth`, `missing_scope`, `token_revoked`, `link_disabled`) and always logs generic `outcome=failed reason=source_failed`.
2. **No WebSocket keepalive on Slack Socket Mode**:
   - `internal/listen/slack.go:625` blocks in `conn.Read(ctx)` with no periodic `conn.Ping` or read deadline. After laptop sleep, NAT drop, or Wi-Fi changes, half-open TCP connections can remain wedged silently in `connected` state without reconnecting.
3. **Prepared source cleanup leak & `--events` CLI defects**:
   - In `internal/listen/capture.go:130-137`, if source 1's `prepare()` succeeds (e.g. binds a `net.Listener`) and source 2's `prepare()` fails, `prepared` is set to `nil` without closing source 1's resources, leaking the open listener.
   - `internal/cli/listen.go:90` reads `os.Stdin` instead of `cmd.Reader` for `--events -`, making CLI testing inconsistent with other subcommands.
   - `internal/cli/listen.go:101` wraps every `capture()` error from `--events` in `&listenerFailure{err}` assuming receipts were already printed, which silently turns non-malformed I/O errors (such as passing a directory path to `--events`) into an exit 1 with zero diagnostic output.

## Scope

- Delete the duplicated runner in `internal/listen/slack.go` (`run()`) and make `Slack()` delegate to `runSources` (or keep a tiny test seam into `runSources` with an injected transport so `slack_test.go` exercises the real production runner path).
- Extract the shared bounded output/diagnostics queue helpers into `internal/listen/output.go` so `capture.go` and `slack.go` stay clean and single-purpose.
- Preserve safe, structured source failure reasons (such as Slack's `invalid_auth`, `missing_scope`, `token_revoked`, `link_disabled`) through `runSources` into the diagnostic receipt (`outcome=failed reason=<safe_code>`), falling back to `source_failed` only for unrecognized errors, without ever leaking tokens or raw payloads.
- Add periodic WebSocket ping/keepalive in `internal/listen/slack.go` (`connection()`), e.g. 30s ping interval with 10s ping timeout (configurable via transport/options for fast deterministic tests), closing and reconnecting via the existing backoff loop when pings time out or fail.
- Add an explicit cleanup callback to `sourceSpec.prepare()` (or close prepared sources on failure) so a failed later `prepare()` closes any already-bound listeners immediately.
- In `internal/cli/listen.go`, read `--events -` from `cmd.Reader` (falling back to `os.Stdin` only if nil) and only suppress the generic CLI error message when `errors.Is(err, listen.ErrMalformedInput)` (exporting the sentinel or checking it cleanly), printing a safe error on actual I/O failures (like reading a directory).

## Non-goals

Multi-source HTTP router extraction (separate follow-up task), Pushover webhook support (TELL-33), or changing the Slack envelope format.

## Dependencies

None.

## Modified-file boundaries

internal/listen/capture.go, internal/listen/slack.go, internal/listen/output.go (new), internal/listen/github.go (prepare cleanup hook), internal/listen/slack_test.go, internal/listen/capture_test.go, internal/cli/listen.go, internal/cli/listen_test.go, docs/listening.md (if ping keepalive behavior is documented).

## Verification

Tests verifying: (1) `Capture` with Slack fatal errors (`invalid_auth`, `missing_scope`, `token_revoked`, `link_disabled`) logs those exact safe reasons rather than `source_failed`; (2) a silent/stalled WebSocket peer triggers ping timeout and reconnects; (3) a second source's `prepare()` failure closes the first source's bound listener; (4) `tell listen --dry-run --events -` reads from `cmd.Reader` and passing a directory to `--events` prints a safe error message. Run `go test -race ./internal/listen ./internal/cli` and `task ci`.

## Acceptance criteria

- [x] Duplicate runner in internal/listen/slack.go is removed and Slack() runs through runSources; shared bounded output helpers live in internal/listen/output.go
  Evidence: Removed duplicate run() in internal/listen/slack.go; Slack() delegates through runSlack -> runSources via slackSpec; extracted bounded output helpers into internal/listen/output.go. Verified with go test -race ./internal/listen ./internal/cli (commit 8bc3e84).
- [x] Production Capture/runSources emits Slack's safe fatal reason codes (invalid_auth, missing_scope, token_revoked, link_disabled) instead of generic source_failed; covered by tests
  Evidence: Added structured sourceReason() on setupError and sourceError (link_disabled) with safe ASCII allowlist fallback to source_failed in runSources; TestRunSourcesEmitsSlackFatalReasons passed under go test -race ./internal/listen.
- [x] Slack Socket Mode sends periodic WebSocket pings with a bounded timeout and triggers reconnect when a half-open connection stops responding; covered by a deterministic test with short intervals
  Evidence: Added periodic WebSocket ping keepalive (30s interval, 10s timeout) in internal/listen/slack.go connection() triggering reconnect on ping timeout; TestSlackKeepaliveReconnectsHalfOpenPeer passed deterministically with 20ms intervals under go test -race ./internal/listen.
- [x] If any source's prepare() fails, all previously prepared sources release their listeners/resources immediately; covered by a test
  Evidence: Added preparedSource cleanup callback in internal/listen/capture.go and internal/listen/github.go so prepare() failures immediately close previously bound listeners; TestPrepareFailureReleasesPreviouslyBoundListener passed under go test -race ./internal/listen.
- [x] tell listen --dry-run --events - reads cmd.Reader and non-malformed --events I/O errors (e.g. a directory) print a safe diagnostic instead of exiting silently; task ci passes
  Evidence: Updated internal/cli/listen.go to read --events - from cmd.Reader (fallback os.Stdin) and only wrap listen.ErrMalformedInput in listenerFailure so I/O errors print a safe diagnostic; TestListenDryRunEvents and task ci passed (commit 8bc3e84).

## Summary

Consolidated listener runner onto runSources, extracted bounded output helpers into internal/listen/output.go, preserved safe Slack fatal reason codes, added WebSocket ping keepalive (30s/10s), added prepared-source cleanup on prepare() failure, and fixed --events cmd.Reader and I/O diagnostics. Verified with go test -race ./internal/listen ./internal/cli and task ci; merged commit 8bc3e84 into main and removed worktree tell-57-listener-runner.
