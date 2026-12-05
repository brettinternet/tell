---
id: TELL-54
title: Eliminate arbitrary command execution in Linux D-Bus click helper
status: done
type: bug
priority: high
labels: [desktop, security]
created: 2026-12-05T17:42:57Z
updated: 2026-12-05T18:08:35Z
---

## Context

`internal/delivery/gtk.go` (lines 116-172) exports `org.freedesktop.Application.ActivateAction("click", ...)` under bus name `com.brettinternet.tell` (installed via `task linux:install`, TELL-52). Today `notifyGTK` serializes raw `clickAction` JSON (`{argv, env, dir}`) into `default-action-target`, and `ServeDesktopClicks` executes whatever `argv`, `env`, and `dir` arrive over the session D-Bus without verifying the caller or payload.

Any process on the user's session D-Bus (including sandboxed Flatpak, Snap, or browser processes that can call `ActivateAction`) can invoke `com.brettinternet.tell` with arbitrary `argv` and arbitrary `env` (such as `LD_PRELOAD` or `PATH`), bypassing Tell's personal-only `notify.desktop.on_click` trust boundary.

Separately, `linuxHelperInstalled()` (`internal/delivery/gtk.go:26`) hardcodes `~/.local/share` instead of honoring `XDG_DATA_HOME`.

## Scope

- Replace raw `{argv, env, dir}` wire payloads in `org.gtk.Notifications` `default-action-target` with closed, typed click intents so `ServeDesktopClicks` never executes caller-chosen executables or arbitrary environment variables:
  - `url`: validated via `ValidURL` (`http`/`https`, no credentials/whitespace/controls, <=512 bytes) and dispatched only to `xdg-open` resolved from the helper's own environment.
  - `herdr`: validated Herdr workspace/tab identifiers (and socket path if present, validated as an absolute path without control chars/NUL) dispatched only to `herdr` resolved from the helper's own environment (never caller-supplied argv).
  - `on_click`: carries only safe origin metadata (`app`, `herdr_workspace`, `herdr_tab`, `cwd`, validated `url`); `ServeDesktopClicks` loads personal config via `config.Load` (with project/cwd context if appropriate, never trusting shared `tell.yaml` for `on_click`) to obtain the personal `notify.desktop.on_click` argv, and populates only the fixed `TELL_ORIGIN_*` and `TELL_URL` environment variables plus D-Bus `activation-token` (`XDG_ACTIVATION_TOKEN`, `DESKTOP_STARTUP_ID`).
  - Reject unknown action kinds, malformed payloads, invalid URLs, or empty/disallowed fields cleanly (no execution).
- Strip inbound/sensitive credentials and `HERDR_*` consistently when invoking click actions, while passing `HERDR_SOCKET_PATH` only for the typed `herdr` focus action.
- Honor `XDG_DATA_HOME` (falling back to `$HOME/.local/share`) in `linuxHelperInstalled()` and verify parity with `.taskfiles/linux.yaml`.
- Keep Tell stateless (no persistent click queue or credential files on disk). If an alternative design (such as per-session HMAC) is considered, document why typed intents + personal config lookup was preferred or needed.
- Update `docs/design.md` Linux click-action security details if the wire/helper behavior changes.

## Non-goals

Changing macOS `Tell.app` (covered separately), adding KDE/dunst/mako activation, changing the D-Bus service name, or introducing background daemons.

## Dependencies

None. Builds on TELL-52.

## Modified-file boundaries

internal/delivery/gtk.go, internal/delivery/desktop.go, internal/delivery/desktop_test.go (and any new gtk test file), internal/cli (only if `desktop-click` wiring needs config input), .taskfiles/linux.yaml (if XDG_DATA_HOME install path needs alignment), docs/design.md.

## Verification

Unit tests in `internal/delivery` verifying crafted D-Bus `ActivateAction` payloads (arbitrary `argv`, `env` with `LD_PRELOAD`, non-http URLs like `file://`, invalid Herdr IDs) cannot execute arbitrary commands; typed `url`, `herdr`, and personal-config `on_click` payloads execute expected resolved commands; `XDG_DATA_HOME` detection works. Run `go test ./internal/delivery ./internal/cli` and `task ci`.

## Acceptance criteria

- [x] ActivateAction("click", ...) rejects raw {argv, env, dir} payloads and never executes caller-supplied executables or arbitrary environment variables (such as LD_PRELOAD); covered by unit tests
  Evidence: TestLinuxClickActivateActionRejectsUntrustedPayloads in internal/delivery/gtk_test.go passed (go test -race ./internal/delivery): raw {argv, env, dir} arrays/objects, unknown fields (LD_PRELOAD), trailing JSON, oversized payloads, non-http URLs, invalid Herdr IDs, and attacker-planted cwd configs are rejected without execution.
- [x] Typed click intents work for http/https URL (via resolved xdg-open), Herdr workspace/tab focus (validated IDs via resolved herdr), and personal-config notify.desktop.on_click (with TELL_ORIGIN_*, TELL_URL, and activation-token); invalid URLs or unconfigured on_click run nothing
  Evidence: TestLinuxClickTypedIntentsExecution in internal/delivery/gtk_test.go passed (go test -race ./internal/delivery): typed url (resolved xdg-open), herdr (validated IDs via resolved herdr with HERDR_SOCKET_PATH only for herdr), and personal-config notify.desktop.on_click (with TELL_ORIGIN_*, TELL_URL, XDG_ACTIVATION_TOKEN/DESKTOP_STARTUP_ID, HERDR_* and inbound credentials stripped) execute as expected; invalid URLs and unconfigured on_click run nothing.
- [x] linuxHelperInstalled() respects XDG_DATA_HOME (falling back to ~/.local/share), matching task linux:install; covered by tests
  Evidence: TestLinuxHelperInstalledXDGDataHome in internal/delivery/gtk_test.go passed (go test -race ./internal/delivery): linuxHelperInstalled() honors absolute XDG_DATA_HOME, rejects relative XDG_DATA_HOME, and falls back to ~/.local/share, matching .taskfiles/linux.yaml.
- [x] docs/design.md accurately describes the Linux click helper trust model; task ci passes
  Evidence: Updated docs/design.md with the Linux click helper trust model (typed intents, user personal config lookup, credential/HERDR_* stripping, XDG_DATA_HOME); task ci exited 0 (gitleaks, govulncheck, gofmt, go vet, staticcheck, git-cliff, go test, go test -race, smoke); merged commit 3d6da17 to main.

## Summary

Replaced raw {argv, env, dir} D-Bus click payloads in internal/delivery/gtk.go with closed, typed click intents (url, herdr, on_click) decoded with DisallowUnknownFields, strict URL/Herdr-ID/path validation, personal-only user config loading for on_click, and consistent HERDR_* + inbound credential stripping. Updated linuxHelperInstalled() and .taskfiles/linux.yaml to honor XDG_DATA_HOME, documented the trust model in docs/design.md, and added unit tests in internal/delivery/gtk_test.go. Merged commit 3d6da17 to main; task ci passed.
