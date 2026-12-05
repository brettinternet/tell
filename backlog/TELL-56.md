---
id: TELL-56
title: Bound stdin reads for tell notify - and tell send -
status: done
type: bug
priority: high
labels: [cli, security]
created: 2026-12-05T17:42:57Z
updated: 2026-12-05T18:00:08Z
---

## Context

`internal/cli/notify.go:80` implements `readMessage(ctx, reader)` using unbounded `io.ReadAll(reader)`, which is shared by both `tell notify -` (`notify.go:40`) and `tell send -` (`internal/cli/send.go:30`).

Every other input boundary in Tell is explicitly capped (config files 1 MiB, listener raw payloads 1 MiB, envelopes 256 KiB, doctor probe output 1 MiB, Pushover responses 64 KiB). Piping a large log file or `/dev/zero` into `tell notify -` or `tell send -` can allocate unbounded memory (OOM) and force ECMA-48 normalization and Betterleaks scanning across hundreds of megabytes before truncation to 16 KiB.

## Scope

- Bound `readMessage` in `internal/cli/notify.go` with `io.LimitReader(reader, maxInputBytes+1)` using a clear explicit constant (1 MiB, matching Tell's other 1 MiB boundaries; document if a different cap is chosen).
- When stdin exceeds the limit, stop reading immediately and return a dedicated sentinel error so `notify` and `send` both return a clean `config` outcome (exit 1, matching existing `input_io` / `empty_message` stdin outcomes) with a safe reason (e.g. `input_too_large`) and clear human-readable message without echoing input content and before running normalization or secret scanning.
- Preserve existing cancellation behavior (blocked stdin honors `ctx.Done()` without leaking or hanging process shutdown) and ensure inputs at exactly the limit still succeed.
- Update `docs/design.md` (and `README.md` if stdin limits are noted) with the stdin cap and failure reason.

## Non-goals

Changing the 16 KiB rendered body truncation limit in `PrepareMessage`, changing CLI argument handling, or streaming partial messages.

## Dependencies

None.

## Modified-file boundaries

internal/cli/notify.go, internal/cli/send.go, internal/cli/cli.go (if humanReason maps the new reason), internal/cli/notify_test.go, internal/cli/send_test.go, docs/design.md.

## Verification

Unit tests passing an oversized reader (>1 MiB, e.g. `io.LimitReader` over an infinite source) to both `tell notify -` and `tell send -` confirm bounded reads, exit code 1, outcome `config`, reason `input_too_large`, no delivery attempted, and no echoed body; exact-limit stdin still succeeds. Run `go test ./internal/cli` and `task ci`.

## Acceptance criteria

- [x] readMessage caps stdin reads (1 MiB via LimitReader) for both tell notify - and tell send - so unbounded streams never OOM or enter message preparation/secret scanning
  Evidence: readMessage caps stdin at maxInputBytes (1<<20) via io.LimitReader(reader, maxInputBytes+1) and returns errInputTooLarge before preparation/secret scanning; verified by TestNotifyStdinLimit/oversized-bounded-read and TestSendStdinLimit/oversized-bounded-read (read exactly 1048577 bytes).
- [x] Oversized stdin returns outcome=config (exit 1) with a documented body-free reason (input_too_large) for both notify and send; exact-limit stdin succeeds; covered by tests in internal/cli
  Evidence: Oversized stdin returns outcome=config (exit 1), reason=input_too_large, body-free message for both notify and send; exact 1 MiB stdin succeeds. Verified by go test -race -v -run 'TestNotifyStdinLimit|TestSendStdinLimit' ./internal/cli (all 6 subtests PASS).
- [x] Blocked stdin still honors context cancellation cleanly; docs/design.md documents the cap and reason; task ci passes
  Evidence: Blocked stdin cancellation preserved; docs/design.md documents 1 MiB cap and input_too_large reason; task ci passed cleanly on commit 234f453.

## Summary

Bounded readMessage stdin reads to 1 MiB via io.LimitReader(reader, maxInputBytes+1) with sentinel errInputTooLarge; notify and send return config/input_too_large (exit 1) without echoing input or entering message preparation/secret scanning; exact 1 MiB stdin succeeds; updated docs/design.md and added tests in internal/cli. Commit 234f453 merged to main; task ci passed.
