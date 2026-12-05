---
id: TELL-55
title: Fix Tell.app click env-var dropping and 2-second kill race
status: todo
type: bug
priority: high
labels: [desktop]
created: 2026-12-05T17:42:57Z
updated: 2026-12-05T17:42:57Z
---

## Context

Two runtime bugs exist in `macos/TellNotifier/main.swift`:

1. **Empty click environment variables are silently dropped** (`macos/TellNotifier/main.swift:99`):
   `entry.split(separator: "=", maxSplits: 1)` defaults to `omittingEmptySubsequences: true`. When Tell passes empty values such as `"TELL_URL="`, `"TELL_ORIGIN_APP="`, or `"TELL_ORIGIN_HERDR_WORKSPACE="`, `split` returns a 1-element slice (`["TELL_URL"]`) instead of 2 elements, so `if parts.count == 2` skips them. Those variables become unset instead of empty strings, breaking `set -u` `on_click` scripts and diverging from Linux (`gtk.go`) and `docs/design.md`.
2. **2-second kill race terminates slow `on_click` actions** (`macos/TellNotifier/main.swift:42,80`):
   When launched with no arguments, `applicationDidFinishLaunching` schedules `DispatchQueue.main.asyncAfter(deadline: .now() + 2)` to request authorization and call `exit(0)`. That fallback is never cancelled when `userNotificationCenter(_:didReceive:withCompletionHandler:)` runs. Because `UNUserNotificationCenterDelegate` is not guaranteed to invoke `didReceive` on the main queue, an `on_click` command running longer than 2 seconds (Tell explicitly permits up to 10 seconds per action at line 109) can be killed mid-flight by the 2-second timer calling `exit(0)`.

## Scope

- Pass `omittingEmptySubsequences: false` to `entry.split(separator: "=", maxSplits: 1, omittingEmptySubsequences: false)` in `Helper.run(_:)` so empty values like `TELL_URL=` are preserved as empty strings while values containing `=` (such as URL query strings) stay intact.
- Replace the un-cancellable `asyncAfter` closure with a cancellable `DispatchWorkItem` (plus thread-safe state flag synchronized with the main queue or a lock) that `userNotificationCenter(_:didReceive:withCompletionHandler:)` cancels immediately before running click actions so the 2-second authorization fallback can never fire or call `exit(0)` once a click is received.
- Verify Swift compilation with `task macos:build` (or `swiftc` check) and add a targeted verification covering both env parsing (empty values + values with `=`) and click handling exceeding 2 seconds.

## Non-goals

Changing the Tell.app JSON protocol, signing/notarization workflow (TELL-51), or Linux click helper.

## Dependencies

None. Related: TELL-43, TELL-45, TELL-51.

## Modified-file boundaries

macos/TellNotifier/main.swift, and minimal test/verification script or Go test if helpful without adding heavy tooling.

## Verification

Build Tell.app via `task macos:build` on macOS; verify empty env vars (`TELL_URL=`, `TELL_ORIGIN_HERDR_WORKSPACE=`) are present as empty strings (safe under `sh -u`) and values containing `=` remain intact; verify a click handler taking >2s (e.g. 3s) completes instead of being killed at 2s; run `task ci`.

## Acceptance criteria

- [ ] macos/TellNotifier/main.swift splits env entries with omittingEmptySubsequences: false so empty values like TELL_URL= and TELL_ORIGIN_HERDR_WORKSPACE= are set to empty strings and values containing '=' are preserved
- [ ] The 2-second permission-request fallback DispatchWorkItem is cancelled immediately upon click receipt in didReceive (thread-safe across queues) so click actions running between 2s and 10s are not terminated early
- [ ] Tell.app builds cleanly (task macos:build on macOS) and verified behavior is recorded; task ci passes
