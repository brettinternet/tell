---
id: TELL-33
title: Add Pushover remote acknowledgement webhook source to tell listen
status: done
type: feature
priority: medium
labels: [notify, escalation, listen]
blocked_by: [TELL-42, TELL-62]
related: [TELL-26, TELL-27, TELL-29, TELL-35, TELL-36, TELL-38]
rank: af878787878787867
created: 2026-10-20T19:35:00Z
updated: 2026-12-05T18:32:38Z
---

## Context

Escalation schedules every tier up front and lets acknowledgement cancel remaining tiers (`docs/design.md`, Escalation). Local acknowledgement works via `examples/escalate/ack.sh` or `tell notify --via alert ... && ack.sh KEY` (TELL-38). Remote acknowledgement stops pending tiers from a phone without a terminal.

Tell stays stateless and scheduler-agnostic (`decision-1`). A `tell listen pushover` source receives Pushover's emergency-acknowledgement callback on the shared loopback HTTP router (TELL-62), validates its path HMAC, emits a standard envelope, and dispatches configured `listen.routes` actions (for example running an `ack` command). Tell never invokes or reads a scheduler.

## Scope

- Add personal-only `listen.pushover` config block (rejected in shared `tell.yaml`, matching `listen.github` and `listen.slack`):
  - `callback_secret_env`: environment variable name holding the personal HMAC secret (non-empty safe env var name; stripped by `Config.ChildEnv` from all child processes, never logged or printed).
  - Update `tell.schema.json`, `tell.shared.schema.json`, `tell config`, and `tell listen` inspection output (prints only credential variable name and HTTP bind address, never secret values).
- Mount the Pushover callback source on the shared loopback HTTP webhook router (TELL-62) at `POST /pushover/<incident_key>/<hmac_hex>`:
  - Restrict `<incident_key>` to safe characters (e.g. `[A-Za-z0-9._:-]{1,128}`, matching `examples/escalate/raise.sh`'s `inc-<hash>` key so no message body enters URLs) and `<hmac_hex>` to 64 lowercase/uppercase hex chars.
  - Compute `HMAC-SHA256(secret, incident_key)` and verify in constant time **before** parsing the request body. Missing/wrong HMAC returns `401` (body-free) and runs nothing.
  - Require `POST`, `application/x-www-form-urlencoded` (optional charset), identity encoding, and bounded body size. Parse Pushover's form fields (`receipt`, `acknowledged`, `acknowledged_at`, `acknowledged_by`, `acknowledged_by_device`); require non-empty `receipt` and `acknowledged=1`; malformed bodies return `400`.
  - Deduplicate admitted callbacks in memory by receipt ID (and digest) within the existing admission window (returning `200` on duplicate, `202` on newly admitted, `503` when ingress full/shutting down), matching GitHub webhook status conventions.
  - Emit a standard `listen.Envelope`: `source: "pushover"`, `type: "acknowledged"`, `id: <receipt>`, `data: {key, receipt, acknowledged, acknowledged_at, acknowledged_by, acknowledged_by_device}`. Existing `listen.routes` `run` actions therefore receive the JSON envelope on stdin (consistent with Slack and GitHub routes), and `notify`/`send` routes can reference `{{data.key}}` / `{{data.receipt}}`.
- Update `tell listen` CLI source selection (`slack`, `github`, `pushover`, and `--all`), `listen.routes[].source` validation (`slack|github|pushover`), and shell completion.
- Keep diagnostics strictly body-free, secret-free, and URL-free: emit `tell listen: source=pushover outcome=rejected reason=invalid_signature|malformed_payload|method_not_allowed` (and standard admitted/duplicate/action receipts) with no HMAC, key, receipt, URL path, or body text.
- Add an example `examples/escalate/ack-callback.sh` (or tiny wrapper reading `data.key` from stdin JSON and invoking `ack.sh` / `tell pushover cancel`) plus `cloudflared` ingress snippet in `docs/listening.md`, and document the polling-free fallback (checking receipt status before later tiers, TELL-42) when no public ingress is configured.

## Non-goals

Multi-person on-call, quiet hours, policy schemas or durable state in Tell, polling Pushover inside Tell, Slack reactions or ntfy action buttons (future sources), or reading/invoking any scheduler from Tell Go code.

## Dependencies

TELL-42 (done: Pushover callback and tags), TELL-62 (shared loopback HTTP webhook router so `tell listen github pushover` share `listen.http.addr` and one `cloudflared` tunnel). Related: TELL-26, TELL-27, TELL-29, TELL-36, TELL-38, decision-1.

## Modified-file boundaries

internal/config (config.go / listen.go / yaml.go and tests), internal/listen (new pushover.go + pushover_test.go, capture.go, http.go, actions.go), internal/cli/listen.go and tests, tell.schema.json, tell.shared.schema.json, examples/escalate/, docs/listening.md, docs/configuration.md, docs/design.md, README.md.

## Verification

Unit and integration tests over local loopback HTTP (no external network or cloudflared): valid HMAC `POST /pushover/<key>/<hmac>` returns 202, admits envelope, and triggers a `listen.routes` `run` action receiving `data.key` on stdin; wrong/missing HMAC returns 401 and runs nothing; duplicate receipt returns 200; concurrent `tell listen github pushover` shares one `listen.http.addr`; diagnostics never contain secret, HMAC, key, receipt, or body; `Config.ChildEnv` strips `listen.pushover.callback_secret_env`; shared `tell.yaml` rejects `listen.pushover`. Run `go test -race ./internal/listen ./internal/config ./internal/cli` and `task ci`.

## Acceptance criteria

- [x] listen.pushover (callback_secret_env) is personal-only (rejected in shared tell.yaml, documented in schemas, stripped by ChildEnv) and tell listen inspection prints only variable name and HTTP bind address without binding a socket
  Evidence: Added personal-only listen.pushover.callback_secret_env in internal/config, updated tell.schema.json/tell.shared.schema.json, stripped in ChildEnv/ProviderEnv, and added non-binding inspection in tell/tell listen/tell doctor; verified by TestPushoverListenPersonalConfigurationAndCredentialIsolation, TestSharedConfigSchemaRuntimeParity, and TestPushoverListenInspectionAndDoctorNeverBind.

- [x] POST /pushover/<key>/<hmac> verifies HMAC-SHA256(secret, key) in constant time before parsing the form body; valid callbacks return 202 (200 on duplicate) and emit envelope {source: pushover, type: acknowledged, id: receipt, data: {key, receipt, acknowledged, ...}} to matching listen.routes actions
  Evidence: Implemented POST /pushover/<key>/<hmac> in internal/listen/pushover.go with constant-time HMAC-SHA256(secret, key) verification before body parsing, form validation, 202/200 dedup, and standard envelope emission to listen.routes; verified by TestPushoverCallbackAdmitsDeduplicatesAndRunsAction.

- [x] Missing or invalid HMAC returns 401 body-free, executes no action, and logs safe diagnostics containing no secret, HMAC, URL path, receipt, or body; tell listen github pushover share listen.http.addr via the TELL-62 router
  Evidence: Invalid/missing HMAC returns 401 body-free with safe reason=invalid_signature diagnostic (no secret/HMAC/key/path/receipt/body); shared loopback HTTP router mounts /github and /pushover/ together on listen.http.addr; verified by TestPushoverCallbackRejectsInvalidAuthAndMalformedPayloadsSafely and TestGitHubAndPushoverShareLoopbackHTTPRouter.

- [x] Tell Go code holds no durable state and never invokes or reads a scheduler; examples/escalate and docs/listening.md document remote ack setup and receipt-check fallback; task ci (including race detector) passes
  Evidence: Tell Go code holds no durable state or scheduler references; added examples/escalate/ack-callback.sh and documented remote ack setup, cloudflared ingress, and receipt-check fallback in examples/escalate/README.md, docs/listening.md, docs/configuration.md, docs/design.md, and README.md; task ci (including -race, staticcheck, gitleaks, smoke, govulncheck) passed on commit 454e5c9.

## Summary

Added personal-only listen.pushover source (POST /pushover/<key>/<hmac> on shared loopback HTTP router), CLI/doctor/schema integration, examples/escalate/ack-callback.sh, and docs. Committed and fast-forward merged to main as 454e5c9; task ci passed; worktree tell-33 removed.
