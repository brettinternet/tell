---
id: TELL-58
title: Harden shared config allowlist, .git pointer loading, and outbound provider child environments
status: done
type: enhancement
priority: high
labels: [config, security]
created: 2026-12-05T17:42:57Z
updated: 2026-12-05T18:10:10Z
---

## Context

Three trust-boundary hardening gaps exist in Tell's config and subprocess isolation layers:

1. **Shared `tell.yaml` uses a denylist instead of a fail-closed allowlist**:
   - `internal/config/config.go:982` enforces personal-only restrictions via an `if shared` denylist (`switch value.key`).
   - `tell.shared.schema.json` already drifted: its `notify.properties` omits `"desktop": false`, so editors/validators allow `notify.desktop.on_click` in shared `tell.yaml`.
   - New personal-only fields risk silently becoming allowed in untrusted repositories whenever a future change forgets the denylist.
2. **`.git` symlink / untrusted `gitdir:` file loading**:
   - `internal/config/config.go:1099` (`gitCommonDir`) follows `.git` symlinks and parses any `.git` regular file containing `gitdir: ./evil` to load `evil/tell.yaml` as trusted personal repository config.
   - Extracting an untrusted tarball containing `.git` (`gitdir: ./evil`) and `evil/tell.yaml` (with `notify.command` or `notify.desktop.on_click`) can trick Tell into loading attacker-controlled personal config without `--config`.
3. **Outbound credential env vars leak to third-party provider subprocesses**:
   - `internal/config/listen.go:59` (`ChildEnv`) strips only `listen.slack.app_token_env` and `listen.github.secret_env`.
   - Third-party provider subprocesses invoked by `internal/delivery` (`apprise`, `herdr`, `hcom`, `osascript`, `notify-send`, `Tell.app`, `notify.command`) still inherit `pushover.token_env`, `pushover.user_env`, `shoutrrr.urls_env`, and `apprise` step `urls_env` from Tell's environment.

## Scope

- Replace the `if shared` denylist in `internal/config/config.go` with an explicit fail-closed allowlist of permitted shared keys (`timeout`, `apprise.tag`, `apprise.format`). Every other key in shared `tell.yaml` must fail closed as personal-only.
- Add `"desktop": false` under `notify.properties` in `tell.shared.schema.json`, and add a Go test that parses `tell.schema.json` and `tell.shared.schema.json` to assert schema/runtime parity (every key outside the shared allowlist is forbidden in `tell.shared.schema.json`, and shared `tell.yaml` loading rejects every non-allowlisted key).
- Harden `gitCommonDir` in `internal/config/config.go`:
  - Use `os.Lstat` on `.git` and refuse symlinks (skip loading `.git/tell.yaml`).
  - When `.git` is a regular file with `gitdir:`, verify the resolved target is an actual Git directory (contains a valid `HEAD` file, and if `commondir` is present it also resolves to a valid Git common dir with `HEAD`) and refuse targets inside the repository working tree unless they are genuine Git metadata (or refuse relative in-tree non-git directories like `./evil` without real git layout; be careful not to break real git worktrees or submodules!). Document the exact check clearly.
- Add outbound credential stripping for provider subprocesses in `internal/delivery/environment.go` (e.g. a dedicated `cfg.ProviderEnv(env)` method on `config.Config` called by `delivery.childEnv`):
  - Collect all configured outbound secret env var names across `pushover.token_env`, `pushover.user_env`, `shoutrrr.urls_env`, and every `apprise`/`pushover`/`shoutrrr` step across `notify.via` and `notify.levels` (plus inbound Slack/GitHub env vars).
  - Strip all of them from every provider subprocess except keeping an `apprise` step's own `urls_env` only if Apprise reads it? Note: check how `apprise` step `urls_env` works in `internal/delivery/delivery.go` — Tell itself reads `urls_env` in Go and passes URLs or reads env? Verify in code so Apprise never breaks!
  - Keep `listen.routes[].run` (`internal/listen/executor.go:212`) calling `cfg.ChildEnv` (stripping inbound Slack/GitHub secrets) so listener run actions like `ack.sh` can still invoke `tell pushover cancel` if needed, and document this boundary explicitly in `docs/configuration.md` / `docs/design.md`.

## Non-goals

Implementing persistent repository approval (`TELL-32` is archived), changing `--config` explicit-trust semantics, or changing `HERDR_*` origin capture.

## Dependencies

None.

## Modified-file boundaries

internal/config/config.go, internal/config/listen.go, internal/config/config_test.go, internal/config/notify_test.go, internal/delivery/environment.go, internal/delivery/delivery.go (check apprise urls_env usage), internal/delivery/delivery_test.go (or environment_test.go), tell.shared.schema.json, docs/configuration.md, docs/design.md.

## Verification

Unit tests verifying: (1) shared `tell.yaml` rejects every key outside `{timeout, apprise.tag, apprise.format}` and matches `tell.shared.schema.json`; (2) `.git` symlink and fake `.git` file pointing to `./evil` without valid Git structure are ignored, while real git repos and `git worktree` checkouts still load `.git/tell.yaml`; (3) provider subprocesses (`notify.command`, `apprise`, etc.) do not inherit `pushover.token_env`, `pushover.user_env`, `shoutrrr.urls_env`, or step `urls_env`, while `listen.routes[].run` retains documented behavior. Run `go test ./internal/config ./internal/delivery ./internal/listen` and `task ci`.

## Acceptance criteria

- [x] Shared tell.yaml validation uses an explicit fail-closed allowlist ({timeout, apprise.tag, apprise.format}) instead of a denylist; tell.shared.schema.json forbids notify.desktop; a schema/runtime parity test fails if any new schema key drifts
  Evidence: Replaced shared denylist with fail-closed allowlist {timeout, apprise.tag, apprise.format} in internal/config/config.go, added "desktop": false in tell.shared.schema.json, and added TestSharedConfigSchemaRuntimeParity in internal/config/config_test.go (PASS).
- [x] gitCommonDir uses Lstat to refuse .git symlinks and validates .git file gitdir/commondir targets as real Git directories (blocking extracted untrusted gitdir: ./evil trees while preserving real repos and git worktrees); covered by tests
  Evidence: Hardened gitCommonDir with os.Lstat, symlink refusal, in-tree pointer rejection, and HEAD/objects/refs validation in internal/config/config.go; verified with TestGitCommonDirHardening and TestRepositoryPersonalConfig (PASS).
- [x] Third-party provider subprocesses invoked by internal/delivery strip configured outbound secret env vars (pushover token/user, shoutrrr urls_env, step urls_env) in addition to inbound listen secrets, without breaking apprise step urls_env; documented in docs/configuration.md and covered by tests
  Evidence: Added Config.ProviderEnv in internal/config/listen.go and wired internal/delivery/environment.go, delivery.go, and doctor.go to strip inbound+outbound secret env vars while preserving APPRISE_URLS for apprise steps using urls_env and retaining ChildEnv for listen.routes[].run; documented in docs/configuration.md and docs/design.md; verified with TestProviderEnvStripsOutboundAndInboundSecrets and TestProviderSubprocessesStripOutboundSecrets (PASS).
- [x] task ci (including JSON schema validation and tests) passes
  Evidence: Commit 97f7863 merged to main; task ci (gitleaks, govulncheck, gofmt, go vet, staticcheck, git-cliff, go test, go test -race, smoke) and post-merge go test ./internal/config ./internal/delivery PASS.

## Summary

Commit 97f7863 merged to main (worktree tell-58 removed). Hardened shared tell.yaml to a fail-closed allowlist with JSON schema parity test, hardened gitCommonDir against symlinks and untrusted gitdir/commondir pointers, and added Config.ProviderEnv outbound+inbound credential stripping for delivery provider subprocesses while preserving apprise urls_env and listen.routes[].run behavior. Verified with task ci and post-merge tests.
