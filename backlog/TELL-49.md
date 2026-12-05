---
id: TELL-49
title: Suggest corrections for mistyped config keys, values, and flags
status: done
type: feature
priority: medium
labels: [cli, config]
created: 2026-11-17T19:51:46Z
updated: 2026-11-17T20:00:02Z
---

## Context

Strict config and flags are right, but typos stop with no hint:

```text
tell: config typo.yaml: line 3: unknown field "notify.vai"
tell: config typo2.yaml:3: notify.via must be stderr, desktop, alert, ...    # for "dekstop"
tell: flag provided but not defined: -vai; run tell notify --help
```

Mistyped root commands already get suggestions (TELL-16, `urfave.SuggestCommand`).

## Scope

- Append `did you mean "X"?` when exactly one close candidate exists (small edit distance) for unknown YAML keys (against the valid keys at that path), enum values (for example `notify.via`, `send.via`, notify type, send intent), and unknown flags of the invoked command (urfave `SuggestFlag`).
- Suggest only names from the schema; never echo the typed value beyond what the error already shows.
- Exit codes and error codes are unchanged.

## Non-goals

Auto-correction, suggestions for free-form values (paths, recipients, tags, URLs), and changes to command suggestions.

## Dependencies

None. Related: TELL-16.

## Modified-file boundaries

internal/config/yaml.go, internal/config/config.go (enum validation), internal/cli/cli.go (flag errors), existing tests in internal/config and internal/cli.

## Verification

Built-binary checks of the three errors above; `task ci`.

## Acceptance criteria

- [x] notify.vai suggests notify.via, notify.via dekstop suggests desktop, and tell notify --vai suggests --via, with exit codes unchanged (1 config, 2 usage); covered by tests
  Evidence: Built binary: notify.vai -> 'did you mean "notify.via"?', notify.via dekstop -> 'did you mean "desktop"?' (exit 1); notify --vai -> 'did you mean "--via"?' (exit 2). Tests: TestTypoSuggestions (internal/config), TestActionableErrors (internal/cli).
- [x] Distant typos and free-form values get no suggestion, and suggestions never echo the typed value; covered by tests
  Evidence: TestTypoSuggestions: distant key/value and free-form imessage.to get no suggestion; values never appear in errors. TestActionableErrors: --qqqqq no suggestion; --type <message> stays [message omitted]. Closest only returns schema candidates; single-rune candidates excluded.
- [x] task ci passes
  Evidence: task ci exit 0 on 831041f (rebased on c3b44a8): vet, staticcheck, govulncheck, tests, race, smoke, integration.

## Summary

Added config.Closest/DidYouMean (OSA edit distance, unique match, <=1 edit per 3 runes, max 2). Unknown YAML keys (via a single fields schema table), route/action/step option keys, enum values (notify.via, send.via, secrets.policy, fallback_notice, apprise.format, pushover priority/options, listen route notify type/via and send via/intent), CLI --type/--intent, and unknown flags now append did-you-mean. Exit codes unchanged. Commit 831041f fast-forwarded to main. Review: one pass; fixed single-rune false suggestions.
