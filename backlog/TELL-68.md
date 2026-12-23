---
id: TELL-68
title: Support herdr-core terminal focus links in open.herdr
status: done
priority: medium
created: 2026-12-23T17:57:43Z
updated: 2026-12-23T18:12:18Z
---

Extend Tell's Herdr focus URL resolver (tell://herdr and /focus/herdr) to accept herdr-core terminal targets (terminal=t<id> or machine + terminal) and focus them via herdr-app do agent.focus --terminal <addr> while preserving legacy herdr workspace/tab/pane behavior.

## Acceptance criteria

- [x] open.Resolve accepts terminal=t<id> (and allowlisted machine + terminal) on tell://herdr and /focus/herdr URLs and rejects invalid or unallowlisted targets fail-closed
  Evidence: open.Resolve accepts terminal=t<id> and allowlisted machine+terminal on tell://herdr and /focus/herdr, rejecting invalid/unallowlisted/mixed targets fail-closed; verified by TestResolveHerdrTerminalFocus.
- [x] Planned commands invoke herdr-app do agent.focus --terminal <addr> (and raise Herdr.app on macOS) without breaking legacy herdr focus commands
  Evidence: resolveHerdrTerminal plans herdr-app do agent.focus --terminal <addr> and /usr/bin/open -b dev.herdr.app on macOS without altering legacy herdr focus plans; verified by go run ./cmd/tell open --dry-run and unit tests.
- [x] task ci passes with unit tests covering local and remote herdr-core terminal focus plans and validation
  Evidence: task ci passed (security, vet, staticcheck, race tests, smoke).
