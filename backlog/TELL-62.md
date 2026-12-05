---
id: TELL-62
title: Extract shared loopback HTTP webhook router for tell listen
status: todo
type: enhancement
priority: medium
labels: [listen]
blocked_by: [TELL-57]
created: 2026-12-05T17:43:46Z
updated: 2026-12-05T17:43:46Z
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

- [ ] Shared loopback HTTP router in internal/listen binds listen.http.addr once per Capture run only when at least one HTTP webhook source is selected; Slack-only and bare inspection runs never bind
- [ ] GitHub webhook source mounts /github on the shared router while preserving all existing status codes (200/202/204/400/401/403/404/405/413/415/431/503), timeouts, 16 KiB header limit, 16-reader limit, body-free responses, and shutdown behavior
- [ ] A test registers two webhook routes on the shared router and verifies concurrent dispatch on one listen.http.addr, 404 on unknown paths, clean shutdown, and listener cleanup on prepare failure
- [ ] task ci (including race detector) passes
