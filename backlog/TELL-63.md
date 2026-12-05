---
id: TELL-63
title: Add MCP targets tool, doctor level parameter, and skip redundant config loads
status: done
type: enhancement
priority: medium
labels: [mcp]
blocked_by: [TELL-59]
created: 2026-12-05T17:43:46Z
updated: 2026-12-05T18:13:02Z
---

## Context

Three MCP ergonomic and efficiency gaps exist in `internal/mcp/server.go`:

1. **No `targets` tool for agents allowed to choose `send.to`**:
   When `mcp.agent_targets: true` is enabled in personal config, MCP agents are permitted to override `send.to` / `send.via`, but MCP exposes no read-only `targets` tool. Agents must either guess recipient names or shell out to `tell targets --json`.
2. **`doctor` cannot check a notification `level`**:
   TELL-53 added `tell doctor --level low|normal|high|critical`, while MCP's `doctor` tool still accepts zero arguments (`internal/mcp/server.go:88`) and cannot inspect level-specific cascades.
3. **Double `config.Load` on every `notify` and `send` call**:
   `internal/mcp/server.go:30,38` and `57,65` call `config.Load(input)` to read `mcp.agent_targets` and then unconditionally call `config.Load(inputWithOverrides(...))` a second time even when no override arguments were supplied.

## Scope

- Skip the second `config.Load` in MCP `notify` and `send` handlers whenever `!hasOverrides(args, ...)` (reusing the already-loaded `cfg`).
- Add a read-only `targets` MCP tool mirroring `tell targets --json` (`delivery.Targets`):
  - Gate access on `mcp.agent_targets: true` (mirroring dynamic schema/availability behavior of override fields, and returning a structured `usage` / `agent_targets_disabled` error if called when `mcp.agent_targets` is false; never expose targets when disabled).
  - Support optional `via` (`hcom`|`herdr`) and `herdr_session` filter arguments matching `tell targets`, validated strictly.
  - Return body-free structured JSON matching Tell's target listing without starting services or sending messages.
- Add optional `level` (`low`|`normal`|`high`|`critical`) argument to MCP `doctor`:
  - Calls `cfg.SelectLevel(level)` before running `delivery.Doctor(ctx, cfg)`; invalid values return structured `usage` / `invalid_level` error.
  - Does not require `mcp.agent_targets: true` (level states urgency, matching `notify`).
- Update `README.md`, `docs/mcp.md` (if present), and `docs/design.md` MCP sections to document `targets` and `doctor.level`.

## Non-goals

Enabling `mcp.agent_targets` by default, exposing raw config/credentials over MCP, or adding write/listener tools to MCP.

## Dependencies

TELL-59 (align MCP notify schema/runtime first).

## Modified-file boundaries

internal/mcp/server.go, internal/mcp/server_test.go, README.md, docs/design.md (and docs/mcp.md if present).

## Verification

Unit tests in `internal/mcp` verifying: (1) `notify`/`send` without overrides work without reloading config twice; (2) `targets` lists recipients when `mcp.agent_targets: true` and rejects with `agent_targets_disabled` when false; (3) `doctor` with valid `level` inspects that level's cascade and rejects invalid `level` with `invalid_level`. Run `go test ./internal/mcp` and `task ci`.

## Acceptance criteria

- [x] MCP notify and send skip the second config.Load when no override arguments are provided; existing override precedence and mcp.agent_targets checks remain intact
  Evidence: Guarded second config.Load in MCP notify and send on hasOverrides; verified override precedence and mcp.agent_targets enforcement via go test -race ./internal/mcp (PASS, commit 0209d9c).
- [x] Read-only MCP targets tool lists send targets when mcp.agent_targets: true (supporting optional via and herdr_session filters) and refuses with agent_targets_disabled when disabled; covered by MCP tests
  Evidence: Added read-only MCP targets tool (via, herdr_session) gated by mcp.agent_targets in discovery and execution, returning usage/agent_targets_disabled when disabled; verified in TestMCPToolsAndRoutingBoundary (go test -race ./internal/mcp, PASS, commit 0209d9c).
- [x] MCP doctor accepts optional level (low|normal|high|critical), checks that level's steps without requiring mcp.agent_targets, and rejects invalid levels with invalid_level; covered by MCP tests
  Evidence: Added optional level (low|normal|high|critical) to MCP doctor without requiring mcp.agent_targets, returning usage/invalid_level on invalid values; verified in TestMCPToolsAndRoutingBoundary (go test -race ./internal/mcp, PASS, commit 0209d9c).
- [x] MCP documentation in README.md and docs/design.md is updated; task ci passes
  Evidence: Updated README.md and docs/design.md MCP sections for targets and doctor.level; task ci (gitleaks, govulncheck, gofmt, go vet, staticcheck, git-cliff, go test, go test -race, smoke) and task check:staged passed (commit 0209d9c merged to main).

## Summary

Added read-only MCP targets tool (gated by mcp.agent_targets: true, with optional via and herdr_session filters), added optional level parameter to MCP doctor (with invalid_level validation and no agent_targets requirement), and skipped redundant config.Load calls in MCP notify/send when no overrides are passed. Updated README.md and docs/design.md. Verified with go test -race ./internal/mcp, task ci, and task check:staged. Merged commit 0209d9c onto main and removed the worktree.
