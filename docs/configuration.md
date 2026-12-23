# Configuration

Inspection (`tell`, `tell config`, `tell config check`, `tell doctor`,
`tell targets`) never sends a message.

## Sources

Lowest to highest priority:

| # | Source | Routing allowed? |
| --- | --- | --- |
| 1 | built-in defaults | — |
| 2 | `$XDG_CONFIG_HOME/tell/config.yaml`, else `~/.config/tell/config.yaml` | yes |
| 3 | `tell.yaml` (shared, committed) | no |
| 4 | `.git/tell.yaml` (personal, this repository) | yes |
| 5 | `TELL_*` environment | yes |
| 6 | flags | yes |

Settings merge by field. `notify.command`, `notify.desktop.on_click`, list-valued `notify.via`, and
`listen.routes` replace lower values whole. `notify.levels` merges by level;
each level replaces the lower one whole.

`.git/tell.yaml` lives in the common Git directory, so linked worktrees share
it and clones cannot supply it. Tell resolves `.git` and `commondir` pointer
files itself; it never runs `git` or reads `GIT_DIR`. Symlinks at `.git` or its
targets are ignored, and `.git` pointer files must resolve outside the working
tree to real Git directories (`HEAD`, plus `objects/` and `refs/` on the common
directory).

`-c FILE` / `--config FILE` / `TELL_CONFIG` replaces every automatic file. The
file must exist and is trusted as personal. Defaults, environment, and flags
still apply; HOME is not needed.

Missing files are skipped. Unreadable, dangling, directory, or malformed files
are errors even when a higher layer overrides them. There is no system layer.

```console
$ tell config
Project: /Users/me/dev/app
Files (low → high precedence):
  /Users/me/.config/tell/config.yaml
  /Users/me/dev/app/tell.yaml

KEY                VALUE           ORIGIN
apprise.tag        project-alerts  /Users/me/dev/app/tell.yaml
notify.command     [configured]    /Users/me/.config/tell/config.yaml
notify.via         command         /Users/me/.config/tell/config.yaml
timeout            10s             default
...
```

Origins are `default`, a file path, `env NAME`, or `flag --name`.

### Personal routing

Shared `tell.yaml` uses a fail-closed allowlist: only `version`, `timeout`,
`apprise.tag`, and `apprise.format` are allowed. Every other key — including
`notify.via`, `notify.levels`, `notify.fallback_on`, `notify.fallback_notice`,
`notify.command`, `notify.desktop.on_click`, `apprise.config`,
`shoutrrr.urls_env`, the whole `pushover` and `inbox` blocks, `imessage.to`, `herdr.session`,
`send.via`, `send.to`, `send.from`, `secrets.policy`, `mcp.agent_targets`, and
the whole `listen` block — is rejected even if a higher layer overrides it.

```console
$ tell config check
tell: config /Users/me/dev/app/tell.yaml:3: notify.via is personal routing; set it in user config, .git/tell.yaml, --config, environment, or flags instead of shared tell.yaml
```

#### MCP agent target overrides

`mcp.agent_targets` (default `false`; `TELL_MCP_AGENT_TARGETS`,
`--mcp-agent-targets`) lets MCP agents choose:

| Agents may choose | Agents never choose |
| --- | --- |
| notify route (one route, disables the cascade) | `notify.command` |
| Herdr session, Apprise config/tag/format (applied to matching steps) | `send.from` |
| send route and one exact recipient | `timeout`, `secrets.policy` |

`tell mcp --mcp-agent-targets=false` revokes it for one server process.

### Paths

```yaml
# ~/.config/tell/config.yaml
apprise:
  config: ../apprise/apprise.yaml   # → ~/.config/apprise/apprise.yaml
```

YAML paths, including cascade step `config`, resolve relative to their file.
Flag and environment paths resolve relative to the current directory. Nothing
is expanded (`~`, variables, shell). `notify.command` argv is literal; see
[command delivery](design.md#command-delivery). `XDG_CONFIG_HOME` must be
absolute.

### Notify cascade

```yaml
notify:
  via:
    - apprise: {tag: phone}
    - apprise: {tag: chat}
    - desktop
  fallback_on: [not_sent]    # default; add failed to opt in
  fallback_notice: title
```

A higher-layer string `via` replaces a lower cascade with its `fallback_on`
and `fallback_notice`. `--via`, `TELL_NOTIFY_VIA`, and MCP `via` select one
route. See [fallback cascades](design.md#notify-fallback-cascades).

### Notify levels

```yaml
notify:
  via: desktop
  levels:
    low: stderr
    critical: [alert, desktop]
  fallback_on: [not_sent]
```

`notify --level`, `run --level`, and MCP `level` pick `notify.levels[level]`;
`normal` and unmapped levels use `notify.via`. A one-shot via wins over the
level. Level steps take the same provider blocks, overrides, `fallback_on`, and
`fallback_notice` as `notify.via`. `tell doctor --level L` checks that level.
See [notification levels](design.md#notification-levels).

### Inbound listeners

The personal `listen` block configures Slack, GitHub, the loopback HTTP
address, and routes. Keys, validation, and examples are in
[listening](listening.md#configuration); setup is in the README for
[Slack](../README.md#slack-event-capture) and
[GitHub](../README.md#github-repository-webhooks).

### URL opening

`tell open` and Tell.app URL events read the personal `open` block. Herdr focus
links target herdr-core (`herdr-app`) only:

```text
tell://herdr?terminal=t7[&machine=NAME]
https://<focus_host>/focus/herdr?terminal=t7[&machine=NAME]
```

They run `herdr-app do agent.focus --terminal [NAME/]t7`, then on macOS
activate Herdr.app. A missing or invalid `terminal`, any `workspace`, `tab`, or
`pane` parameter, or an unlisted machine is refused.

```yaml
open:
  herdr:
    focus_host: inbox.example.com   # enables the https form
    machines: [dev-a]               # remote names links may use; local needs none
    app: dev.herdr.app              # macOS bundle ID (default)
```

## Project discovery

`-C DIR`, `--project DIR`, or `TELL_PROJECT` selects exactly that directory.
Otherwise Tell walks up to the nearest directory containing `tell.yaml` or
`.git`, else uses the current directory. Symlinks are resolved; `--config`
does not change the project; no repository code runs.

## Settings

| YAML | Default | Environment | Flag |
| --- | --- | --- | --- |
| `timeout` | `10s` | `TELL_TIMEOUT` | `--timeout` |
| `notify.via` | `stderr` | `TELL_NOTIFY_VIA` | `--via` |
| `notify.levels.low`, `.high`, `.critical` | — | — | — |
| `notify.fallback_on` | `[not_sent]` | — | — |
| `notify.fallback_notice` | `none` | — | — |
| `notify.command` | — | — | — |
| `notify.desktop.on_click` | — | — | — |
| `secrets.policy` | `redact` | — | — |
| `apprise.config` | — | `TELL_APPRISE_CONFIG` | `--apprise-config` |
| `apprise.tag` | — | `TELL_APPRISE_TAG` | `--apprise-tag` |
| `apprise.format` | — | `TELL_APPRISE_FORMAT` | `--apprise-format` |
| `shoutrrr.urls_env` | — | `TELL_SHOUTRRR_URLS_ENV` | `--shoutrrr-urls-env` |
| `pushover.priority` | Pushover normal | `TELL_PUSHOVER_PRIORITY` | `--pushover-priority` |
| `pushover.token_env`, `.user_env`, `.retry`, `.expire`, `.device` | — | — | — |
| `inbox.url`, `.url_env`, `.token_env`, `.machine`, `.urgency` | — | — | — |
| `imessage.to` | — | `TELL_IMESSAGE_TO` | `--imessage-to` |
| `herdr.session` | — | `TELL_HERDR_SESSION` | `--herdr-session` |
| `send.via` | — | `TELL_SEND_VIA` | `--send-via` |
| `send.to` | — | `TELL_SEND_TO` | `--to` |
| `send.from` | `tell-automation` | `TELL_SEND_FROM` | `--from` |
| `listen.slack.app_token_env` | — | — | — |
| `listen.github.secret_env` | — | — | — |
| `listen.github.repository_ids` | — | — | — |
| `listen.pushover.callback_secret_env` | — | — | — |
| `listen.http.addr` | `127.0.0.1:8787` | — | — |
| `listen.routes` | — | — | — |
| `mcp.agent_targets` | `false` | `TELL_MCP_AGENT_TARGETS` | `--mcp-agent-targets` |

```yaml
# personal config (never tell.yaml)
version: 1
timeout: 10s
notify:
  via: apprise
apprise:
  config: ../apprise/apprise.yaml
  tag: project-alerts
  format: markdown
herdr:
  session: main
send:
  via: hcom
  to: reviewer
  from: tell-automation
```

| Field | Accepts |
| --- | --- |
| `timeout` | positive Go duration (`0s` refused) |
| `notify.via` | `stderr`, `desktop`, `alert`, `apprise`, `shoutrrr`, `pushover`, `inbox`, `imessage`, `command`, `herdr`, or a nonempty list of those names, `apprise: {config, tag, format, urls_env}`, `shoutrrr: {urls_env}`, `pushover: {token_env, user_env, priority, retry, expire, device}`, `inbox: {url, url_env, token_env, machine, urgency}`, `imessage: {to}`, `herdr: {session}`, and `alert: {wait}` steps (positive Go duration, default `2m`) |
| `notify.levels` | map of `low`, `high`, `critical` to a `notify.via` value; `normal` is rejected (set `notify.via`) |
| `notify.fallback_on` | nonempty subset of `not_sent`, `failed`; cascade only |
| `notify.fallback_notice` | `none` or `title` (prefix later titles with the first step's label and reason); cascade only |
| `notify.command` | nonempty argv list; nonblank executable; no NUL |
| `notify.desktop.on_click` | as `notify.command`; replaces the default [click action](design.md#click-actions) when Tell.app is installed |
| `secrets.policy` | `redact` (`[REDACTED]`) or `reject` (exit 1, `secret_detected`) |
| `apprise.config` | local file path, not a URL; Tell never opens it |
| `apprise.tag` | one Apprise tag expression |
| `apprise.format` | `text`, `markdown`, `html` |
| `shoutrrr.urls_env` | environment variable name; required for the `shoutrrr` route unless each step sets `urls_env` |
| `pushover.token_env`, `pushover.user_env` | environment variable names holding the app token and user/group key; required for the `pushover` route unless each step sets them |
| `pushover.priority` | `lowest`, `low`, `normal`, `high`, `emergency`; default is Pushover's normal. The flag or environment variable overrides every `pushover` step's priority |
| `pushover.retry`, `pushover.expire` | whole-second Go durations, required for `emergency`: retry ≥ `30s`, expire ≤ `3h` |
| `pushover.device` | comma-separated device names; default all devices |
| `inbox.url`, `inbox.url_env` | mutually exclusive Agent Inbox base URL or full `/v1/events` URL (`http`/`https`, no credentials, query, or fragment), or an environment variable name holding it; required for `inbox` unless each step sets one |
| `inbox.token_env` | environment variable name holding the Agent Inbox bearer token; required for `inbox` unless each step sets it |
| `inbox.machine` | optional Herdr origin machine label (`[A-Za-z0-9._-]{1,64}`, default `local` when inside Herdr) |
| `inbox.urgency` | optional urgency override (`low`, `normal`, `high`); otherwise derived from `--level` |
| `imessage.to` | one E.164 phone number (`+15551234567`) or Apple ID email; required for the `imessage` route unless each step sets `to` |
| `herdr.session` | existing session name; `default` for the default session |
| `send.via` | `hcom` or `herdr`; no default |
| `send.to` | one exact hcom name (no `@`) or Herdr agent name/pane ID |
| `send.from` | ≤64 ASCII letters, digits, `_`, `-`; not starting with `-` |
| `mcp.agent_targets` | `true` or `false` |

Step options override top-level provider settings; flag and environment
selectors override every matching step.

`send.to` refuses whitespace, lists, wildcards, tag selectors ending in `-`,
remote hcom targets, and `self`. There is no broadcast or send fallback.

Apprise `urls_env` names a variable holding URLs. Tell passes its value only
as the child's `APPRISE_URLS`, never in argv or output; unset or empty is
`not_sent/missing_urls`. It cannot combine with an effective `config` or `tag`.
Any tagged Apprise step, including single-route `notify.via: apprise`, removes
inherited `APPRISE_URLS` so the tag is honored.

Shoutrrr `urls_env` names a variable holding whitespace-separated
[Shoutrrr URLs](https://github.com/nicholas-fedor/shoutrrr); a step's value
overrides `shoutrrr.urls_env`. Tell reads it at send time and never prints it;
unset or empty is `not_sent/missing_urls`, and an unparsable URL or unknown
service is `not_sent/invalid_config`.

Pushover is one of the routes whose credentials Tell reads directly, because
the receipt and cancel-by-tag API need a direct call ([why](design.md#pushover-delivery)).
Only the variable names appear in config, and only in personal files; a
step's options override the top-level `pushover` block. Unset or empty
variables are `not_sent/invalid_config`; doctor reports `missing_credentials`
or `invalid_credentials` (not 30 letters and digits).

Agent Inbox (`inbox`) also reads its bearer token from `inbox.token_env` (and
optionally its endpoint URL from `inbox.url_env`, mutually exclusive with
`inbox.url`) in personal config only ([details](design.md#agent-inbox-delivery)).
Step options override top-level `inbox` settings; a step with `url` or `url_env`
does not inherit the opposite top-level field. When the Agent Inbox service runs
on the same host and calls `tell notify` to reach you, configure that service
with a separate human-only `TELL_CONFIG` so alerts do not loop back into `inbox`.

iMessage `to` is the recipient handle; a step's value overrides `imessage.to`.
It is personal routing, so shared `tell.yaml` rejects it, and a missing or
malformed handle is a config error before Messages runs. Diagnostics never
print it.

Omit optional keys rather than setting them empty (`send.to` excepted).
Provider URLs and credentials are never accepted; keep them with the provider
(Pushover keeps them in environment variables you name).
Removed settings are rejected: `notify.via: stdout`, `hcom.to`, `TELL_HCOM_TO`
(use `send.to`, `TELL_SEND_TO`).

Third-party delivery provider subprocesses (`apprise`, `herdr`, `hcom`,
`osascript`, `notify-send`, `Tell.app`, `notify.command`, and `doctor` probes)
strip all configured inbound and outbound credential variables
(`listen.slack.app_token_env`, `listen.github.secret_env`,
`listen.pushover.callback_secret_env`, `pushover.token_env`,
`pushover.user_env`, `inbox.token_env`, `shoutrrr.urls_env`, and per-step `urls_env`, `token_env`,
and `user_env` across `notify.via` and `notify.levels`), passing `APPRISE_URLS`
only to an Apprise step that explicitly selects it. Listener `listen.routes[].run`
commands strip only inbound listener credentials so run actions can still invoke
follow-up commands such as `tell pushover cancel`.

## Invocation flags

| Scope | Flags |
| --- | --- |
| global (before the command) | `-C`/`--project`, `-c`/`--config`, `-j`/`--json`, `--no-color`, `--timeout`, `-h`, `-v` |
| `notify` | `--via`, `--level`, `--apprise-config`, `--apprise-tag`, `--apprise-format`, `--shoutrrr-urls-env`, `--imessage-to`, `--herdr-session`, `-t`/`--title`, `-n`/`--type`, `--url`, `--pushover-tag`, `--pushover-callback` |
| `run` | `--via`, `--level`, `--apprise-config`, `--apprise-tag`, `--apprise-format`, `--shoutrrr-urls-env`, `--imessage-to`, `--herdr-session`, `-t`/`--title`; flags end at the command |
| `pushover` | `status RECEIPT`; `cancel --tag TAG`; bare inspects only |
| `send` | `--send-via`, `--to`, `--from`, `--herdr-session`, `-i`/`--intent` |
| `targets` | `--send-via`, `--herdr-session` |
| `doctor`, `config [show\|check]`, `mcp` | every setting flag above; `doctor` also takes `--level` |
| `listen` | `--all`, `--print`, `--dry-run`, `--events`; sources `slack`, `github` |
| `init` | `-u`/`--user` or `-l`/`--local`; rejects `--config`, `--timeout`, and setting flags |

```sh
tell notify --title "CI" --type failure "Tests failed"   # info|success|warning|failure
tell notify Build finished                               # sends "Build finished"
tell notify - < message.txt                              # stdin only for a lone -
tell notify --url "$RUN_URL" "Nightly failed"            # http(s) link; see design.md#links
tell notify -- --not-a-flag                              # -- before flag-like text
tell run -t Tests -- go test ./...                       # type from the exit status
tell send --intent request "Triage PRs"                  # inform (default) | request
tell send --send-via herdr --to reviewer "..."           # --via is notify-only
tell --via desktop doctor                                # rejected: routing flag before command
```

`--pushover-tag TAG` and `--pushover-callback URL` apply only to an effective
`pushover` step with `priority: emergency`; otherwise they are usage errors
(exit 2). Tell passes the callback URL literally and never prints it.

No message arguments is a usage error (exit 2), even with piped stdin. A `-`
among other words is literal. Empty messages are refused. Desktop, Herdr, and
Apprise receive the body in argv, visible to local process inspection; see
[message preparation](design.md#message-preparation).

## Route readiness

`tell doctor` checks without sending, starting services, or repairing. Run it
as the real caller, with the same environment.

```console
$ tell doctor
desktop (selected): ready; presence: attended; provider: tell-app; permission: authorized
apprise: not ready
  apprise was not found on PATH; install it or choose another route

$ tell --json doctor
{"schema_version":1,"selected":"stderr","ready":true,"routes":[{"route":"stderr","ready":true,"reason":"ready"}]}
```

It checks each selected notify step, other explicitly configured routes
(Apprise settings, `shoutrrr.urls_env`, `pushover`, `inbox`, `imessage.to`, `herdr.session`, `notify.command`), and the send route when
`send.via`/`send.to` are set. Defaults alone add nothing; use
`tell doctor --via desktop` to check desktop.

| Route | Check | Does not verify |
| --- | --- | --- |
| stderr | nothing | — |
| desktop | provider (`tell-app` when [Tell.app](design.md#desktop-delivery) is found, else `osascript` or `notify-send` on PATH); Tell.app notification `permission` (`denied` is `permission_denied`); screen unlocked and session active ([presence](design.md#desktop-delivery)), unknown counts as ready | osascript permissions, D-Bus, Focus/Do Not Disturb, display sleep, banners |
| alert | as desktop; on Linux also `gdbus` and `notify-send --version` 0.7.10+ (`unsupported_provider_version`) | GUI session reachability (ssh), D-Bus action support |
| command | executable resolves; never run | interpreter, its config |
| apprise | `apprise --dry-run` matches ≥1 service | credentials, reachability |
| shoutrrr | URL variable is set and every URL parses to a known service | credentials, reachability |
| pushover | token and user key variables are set and 30 letters and digits; no network | that Pushover accepts them |
| inbox | `url` or `url_env` is a valid http(s) URL without credentials/query/fragment and `token_env` is set without controls; no network | server reachability, token validity |
| imessage | macOS, `osascript`, an enabled iMessage account, Automation allowed (reads accounts; may open Messages) | recipient reachability |
| herdr | `herdr session list --json` shows the session running | — |
| send/hcom | `hcom list --json` has one exact active name | — |
| send/herdr | `herdr agent get` reports idle or done | state at send time |

| Exit | Meaning |
| --- | --- |
| 0 | at least one notify step and any configured send route are ready |
| 1 | none ready, or config/output failed |
| 2 | usage error |

Reasons include `missing_config`, `missing_urls`, `busy` (working/unknown
agent), `blocked` (dialog), and `unattended` (desktop or alert, locked or inactive).
Probes use the configured timeout, cap output at 1 MiB, fail closed on
malformed output (except desktop presence, which fails open), strip `HERDR_*` and `HC_*`,
and never print URLs, config, or provider output. JSON adds ordered `steps`,
`selected_send`, Apprise `services`, desktop and alert `presence`, and desktop `provider` and `permission`.

## Editor schemas

`tell init` adds a schema hint to new files. For existing files:

```yaml
# tell.yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/brettinternet/tell/main/tell.shared.schema.json
```

```yaml
# user config, .git/tell.yaml, or --config file
# yaml-language-server: $schema=https://raw.githubusercontent.com/brettinternet/tell/main/tell.schema.json
```

The [shared schema](../tell.shared.schema.json) rejects personal fields; the
[personal schema](../tell.schema.json) accepts everything. Replace `main` with a
commit SHA to pin. Use the comment, not a `$schema` key. Schemas assist
editors; `tell config check` remains authoritative (duplicate keys, anchors,
size, duration overflow, precedence).

## Strict YAML

One document, one mapping. Rejected: unknown or duplicate keys, aliases,
anchors, merge keys, nulls, wrong types, dotted keys, unsupported versions,
files over 1 MiB. Empty or comment-only files are empty layers. `version`
defaults to 1. Errors name the source, field, and line, never the value.

## Inspection output

```console
$ tell --json config check
{"config":{"project":"/Users/me/dev/app","timeout":"10s","notify":{"via":"stderr"},...,"origins":{...}},"schema_version":1,"valid":true}

$ tell --json --timeout 0s config check; echo $?
{"error":{"code":"config","message":"--timeout: timeout must be a positive Go duration, such as 10s"},"schema_version":1}
1
```

`--json` prints one stdout object with `schema_version: 1`; help, version, and
completion stay text. Exit 0 success, 1 config/I/O, 2 usage. Human output
quotes values so terminal escapes are inert. `notify.command` and `notify.desktop.on_click` show as
`[configured]` (omitted in JSON); `urls_env` shows only the variable name.
Delivery uses its own [outcomes](design.md#outcomes).

### Terminal styling

| Style | Used for |
| --- | --- |
| bold | headings, labels |
| green | ready, accepted |
| yellow | warnings, uncertain |
| red | errors, selected route not ready |
| default | values, paths, unavailable optional routes |

Each stream is checked separately; pipes and files get no ANSI. `--no-color`,
nonempty `NO_COLOR` (even `0`), or `TERM=dumb` disables color and bold;
`--no-color=false` does not override environment opt-outs. JSON, MCP,
completions, and message bodies are never styled. Text carries meaning without
color.

## Initialization

| Command | Creates | Mode |
| --- | --- | --- |
| `tell init` | `tell.yaml` (shared fields) | default |
| `tell init -u` | user config, with parent dirs (personal routing; desktop if ready) | 0600 |
| `tell init -l` | `tell.yaml` in the common Git directory (personal routing) | 0600 |

```console
$ tell init
Created "/Users/me/dev/app/tell.yaml"
Next: commit tell.yaml. Run tell init --user to configure personal routing.

$ tell init
Kept existing "/Users/me/dev/app/tell.yaml" (not overwritten)
Next: commit tell.yaml. Run tell init --user to configure personal routing.

$ tell init --user
Created "/Users/me/.config/tell/config.yaml"
Next: tell notify hi shows a desktop banner; tell doctor checks routes.

$ tell init --user   # desktop not ready
Created "/Users/me/.config/tell/config.yaml"
Next: desktop is not ready (osascript was not found on PATH; install it or choose another route); set notify.via in this file, then run tell doctor.
```

A new user config sets `notify.via: desktop` when the desktop route passes the
same read-only check as `tell doctor --via desktop`; a locked screen still
counts as ready. Otherwise `notify.via` stays commented. Init sends nothing,
probes no other route, and `--local` never probes.

Existing files are kept byte-for-byte; symlinks and directories are refused.
`--local` fails outside a Git checkout; `--user` cannot combine with `--local`
or `--project`. Init never edits `.gitignore` or reads provider config.
