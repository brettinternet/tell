---
id: TELL-67
title: Add macOS URL router (tell open and Tell.app URL handler)
status: done
type: feature
priority: medium
created: 2026-12-16T22:44:32Z
updated: 2026-12-16T22:51:00Z
---

Add personal-config-driven URL routing via `tell open <url>` and macOS `Tell.app` URL scheme registration (`tell://`, `http://`, `https://`).

Supports three strictly validated, argv-only route classes configured under personal-only `open:`:
1. Herdr + terminal focus via `tell://herdr?...` or a configured HTTPS `open.herdr.focus_host` `/focus/herdr?...` URL (validates machine against allowlist, workspace/tab/pane IDs strictly; runs `herdr workspace focus` / `herdr tab focus` / `herdr pane get` lookup when only pane is given, and activates the configured terminal app bundle).
2. Slack deep-link rewriting for `https://<workspace>.slack.com/archives/...` (via configured `open.slack_teams`) and `https://app.slack.com/client/<team>/<channel>...` into `slack://channel?...` so links open directly in the Slack desktop app.
3. Browser / profile routing for `http(s)` URLs via ordered host and path-prefix rules supporting app bundle selection, Chromium `--user-data-dir`, and Chromium `--profile-directory`.

Also include optional `HERDR_TAB_ID` (`tab_id`) in `notify.inbox` Herdr context payloads so downstream Agent Inbox alerts can emit direct workspace+tab focus links.

## Acceptance criteria

- [x] Personal-only `open:` config schema loads and validates in internal/config (rejected in shared tell.yaml) with default browser/profile/user_data_dir, slack_teams, herdr focus settings, and ordered URL rules.
  Evidence: internal/config/open.go + open_test.go validate personal-only open.* schema and reject shared tell.yaml / Tell recursion
- [x] `tell open [--dry-run] <url>` resolves Herdr focus URLs (tell://herdr and configured https focus_host/focus/herdr), Slack deep-link rewrites, and ordered browser/profile rules with strict ID/URL validation and argv-only execution.
  Evidence: internal/open/open.go + open_test.go + internal/cli/open.go resolve Herdr focus, Slack deep-links, and ordered browser/profile rules
- [x] macOS Tell.app registers tell/http/https URL schemes in Info.plist, dispatches opened URLs via tell open without triggering notification auth fallback, and passes Swift + Go darwin tests.
  Evidence: macos/TellNotifier/Info.plist registers tell/http/https; main.swift dispatches via tell open; tell_app_darwin_test.go passes
- [x] `notify.inbox` includes validated optional `herdr.tab_id` from HERDR_TAB_ID alongside workspace_id and pane_id.
  Evidence: internal/delivery/inbox.go captures validated HERDR_TAB_ID into herdr.tab_id; inbox_test.go verifies valid/malformed cases
- [x] `task check` and `task test` pass in ../tell with no personal details in tracked files.
  Evidence: task check (gofmt, go vet, staticcheck, git-cliff) and task test (all 6 packages) pass with generic synthetic fixtures only
