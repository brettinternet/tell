---
id: TELL-62
title: Extract shared loopback HTTP webhook router for tell listen
status: done
type: enhancement
priority: medium
labels: [listen]
blocked_by: [TELL-57]
created: 2026-12-05T17:43:46Z
updated: 2026-12-05T18:16:14Z
---

## Context

`internal/listen/github.go` currently binds and owns a dedicated `http.Server` on `listen.http.addr` solely for `POST /github`. When `tell listen` supports additional inbound webhook sources — starting with Pushover remote acknowledgements (TELL-33) — running multiple HTTP sources together (such as `tell listen github pushover` or `tell listen --all`) must share a single loopback listener on `listen.http.addr` and a single external tunnel (for example `cloudflared`) rather than failing with address-in-use or requiring separate ports.

## Scope

- Extract a shared loopback HTTP server/router (e.g. `internal/listen/http.go`) coordinated by `Capture` / `runSources`:
  - Multiple HTTP-backed webhook sources register their path prefix/route handler with the shared router during `prepare()` rather than binding separate `net.Listener`s.
  - The shared server binds `listen.http.addr` once during `prepare()` (before any provider connects) and only when at least one HTTP webhook source is selected. Inspection (`tell listen`) and Slack-only runs (`tell listen slack`) still never bind any socket.
  - Preserve every existing HTTP hardening invariant from `internal/listen/github.go`: loopback-only literal IP + port validation, `headerLimitListener` / 16 KiB `MaxHeaderBytes`, `DisableGeneralOptionsHandler`, bounded concurrent body readers (`16`), 5 s read/header/write timeouts, `SetKeepAlivesEnabled(false)`, discarded `ErrorLog`, body-free responses, 404 for unknown paths, 405 for unsupported methods, and clean graceful shutdown on context cancellation or sibling source failure.
  - Refactor `internal/listen/github.go` to mount `/github` on this shared router with zero behavior change to GitHub webhook verification, status codes, deduplication, or diagnostic receipts.
- Add unit tests proving two HTTP webhook handlers registered on the shared loopback router serve distinct paths on one bound `listen.http.addr`, share shutdown cleanly, reject unregistered paths with 404, and release the listener if a sibling source fails `prepare()`.

## Non-goals

Implementing Pushover callbacks (TELL-33), adding TLS/proxy header trust, changing GitHub webhook behavior, or adding generic user-defined HTTP endpoints.

## Dependencies

TELL-57 (consolidate listener runner and prepare cleanup first). Blocks TELL-33.

## Modified-file boundaries

internal/listen/http.go (new), internal/listen/github.go, internal/listen/capture.go, internal/listen/github_test.go, internal/listen/capture_test.go, internal/listen/http_test.go (new).

## Verification

Unit tests in `internal/listen` covering multi-route loopback HTTP sharing, 404/405 handling, header/reader bounds, clean shutdown, and non-binding for Slack-only runs; run `go test -race ./internal/listen ./internal/cli` and `task ci`.

## Acceptance criteria

- [x] Shared loopback HTTP router in internal/listen binds listen.http.addr once per Capture run only when at least one HTTP webhook source is selected; Slack-only and bare inspection runs never bind
  Evidence: Added internal/listen/http.go (httpRouter) coordinated by runSources in internal/listen/capture.go; binds listen.http.addr lazily on first mounted HTTP webhook route, leaving Slack-only and inspection runs unbound. Verified by go test -race ./internal/listen ./internal/cli.
- [x] GitHub webhook source mounts /github on the shared router while preserving all existing status codes (200/202/204/400/401/403/404/405/413/415/431/503), timeouts, 16 KiB header limit, 16-reader limit, body-free responses, and shutdown behavior
  Evidence: Refactored internal/listen/github.go to mount /github on httpRouter while preserving all HTTP hardening invariants, status codes, timeouts, 16 KiB header limit, 16-reader limit, body-free responses, and shutdown behavior. Verified by internal/listen/github_test.go and internal/cli/github_test.go.
- [x] A test registers two webhook routes on the shared router and verifies concurrent dispatch on one listen.http.addr, 404 on unknown paths, clean shutdown, and listener cleanup on prepare failure
  Evidence: Added internal/listen/http_test.go covering two concurrent webhook routes on one listen.http.addr, body-free 404 on unknown/encoded paths, 405 on wrong method, clean shutdown, and listener cleanup on duplicate-path, conflicting-addr, and sibling prepare failure. Passed go test -race ./internal/listen.
- [x] task ci (including race detector) passes
  Evidence: Ran task ci (gofmt, vet, staticcheck, race tests, smoke tests, gitleaks, govulncheck) on rebased commit e37c364; exited 0.

## Summary

Extracted shared loopback HTTP webhook router (internal/listen/http.go) coordinated by runSources (internal/listen/capture.go) and mounted GitHub /github on it (internal/listen/github.go). Added multi-route and cleanup tests in internal/listen/http_test.go. Merged as e37c364 on main; task ci passed.
