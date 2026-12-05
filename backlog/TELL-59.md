---
id: TELL-59
title: Fix route and option drift bugs across config, CLI, MCP, and listen
status: todo
type: bug
priority: high
labels: [config, cli, mcp, listen]
created: 2026-12-05T17:42:57Z
updated: 2026-12-05T17:42:57Z
---

## Context

Hand-wired route and option tables across config, CLI, MCP, and listener surfaces have drifted in six verified ways:

1. **`NotifyStep` JSON round-trip drops `imessage.to`** (`internal/config/config.go:198-248`):
   `NotifyStep.MarshalJSON` and `UnmarshalJSON` omit `To` for `imessage`, so `tell config --json` prints `"imessage"` instead of `{"imessage": {"to": "..."}}`.
2. **Single-route `notify.via` override wipes `fallback_on`/`fallback_notice` even when `notify.levels` has cascades** (`internal/config/config.go:874-878`):
   Setting a single-route `notify.via` in `.git/tell.yaml` (or flag) clears `notify.fallback_on` and `notify.fallback_notice` inherited from user config even though `notify.levels` still contains cascade lists that depend on them.
3. **`boolRequested`/`jsonRequested` scans past `tell run`'s child command** (`internal/cli/cli.go:627`):
   Because `tell run` uses `StopOnNthArg`, `boolRequested` keeps scanning child command arguments. Reproduced: `tell --timeout 0s run echo --json` interprets `--json` as Tell's flag and emits JSON on stdout instead of passing it solely to the child. Same applies to `--no-color`.
4. **`notify` captures `route := cfg.Notify.Via` before `selectLevel`** (`internal/cli/notify.go:20,30`):
   When `--level` selects a level cascade and a later validation fails (e.g. invalid `--url`, Pushover options, or empty stdin), error receipts report the pre-level `cfg.Notify.Via` instead of the selected level route.
5. **MCP `notify` schema/runtime drift on `pushover` and `alert`** (`internal/mcp/server.go:213`):
   `notifySchema` omits `pushover` even though the runtime accepts it, and omits `alert` yet the runtime accepts `via: "alert"` (allowing an MCP agent to block a tool call for up to 2 minutes with a modal dialog).
6. **Listener `listen.routes[].notify` omits `pushover` and can inherit blocking `alert`** (`internal/config/config.go:393`, `internal/listen/actions.go:57`):
   `listen.routes[].notify.via` rejects `pushover`, while omitting `via` inherits top-level `notify.via` (or cascade steps), which can execute a blocking `alert` dialog on incoming Slack/GitHub webhooks.

## Scope

- Fix `NotifyStep.MarshalJSON` / `UnmarshalJSON` to preserve `imessage`'s `to` option (and verify every `NotifyStep` option across all routes round-trips cleanly).
- Preserve `notify.fallback_on` and `notify.fallback_notice` when a single-route `notify.via` overrides user config if `cfg.Notify.cascades()` is true (i.e. any `notify.levels` entry is a cascade).
- Stop `boolRequested` / `jsonRequested` scanning once it reaches a `StopOnNthArg` leaf command's positional arguments (specifically `run`'s command name and its following arguments) so child flags like `--json` or `--no-color` never alter Tell's error/output mode.
- Refresh `route = cfg.Notify.Via` after `selectLevel(cmd, &cfg)` succeeds in `internal/cli/notify.go` (and check `internal/cli/run.go` for the same ordering bug).
- Align MCP `notify` schema and runtime: include `pushover` in `notifySchema`'s `via` enum (when `agent_targets` is enabled), and explicitly reject `via: "alert"` at runtime with a clear `usage` error so an MCP agent cannot block a tool call on a modal dialog.
- Update `listen.routes[].notify`:
  - Allow `via: "pushover"` in `internal/config/config.go` (requiring `pushover.token_env` and `pushover.user_env`, and update `tell.schema.json` + docs).
  - Prevent blocking `alert` steps from running via listener `notify` routes: reject explicit `via: "alert"` (already rejected) AND fail closed during config validation (or guard in `listen/actions.go` / config validation) when a listener `notify` route omits `via` while top-level `notify.via` contains `alert`. Update docs to state this clearly.

## Non-goals

Adding new MCP tools (separate task), refactoring `config.go` layout (separate task), or adding `level` to listener routes.

## Dependencies

None.

## Modified-file boundaries

internal/config/config.go, internal/config/notify_test.go, internal/config/config_test.go, internal/cli/cli.go, internal/cli/notify.go, internal/cli/run.go, internal/cli/cli_test.go, internal/cli/notify_cascade_test.go, internal/mcp/server.go, internal/mcp/server_test.go, internal/listen/actions.go, internal/listen/actions_test.go, tell.schema.json, docs/configuration.md, docs/listening.md, docs/design.md.

## Verification

Focused regression tests for all six bugs: (1) JSON marshal/unmarshal round-trip covering every `NotifyStep` option including `imessage.to`; (2) user config with `notify.levels` cascade + `fallback_on`/`fallback_notice` combined with single-route `.git/tell.yaml` `notify.via`; (3) `tell --timeout 0s run echo --json` does not emit JSON on stdout; (4) `tell notify --level high --url bad` reports the level's route; (5) MCP `notify` schema enum matches runtime (`pushover` allowed, `alert` rejected); (6) listener `notify` accepts `pushover` and rejects inherited `alert`. Run `task ci`.

## Acceptance criteria

- [ ] NotifyStep JSON marshal/unmarshal preserves imessage.to and every other step option across all routes; covered by a round-trip test
- [ ] Overriding notify.via with a single route preserves notify.fallback_on and notify.fallback_notice whenever notify.levels still contains a cascade; covered by a config test
- [ ] boolRequested/jsonRequested stops at tell run's command argument so child flags like --json and --no-color never trigger Tell output modes (tell --timeout 0s run echo --json stays plain text); covered by a CLI test
- [ ] notify (and run if affected) updates route after selectLevel so post-level validation errors report the level's route; covered by a CLI test
- [ ] MCP notify schema and runtime agree: pushover is allowed in notifySchema/runtime and via: alert is rejected at runtime with a usage error; covered by MCP tests
- [ ] listen.routes[].notify supports via: pushover (validated with pushover env vars and in tell.schema.json) and cannot inherit blocking alert steps; covered by config/listen tests; task ci passes
