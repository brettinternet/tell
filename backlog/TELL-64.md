---
id: TELL-64
title: Eliminate redundant secret scanning, normalization, and JSON serialization in hot paths
status: todo
type: enhancement
priority: medium
labels: [delivery, listen]
blocked_by: [TELL-57]
created: 2026-12-05T17:43:46Z
updated: 2026-12-05T17:43:46Z
---

## Context

Four avoidable allocations and redundant passes sit on Tell's delivery and listener hot paths:

1. **Redundant builder allocations in `scanSecrets`** (`internal/delivery/secrets.go:70-96`):
   Even in the common case where `len(secrets) == 0`, `scanSecrets` runs the replacement loop over Title, Body, and URL, allocating three `strings.Builder` copies.
2. **Double ECMA-48 rune state-machine pass in `PrepareMessage`** (`internal/delivery/prepare.go:25,39`):
   `PrepareMessage` runs full `normalize(..., math.MaxInt)` before secret scanning (stripping ECMA-48 escape/control sequences and replacing invalid UTF-8) and then runs the full `normalize(..., limit)` state machine a second time solely to enforce byte limits (`titleLimit`, `bodyLimit`).
3. **Repeated `PrepareMessage` / Betterleaks regexes on every cascade step** (`internal/delivery/delivery.go:176`):
   Inside a fallback cascade loop, `Notify` runs `PrepareMessage` (including full Betterleaks detection) on every step and scans Tell's own `"Fallback from <label> (<reason>): "` title prefix.
4. **Redundant JSON marshal/unmarshal and per-event template parsing in `internal/listen`**:
   `capture.go` + `executor.go:71` round-trip `Marshal -> Unmarshal -> Marshal` per matched route (re-marshaling `Envelope` inside `SubmitWithWriter` for every matching route), and `internal/listen/actions.go` calls `config.ParseTemplate` on every event even though templates are static validated config.

## Scope

- In `internal/delivery/secrets.go`, early-return `message, 0, ""` when `len(secrets) == 0`.
- In `internal/delivery/prepare.go`, add a direct UTF-8 rune-boundary `truncateUTF8(text string, limit int) string` helper (appending `truncationMarker` identically to `normalize`) and use it on the post-redaction truncation step in `PrepareMessage` and `PrepareSendMessage`. Preserve exact truncation output for ASCII, multi-byte UTF-8, and marker-boundary edge cases.
- In `internal/delivery/delivery.go`, prepare the base `Message` once before entering the cascade loop; on fallback steps (`i > 0 && cfg.Notify.FallbackNotice == "title"`), prepend the fallback notice to the already-prepared title and truncate cleanly to `titleLimit` without re-running secret scanning on the body or Tell's fixed prefix (ensure `Redactions` and `PrepareMessage` failure outcomes/attempts match existing contract).
- In `internal/listen`:
  - Encode admitted event envelope JSON once (or pass the raw admitted JSON bytes alongside `Envelope` into `Executor`) instead of re-marshaling per route submission.
  - Pre-parse route templates once (at config validation/load or `NewExecutor` construction) rather than calling `config.ParseTemplate` on every incoming event.

## Non-goals

Changing secret detection rules, truncation limits, envelope JSON schema, or template syntax.

## Dependencies

TELL-57 (consolidate listener runner first).

## Modified-file boundaries

internal/delivery/secrets.go, internal/delivery/prepare.go, internal/delivery/delivery.go, internal/delivery/prepare_test.go (or existing delivery tests), internal/config/template.go (or route struct if storing parsed templates), internal/listen/capture.go, internal/listen/executor.go, internal/listen/actions.go, internal/listen/actions_test.go.

## Verification

Verify all existing tests for truncation, secret redaction, cascade fallback notices, and listener route templating pass unchanged; add focused unit/regression tests for `truncateUTF8` UTF-8 boundaries and cascade redaction/fallback-title behavior; run `go test -race ./internal/delivery ./internal/listen ./internal/config` and `task ci`.

## Acceptance criteria

- [ ] scanSecrets returns early with zero replacement allocations when len(secrets) == 0
- [ ] PrepareMessage and PrepareSendMessage use a direct UTF-8 rune-boundary truncation helper after secret scanning instead of running the ECMA-48 state machine twice, preserving exact truncationMarker behavior on multi-byte boundaries; covered by tests
- [ ] Cascade Notify runs PrepareMessage once before the step loop and applies fallback_notice title prefixing + titleLimit truncation without re-running secret scanning per step; existing cascade/redaction tests pass
- [ ] Listener action dispatch avoids per-route Envelope re-marshaling and re-parsing static route templates per event; task ci (including race detector) passes
