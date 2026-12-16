---
id: TELL-66
title: Add Agent Inbox HTTP notify route with automatic Herdr origin coordinates
status: todo
type: feature
priority: high
created: 2026-12-16T17:19:03Z
updated: 2026-12-16T18:37:23Z
---

## Context
Coding agents and background jobs across local and remote machines need to route notifications to a personal assistant's authenticated Agent Inbox (`POST /v1/events`) as a clean replacement for Pushover, carrying structured Herdr origin coordinates (`machine`, `agent`, `pane_id`, `workspace_id`) so the assistant can inspect panes (`herdr_read`) or follow up (`herdr_agent_prompt`) without a parallel bidirectional MCP control plane. Implementing this in-process with Go stdlib `net/http` (zero new dependencies) gives first-class `notify.levels`, fallback cascades (e.g. `[inbox, pushover]`), `tell run`, and offline `tell doctor` across machines without distributing helper scripts.

## Scope
- **Configuration & validation (`internal/config/`, `tell.schema.json`):**
  - Add a personal-config-only `inbox` notify route (rejected in shared `tell.yaml`), supported as a single `notify.via`, in `notify.levels`, in cascade steps, in `listen.routes[].notify.via`, and as a `tell mcp` route override when `mcp.agent_targets: true` (without exposing URL or token overrides to MCP).
  - Support top-level `inbox:` and per-step options: mutually exclusive `url` or `url_env` (base URL or full `/v1/events` URL normalized to `/v1/events`; `http` or `https` only; no userinfo, query, or fragment), required `token_env` (valid env var name), optional `machine` (`^[a-zA-Z0-9._-]{1,64}$`), and optional `urgency` (`low|normal|high`) override.
  - Strip configured `inbox.token_env` (top-level and cascade steps) in `Config.ProviderEnv` so third-party delivery subprocesses never inherit the Agent Inbox bearer token.
  - Expose non-secret `inbox.*` settings in `Config.Values()` and safe step labels in `NotifyStepLabel` (never echoing credentials or resolved `url_env` values).
- **Message & payload mapping (`internal/delivery/`, `internal/cli/`, `internal/mcp/`):**
  - Add `Level` (`low|normal|high|critical`, default `normal`) and `TitleExplicit` to `delivery.Message` (populated by `notify`, `run`, and `mcp`) so caller urgency flows into `inbox` without requiring duplicate `notify.levels` config.
  - Map Tell messages to Agent Inbox `POST /v1/events` JSON (`InboxEventInputSchema`):
    - `summary`: when title was not explicitly set (defaulted to project basename), use the first non-empty body line so cooldown dedup and flap detection do not collapse distinct events from the same repo; when title was explicitly set, use the title (or `title: firstLine`); truncate to <=300 UTF-16 code units.
    - `details`: full body plus optional `--url` (included when adding info beyond `summary`, preserving `--url` under truncation), truncated to <=4096 UTF-16 code units so total JSON stays within Agent Inbox's 16 KiB limit.
    - `urgency`: step/config `urgency` override if set, else derived from `Message.Level` (`low`->`low`, `normal`->`normal`, `high`/`critical`->`high`).
    - `kind`: derived from `Message.Type` (`info`->`update`, `success`->`completed`, `warning`->`alert`, `failure`->`alert`).
    - `project`: `filepath.Base(cfg.Project)` (omitted if empty, `.`, or `/`; truncated to <=120 UTF-16 code units), never raw absolute filesystem paths.
- **Automatic Herdr origin capture (`internal/delivery/`):**
  - Read `HERDR_WORKSPACE_ID`, `HERDR_PANE_ID`, and optional `HERDR_AGENT_NAME` from Tell's own environment (matching `desktop.go` origin capture) while continuing to strip `HERDR_*` from all child environments.
  - Validate captured ambient values fail-open against Agent Inbox's strict patterns (`workspace_id`: `^w[a-zA-Z0-9]{1,16}$`, `pane_id`: `^w[a-zA-Z0-9]{1,16}:p[a-zA-Z0-9]{1,16}$`, `agent`: `^[a-zA-Z0-9._-]{1,64}$`), silently dropping malformed values so stale ambient env vars cannot trigger HTTP 400.
  - Emit the `herdr` object only when at least one valid Herdr coordinate (`workspace_id`, `pane_id`, or `agent`) is captured, setting `machine` to configured `inbox.machine` or `local`.
- **HTTP delivery & outcomes (`internal/delivery/`):**
  - Deliver one-shot `POST /v1/events` JSON with `Authorization: Bearer <token>`, redirects disabled (`http.ErrUseLastResponse`), strict timeout, and `httptrace.ClientTrace.WroteRequest` pre/post-write tracking (matching `pushover.go`).
  - Map responses: `2xx` (Agent Inbox returns `202 Accepted`) with bounded JSON confirming `accepted: true` -> `accepted`; unreadable or non-confirming `2xx` -> `uncertain/invalid_response`; `3xx` -> `not_sent/invalid_config` (allowing cascades to fall back); `429` -> `not_sent/rate_limited`; other `4xx` -> `not_sent/invalid_config`; `5xx` -> `failed/provider_failure`; pre-write network/timeout/cancel -> `not_sent`; post-write drop/timeout/cancel -> `uncertain`.
  - Never leak tokens, `url_env` values, raw response bodies, or message bodies in errors or diagnostics.
- **Doctor & docs (`internal/delivery/`, `internal/cli/`, docs):**
  - Add offline `tell doctor --via inbox` checks (valid `url` or non-empty valid `url_env` + non-empty `token_env` without network calls).
  - Update `tell.schema.json`, `README.md`, `docs/design.md`, and `docs/configuration.md`, documenting how to avoid `agent -> tell -> agent` notification loops when `agent` invokes `tell` on the same host (e.g. giving `agent` a dedicated human-only `TELL_CONFIG`).

## Non-goals
- No bidirectional reply polling, SSE subscriptions, or background daemons in Tell (outbound `notify` stays strictly one-shot).
- No credentials or tokens stored in config files or printed in diagnostics/errors.
- No Tell CLI/config `kind` expansion for `blocked`/`question` (callers needing richer kinds can use Agent Inbox MCP `notify_assistant` directly).

## Modified-file boundaries
- `internal/config/` (`config.go`, `notify.go`, `yaml.go`, `listen.go`, `routes.go`, `inbox.go`, tests)
- `internal/delivery/` (`delivery.go`, `doctor.go`, `inbox.go`, tests)
- `internal/cli/` (`notify.go`, `run.go`, `doctor.go`, `cli.go`, tests)
- `internal/mcp/` (`server.go`, tests)
- `tell.schema.json`, `README.md`, `docs/design.md`, `docs/configuration.md`

## Dependencies
- Agent Inbox `POST /v1/events` with structured `herdr` coordinates (`machine`, `agent`, `pane_id`, `workspace_id`) is already shipped in `../agent` (BL-39).

## Acceptance criteria

- [ ] Personal config supports the inbox notify route (single route, notify.levels, cascades, listen.routes[].notify.via, and mcp.agent_targets route selection without URL/token overrides) with mutually exclusive url/url_env, required token_env, optional machine and urgency, ProviderEnv token stripping, shared tell.yaml rejection, and strict validation in tell.schema.json
- [ ] notify, run, and mcp pass Level and TitleExplicit into delivery.Message and map payloads to Agent Inbox POST /v1/events (first body line as summary when title is default so dedup does not collapse, UTF-16-bounded summary <=300 and details <=4096, basename project <=120, urgency from override or Level, kind from Type)
- [ ] inbox delivery sends authenticated one-shot POST /v1/events JSON (normalizing base or /v1/events URLs) with redirects disabled, WroteRequest pre/post-write tracking, verified 2xx accepted: true receipts, proper status-to-outcome mapping (3xx/4xx/429 -> not_sent, 5xx -> failed, post-write/unreadable 2xx -> uncertain), secret redaction, and no credential/URL/body leakage in errors or diagnostics
- [ ] When invoked inside Herdr, Tell reads HERDR_WORKSPACE_ID, HERDR_PANE_ID, and optional HERDR_AGENT_NAME from its own environment, drops malformed ambient values fail-open, emits herdr only when at least one valid Herdr coordinate is present (with configured machine or local), and continues stripping HERDR_* from child processes
- [ ] tell doctor --via inbox validates URL/url_env and token_env offline without network calls; README.md, docs/design.md, and docs/configuration.md document the route and avoiding agent -> tell -> agent loops; task ci passes cleanly
