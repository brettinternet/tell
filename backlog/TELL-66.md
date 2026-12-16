---
id: TELL-66
title: Add Agent Inbox HTTP notify route with automatic Herdr origin coordinates
status: done
type: feature
priority: high
created: 2026-12-16T17:19:03Z
updated: 2026-12-16T19:17:09Z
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

- [x] Personal config supports the inbox notify route (single route, notify.levels, cascades, listen.routes[].notify.via, and mcp.agent_targets route selection without URL/token overrides) with mutually exclusive url/url_env, required token_env, optional machine and urgency, ProviderEnv token stripping, shared tell.yaml rejection, and strict validation in tell.schema.json
  Evidence: go test -race ./internal/config ./internal/mcp passed: verified inbox personal config (single, levels, cascades, listen.routes[].notify.via, MCP agent_targets without URL/token overrides), mutually exclusive url/url_env, ProviderEnv token stripping, TestSharedConfigSchemaRuntimeParity (tell.schema.json + tell.shared.schema.json).
- [x] notify, run, and mcp pass Level and TitleExplicit into delivery.Message and map payloads to Agent Inbox POST /v1/events (first body line as summary when title is default so dedup does not collapse, UTF-16-bounded summary <=300 and details <=4096, basename project <=120, urgency from override or Level, kind from Type)
  Evidence: go test -race ./internal/delivery ./internal/cli ./internal/mcp passed: verified Level and TitleExplicit propagation from notify/run/mcp, first-line summary on default title, UTF-16 <=300/<=4096 truncation with preserved --url, basename project <=120, urgency override/Level mapping, and Type->kind mapping.
- [x] inbox delivery sends authenticated one-shot POST /v1/events JSON (normalizing base or /v1/events URLs) with redirects disabled, WroteRequest pre/post-write tracking, verified 2xx accepted: true receipts, proper status-to-outcome mapping (3xx/4xx/429 -> not_sent, 5xx -> failed, post-write/unreadable 2xx -> uncertain), secret redaction, and no credential/URL/body leakage in errors or diagnostics
  Evidence: go test -race ./internal/delivery passed (TestInboxHTTPOutcomesAndNoLeaks, TestInboxPayloadMappingAndRedaction): verified POST /v1/events URL normalization, Bearer auth, redirects disabled (3xx->not_sent), WroteRequest pre/post-write outcomes (202 accepted:true->accepted, unreadable/false 2xx->uncertain, 429/4xx->not_sent, 5xx->failed, post-write timeout->uncertain), secret redaction, and zero token/URL/body leakage.
- [x] When invoked inside Herdr, Tell reads HERDR_WORKSPACE_ID, HERDR_PANE_ID, and optional HERDR_AGENT_NAME from its own environment, drops malformed ambient values fail-open, emits herdr only when at least one valid Herdr coordinate is present (with configured machine or local), and continues stripping HERDR_* from child processes
  Evidence: go test -race ./internal/delivery ./internal/cli passed (TestInboxHerdrOriginCapture, TestNotifyAndRunInbox): verified HERDR_WORKSPACE_ID/HERDR_PANE_ID/optional HERDR_AGENT_NAME capture, fail-open dropping of malformed values, herdr omission outside Herdr, configured machine/local default, and continued HERDR_* stripping from child processes.
- [x] tell doctor --via inbox validates URL/url_env and token_env offline without network calls; README.md, docs/design.md, and docs/configuration.md document the route and avoiding agent -> tell -> agent loops; task ci passes cleanly
  Evidence: task ci passed cleanly on merge parent 3bc1f3d (betterleaks 0 leaks, govulncheck 0 vulns, gofmt/go vet/staticcheck/git-cliff clean, go test -race ./... all 5 packages pass, task smoke integration pass); verified offline tell doctor --via inbox (TestInboxDoctorOffline, TestDoctorInboxOffline) and updated README.md, docs/design.md, and docs/configuration.md including agent->tell->agent loop guidance.

## Summary

Implemented personal-config-only Agent Inbox HTTP notify route (`inbox`, POST /v1/events) with automatic fail-open Herdr origin capture (`HERDR_WORKSPACE_ID`, `HERDR_PANE_ID`, optional `HERDR_AGENT_NAME`), `Level` and `TitleExplicit` propagation across CLI `notify`/`run` and MCP, UTF-16 bounded payload mapping with URL preservation and secret redaction, strict HTTP redirect-disabled/WroteRequest outcome mapping, `ProviderEnv` token stripping, offline `tell doctor --via inbox`, JSON schemas (`tell.schema.json` and `tell.shared.schema.json`), and documentation (`README.md`, `docs/design.md`, `docs/configuration.md`). Landed commits 65f6f94 and 3bc1f3d (Go 1.27.5 / x/net v0.64.0 for clean govulncheck) onto main via --no-ff merge 96c67eb; full `task ci` passed.
