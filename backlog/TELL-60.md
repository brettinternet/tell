---
id: TELL-60
title: Document built-in provider SDK policy and route-addition criteria
status: done
type: docs
priority: medium
labels: [docs, notify]
created: 2026-12-05T17:42:57Z
updated: 2026-12-05T18:00:19Z
---

## Context

`docs/development.md` currently characterizes notification providers as plain subprocess adapters, yet `shoutrrr` links an in-process SDK (pulling XMPP, MQTT, and `gorilla/websocket`, which already triggered CVE fix `8e3e4ca`) and `pushover` had to be added as a second in-process route because Shoutrrr could not return emergency receipts or cancel tags.

Without an explicit policy, Tell risks accumulating more in-process provider SDKs and hand-wired routes across CLI, config, schemas, MCP, and listen surfaces.

## Scope

- Document an explicit architecture policy in `docs/design.md` (and link/align `docs/development.md`):
  - Keep existing routes (`stderr`, `desktop`, `alert`, `apprise`, `shoutrrr`, `imessage`, `pushover`, `herdr`, `command`) for compatibility.
  - Freeze new in-process third-party provider SDKs.
  - Set a clear bar for adding any new built-in route: only when a required response or interaction contract (such as receipts/cancellation or native OS click activation) cannot be expressed through `apprise`, `shoutrrr`, or `notify.command`.
- Reconcile `docs/development.md` so it accurately describes Tell's mix of subprocess adapters (`apprise`, `osascript`, `notify-send`, `Tell.app`, `herdr`, `hcom`, `command`) and the two intentional in-process HTTP/SDK routes (`pushover`, `shoutrrr`).

## Non-goals

Removing existing routes, modifying Go code, or removing dependencies (footprint reduction is tracked separately).

## Dependencies

None.

## Modified-file boundaries

docs/design.md, docs/development.md (and README.md only if a brief pointer helps).

## Verification

Review diff to ensure `docs/design.md` and `docs/development.md` are consistent with actual code and contain no claims about unshipped features; run `task ci`.

## Acceptance criteria

- [x] docs/design.md records the explicit route-addition bar and freeze on new in-process third-party provider SDKs while preserving existing routes
  Evidence: Added ## Route policy in docs/design.md (commit 0e22ff5) keeping existing routes for compatibility, freezing new in-process third-party provider SDKs, and stating the built-in route-addition bar.
- [x] docs/development.md accurately reflects current subprocess vs in-process routes (pushover, shoutrrr) and points to the policy
  Evidence: Updated docs/development.md Layout section (commit 0e22ff5) to distinguish subprocess adapters from in-process pushover and shoutrrr routes (plus GNOME D-Bus) and link to design.md#route-policy.
- [x] task ci passes
  Evidence: mise exec -- task ci exited 0 in worktree /Users/brett/dev/me/tell/.worktrees/tell-60; mise exec -- task check:staged passed before commit 0e22ff5.

## Summary

Documented built-in provider SDK freeze and route-addition criteria in docs/design.md (## Route policy) and reconciled docs/development.md to accurately describe subprocess adapters vs in-process pushover and shoutrrr routes. Verified with task ci and task check:staged; committed and fast-forward merged to main as 0e22ff5; cleaned up worktree and branch tell-60.
