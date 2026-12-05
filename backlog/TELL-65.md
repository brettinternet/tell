---
id: TELL-65
title: Polish doctor probes, Shoutrrr partial failures, Linux alert cleanup, config layout, and stale docs
status: done
type: enhancement
priority: low
labels: [delivery, config, listen, docs]
blocked_by: [TELL-57, TELL-58, TELL-59]
created: 2026-12-05T17:43:46Z
updated: 2026-12-05T18:28:45Z
---

## Context

Several accumulated polish and maintainability issues remain across delivery, config, listen, and docs:

1. **`tell doctor` probes unwanted routes (including launching macOS `Messages.app`) and ignores `notify.levels`**:
   - `internal/delivery/doctor.go:58` probes every configured route sequentially, including `checkIMessage` whenever `imessage.to` is set in personal config — which executes AppleScript against `Messages.app` (launching it on macOS) even when the user explicitly ran `tell doctor --via desktop`.
   - Without `--level`, `tell doctor` does not check routes referenced only inside `notify.levels` (e.g. a Pushover or Apprise step configured under `notify.levels.critical`).
   - Independent route probes run sequentially instead of concurrently under the shared timeout.
2. **Shoutrrr reports `failed/provider_failure` on partial multi-URL failure**:
   - `internal/delivery/shoutrrr.go:68-86` tracks only `failed` error, so when 1 of 2 Shoutrrr URLs succeeds and the other fails, Tell reports `failed/provider_failure` instead of `failed/partial` (unlike Apprise's `failed/partial` for exit 4). `docs/design.md:474` should also align.
3. **Linux `alert` leaves orphaned `--expire-time 0` notification on context cancellation**:
   - `internal/delivery/alert.go:75-86` (`notifyAlertLinux`) closes the persistent notification via `org.freedesktop.Notifications.CloseNotification` only when `wait` expires, not when `ctx` is cancelled (e.g. Ctrl+C / SIGINT), leaving a critical banner stuck on screen.
4. **File size / mixed responsibilities**:
   - `internal/config/config.go` is 1,162 LOC carrying project discovery, notify route/step JSON, listen route validation, and loading.
   - `internal/listen/slack.go` is 673 LOC (even after TELL-57 removes the duplicate runner, keep it clean/readable).
5. **Two stale documentation lines**:
   - `docs/design.md:379-380` still lists "notarized distribution" under unsupported click features, contradicting line 307 (TELL-51).
   - `docs/listening.md:290` says "idle connections after 30 s" even though `internal/listen/github.go:86` calls `server.SetKeepAlivesEnabled(false)`.

## Scope

- Update `internal/delivery/doctor.go`:
  - When a specific route or level is explicitly selected via `--via` (one-shot `notify.via` override) or `--level`, avoid gratuitously probing unrelated configured routes that have side effects (specifically do not launch `Messages.app` via `checkIMessage` unless `imessage` is selected/in the checked steps, or when checking all configured routes document/guard it cleanly).
  - Include distinct routes configured in `notify.levels` during default `tell doctor` checks (without duplicating routes already checked).
  - Run independent route readiness probes concurrently while preserving deterministic output ordering (selected steps first, then additional configured routes, then send).
- Update `internal/delivery/shoutrrr.go` to count succeeded vs failed URLs in `sender.SendContext` and return `failed` with reason `partial` when at least one URL succeeded and at least one failed (keeping `provider_failure` when all failed, and `uncertain` when any timed out/cancelled). Update `docs/design.md` Shoutrrr outcome table to match.
- Update `notifyAlertLinux` in `internal/delivery/alert.go` to also invoke `CloseNotification` (using a short detached context, e.g. `min(timeout, 2s)`) when `ctx.Done()` fires before `notify-send` exits, if a notification ID was already printed.
- Split `internal/config/config.go` into focused files inside package `config` (e.g. `notify.go`, `routes.go`, `project.go`) without changing exported APIs or behavior, and tidy `internal/listen/slack.go` if cohesive sub-files improve clarity.
- Fix the stale lines in `docs/design.md:379-380` and `docs/listening.md:290`.

## Non-goals

Changing `tell doctor --json` schema in breaking ways, adding new providers, or altering Tell's exit-code contract.

## Dependencies

TELL-57, TELL-58, TELL-59 (avoids merge conflicts with security and route-bug edits to `config.go` and `slack.go`).

## Modified-file boundaries

internal/delivery/doctor.go, internal/delivery/doctor_test.go (or delivery_test.go), internal/delivery/shoutrrr.go, internal/delivery/shoutrrr_test.go, internal/delivery/alert.go, internal/delivery/alert_test.go, internal/config/config.go (and split files in internal/config/), internal/listen/slack.go (optional cleanup), docs/design.md, docs/listening.md.

## Verification

Unit tests covering: (1) `tell doctor --via desktop` does not invoke `imessage` probe even when `imessage.to` is configured; default `doctor` covers configured `notify.levels` routes in deterministic order; (2) Shoutrrr returns `failed/partial` when one URL succeeds and one fails, `failed/provider_failure` when all fail; (3) Linux alert calls `CloseNotification` on context cancellation; (4) `go test -race ./...` and `task ci` pass.

## Acceptance criteria

- [x] tell doctor --via <other> does not trigger checkIMessage (avoiding launching Messages.app), default doctor checks configured notify.levels routes without duplicates, and independent probes run concurrently with deterministic result order; covered by tests
  Evidence: go test -race -v -run TestDoctor ./internal/delivery/... ./internal/cli/... passed: TestDoctorSkipsIMessageOnExplicitViaOverride, TestDoctorChecksNotifyLevelsWithoutDuplicates, TestDoctorRunsProbesConcurrentlyWithDeterministicOrder
- [x] notifyShoutrrr returns failed/partial when some URLs succeed and others fail (keeping failed/provider_failure when all fail and uncertain on timeout/cancel), and docs/design.md matches; covered by tests
  Evidence: go test -race -v -run TestShoutrrrMultiURLPartialFailure ./internal/cli/... passed (partial_failure -> failed/partial, all_fail -> failed/provider_failure, timeout -> uncertain/timeout); docs/design.md Shoutrrr table updated
- [x] notifyAlertLinux invokes CloseNotification with a bounded detached context when ctx is cancelled after an ID is printed; covered by a test
  Evidence: go test -race -v -run TestNotifyAlertLinuxClosesNotificationOnCancel ./internal/delivery/... passed: gdbus CloseNotification invoked with detached bounded context after ctx cancellation
- [x] internal/config/config.go is split into cohesive files (e.g. notify.go, routes.go, project.go) with no API/behavior regressions, stale lines in docs/design.md and docs/listening.md are fixed, and task ci passes
  Evidence: Split internal/config/config.go into config.go, notify.go, routes.go, project.go; fixed stale lines in docs/design.md and docs/listening.md; task ci and go test -race ./... passed on commit 6bdd4af
