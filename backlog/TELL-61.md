---
id: TELL-61
title: Reduce binary footprint and transitive CVE surface from Betterleaks and Shoutrrr
status: todo
type: chore
priority: low
labels: [delivery, security]
created: 2026-12-05T17:42:58Z
updated: 2026-12-05T17:42:58Z
---

## Context

Measured against HEAD, an unstripped `bin/tell` binary is ~34 MB (24.25 MB non-BSS symbols via `go tool nm -size`), of which Tell's own packages account for only **0.33 MB**. Two dependencies drive almost all third-party binary weight and transitive CVE churn:

1. **`github.com/betterleaks/betterleaks/detect`** (`internal/delivery/secrets.go:10`):
   Importing `betterleaks/detect` transitively imports `betterleaks/sources`, which pulls in `github.com/mholt/archives` (7zip, rar, brotli, xz, lz4, minlz, ppmd), `github.com/google/go-github/v72`, `tiktoken-go`, and `expr-lang/expr` (~4+ MB of compiled code + broad transitive supply-chain surface) purely to run `DetectString` on a <=16 KiB message string.
2. **`github.com/nicholas-fedor/shoutrrr`** (`internal/delivery/shoutrrr.go:15`):
   Importing `pkg/router` pulls every Shoutrrr service, including `mellium.im/xmpp`, `eclipse/paho.golang`, and `github.com/gorilla/websocket` (which already forced CVE patch `8e3e4ca` / `GO-2026-6278`).

## Scope

- **Phase 1 (Betterleaks decoupling — primary deliverable)**:
  - Replace the `betterleaks/detect` runtime dependency in `internal/delivery/secrets.go` with a small, self-contained in-repo scanner that loads Betterleaks' rule set (either via `github.com/betterleaks/betterleaks/config` alone if it does NOT pull `sources`/`archives`/`go-github`, OR by embedding the pinned upstream default rules TOML file with clear provenance/update instructions and evaluating keyword prefilter + compiled `regexp` + Shannon entropy + allowlist matching in pure Go).
  - Verify `go mod tidy` removes `github.com/mholt/archives`, `github.com/google/go-github/v72`, `tiktoken-go`, and `expr-lang/expr` (and their archive/decompression transitives) from `go.mod`/`go.sum`.
  - Preserve 100% of Tell's secret-scanning contract: offline only, inline allow comments ignored (`IgnoreGitleaksAllow` behavior), cross-field redaction, overlapping span merging, URL drop on redaction, fail-closed `secret_scan_failed`, and `reject` policy.
  - Record before/after binary size, `go list -m all` module count, and `Benchmark` / unit test results in the item notes.
- **Phase 2 (Shoutrrr audit — evaluate & document, do not break existing routes)**:
  - Inspect whether `shoutrrr` exposes a way to drop unused heavy protocols (XMPP/MQTT/WebSocket) without breaking supported Shoutrrr URL schemes, or document the finding concisely in the task summary/notes (and `docs/development.md` if helpful) without removing user-facing `shoutrrr` route support.

## Non-goals

Removing the `shoutrrr` route, weakening secret detection rules or allowing inline opt-out comments, or changing CLI/config/exit-code contracts.

## Dependencies

None.

## Modified-file boundaries

internal/delivery/secrets.go (and new embedded rules / matcher files in internal/delivery), internal/delivery/secrets_test.go (or existing secret tests in internal/delivery and internal/cli), go.mod, go.sum, docs/development.md (rule update notes if vendoring rules TOML).

## Verification

Confirm `go list -m all` no longer contains `github.com/mholt/archives`, `github.com/google/go-github`, `tiktoken-go`, or `expr-lang/expr`; compare `bin/tell` size before and after; run all existing secret-detection tests across `internal/delivery`, `internal/cli`, `internal/mcp`, and `internal/listen`, plus additional regression cases for keyword prefiltering, entropy rules, cross-field redaction, and inline allow-comment resistance; run `task ci` (including `govulncheck`).

## Acceptance criteria

- [ ] internal/delivery/secrets.go no longer depends on betterleaks/detect or betterleaks/sources; go list -m all drops github.com/mholt/archives, github.com/google/go-github, tiktoken-go, and expr-lang/expr
- [ ] Secret redaction and rejection behavior (offline rules, inline allow comments ignored, cross-field redaction, overlapping spans, URL dropping, fail-closed errors) passes all existing and added secret tests
- [ ] Before/after binary size, module count, and Shoutrrr transitive-dependency audit findings are recorded in the item notes
- [ ] task ci (including govulncheck and race tests) passes
