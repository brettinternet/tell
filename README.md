# Tell

[![CI](https://github.com/brettinternet/tell/actions/workflows/ci.yaml/badge.svg)](https://github.com/brettinternet/tell/actions/workflows/ci.yaml)

Send one notification to a person, or one message to an agent, then exit.

```sh
tell notify "Build finished"                               # person: stderr, desktop, alert, Apprise, Shoutrrr, Pushover, iMessage, Herdr, or your command
tell run go test ./...                                     # person, when the command finishes
tell send --intent request "Triage PRs; report blockers"   # agent: hcom mailbox or idle Herdr pane
tell listen slack github pushover                          # foreground: route Slack/GitHub/Pushover events to actions
```

| Who | Owns |
| --- | --- |
| Your scheduler (cron, launchd, CI, Noon) | schedules, retries, history |
| Your scripts | what is worth saying |
| Tell | routing one message and reporting what happened |

Tell has no daemon, durable queue, database, or same-route retries.

## Installation

```sh
brew trust --formula brettinternet/tap/tell
brew install brettinternet/tap/tell
# or
mise use -g github:brettinternet/tell@latest
```

Or download `tell-vX.Y.Z-{macos,linux}-{arm64,x64}.tar.gz` and `checksums.txt`
from [Releases](https://github.com/brettinternet/tell/releases):

```sh
grep '  tell-vX.Y.Z-macos-arm64.tar.gz$' checksums.txt | shasum -a 256 -c -
tar -xzf tell-vX.Y.Z-macos-arm64.tar.gz
install -m 755 bin/tell ~/.local/bin/tell
ditto Tell.app ~/Applications/Tell.app   # macOS only
tell --version   # tell 0.18.2 (47b389f, built 2026-10-16T21:43:17Z)
```

Checksums detect corruption, not publisher identity. On macOS, `bin/tell` and
Tell.app are Developer ID signed and notarized. Windows is not supported.

macOS archives include Tell.app, which posts desktop notifications as **Tell**
with [click actions](docs/design.md#click-actions). Homebrew and mise keep it
beside `tell`, where Tell finds it; the first notification asks for permission.

Optional routes need their own executable on PATH:

| Route | Needs |
| --- | --- |
| stderr | nothing |
| desktop | Tell.app or `osascript` (macOS), or `notify-send` + desktop D-Bus (Linux; `task linux:install` adds click actions on GNOME) |
| alert | `osascript` (macOS) or `notify-send` 0.7.10+ and `gdbus` (Linux) |
| apprise | `apprise` and its own config |
| shoutrrr | nothing (built in); URLs in an env var you name |
| pushover | nothing (built in); token and user key in env vars you name |
| inbox | nothing (built in); URL (or URL env var) and bearer token env var in personal config |
| imessage | macOS Messages signed in to iMessage; `osascript` |
| herdr | `herdr` and a running session |
| hcom | `hcom` and a participating recipient |
| command, listener `run` | your executable |

See the [compatibility promise](docs/design.md#compatibility).

## Build

```sh
mise trust
task init
task cli:build   # → bin/tell (version "dev"; see docs/development.md#release-packaging)
```

## Quick tour

Bare `tell` only inspects; it never sends or runs providers.

```console
$ tell
Project: /Users/me/dev/app
Config files:
  none
Notify: stderr (default)
Send: not configured

Next: tell notify "hello" · tell doctor · tell init · tell --help
```

The default route writes to stderr, leaving stdout for your script:

```console
$ tell notify Build finished                  # arguments join with single spaces
Build finished

$ tell --json notify --type success "Build finished"
Build finished
{"outcome":"accepted","redactions":0,"route":"stderr","schema_version":1}

$ printf 'Build finished' | tell notify -     # stdin only for a lone -
```

Secrets are redacted before delivery:

```console
$ tell --json notify "key $AWS_ACCESS_KEY_ID done"
key [REDACTED] done
{"outcome":"accepted","redactions":1,"route":"stderr","schema_version":1}
```

Check routes without sending:

```console
$ tell doctor
desktop (selected): ready; presence: attended; provider: tell-app; permission: authorized
apprise: not ready
  apprise was not found on PATH; install it or choose another route
```

Personal config routes to desktop banners when `tell doctor --via desktop`
would pass; otherwise `notify.via` stays commented and the next step says why:

```console
$ tell init --user
Created "/Users/me/.config/tell/config.yaml"
Next: tell notify hi shows a desktop banner; tell doctor checks routes.
```

## Configure

```sh
tell init           # tell.yaml: shared, committed
tell init --user    # ~/.config/tell/config.yaml: personal (0600), desktop if ready
tell init --local   # .git/tell.yaml: personal, this repo and its worktrees (0600)
```

Repositories decide what happened; personal config decides where it goes.
Shared `tell.yaml` rejects routing:

```yaml
# tell.yaml
apprise:
  tag: project-alerts
```

```yaml
# ~/.config/tell/config.yaml
notify:
  via: desktop
```

```console
$ tell config check   # with notify.via in tell.yaml
tell: config /Users/me/dev/app/tell.yaml:3: notify.via is personal routing; set it in user config, .git/tell.yaml, --config, environment, or flags instead of shared tell.yaml
```

```text
defaults → user config → tell.yaml → .git/tell.yaml → TELL_* env → flags
```

```sh
TELL_TIMEOUT=5s tell config       # environment
tell --timeout 8s config          # flag beats environment
tell -C ../other-repo config      # pick the project
tell --config ./ci.yaml config    # only this file (plus env and flags)
tell doctor --via desktop         # routing flags go after the command
```

See [configuration](docs/configuration.md) for every key and flag, and
[editor schemas](docs/configuration.md#editor-schemas).

## Notification routes

| Route | Example |
| --- | --- |
| stderr (default) | `tell notify "Done"` |
| desktop | `tell notify --via desktop "Done"` (exits 3, `not_sent/unattended`, when the screen is locked; with Tell.app or the GNOME click helper, a click returns to the [origin](docs/design.md#click-actions) terminal and Herdr tab) |
| alert | `tell notify --via alert "Disk full"` (waits up to 2m for Acknowledge; exits 0 only if clicked) |
| apprise | `tell notify --via apprise --apprise-tag phone "Done"` |
| shoutrrr | `PHONE_URLS='ntfy://ntfy.sh/topic' tell notify --via shoutrrr --shoutrrr-urls-env PHONE_URLS "Done"` |
| pushover | `tell --json notify --via pushover --pushover-tag inc-1 "Disk full"` (emergency priority returns a `receipt`) |
| inbox | `tell notify --via inbox --level high "Tests failed"` (authenticated `POST /v1/events` with automatic Herdr origin coordinates) |
| imessage | `tell notify --via imessage --imessage-to +15551234567 "Done"` |
| herdr | `tell notify --via herdr --herdr-session work "Done"` |
| command | `tell notify --via command "Done"` |

`-t`/`--title` defaults to the project directory name; `-n`/`--type` is
`info`, `success`, `warning`, or `failure`. `--url` links an http or https URL:
clicking a Tell.app or GNOME notification opens it, Pushover sends it as its native
link, and other routes add it as the last body line.

```sh
tell notify --type failure --url "$RUN_URL" "Nightly failed"
```

The command route runs your executable with the body on stdin:

```yaml
notify:
  via: command
  command: [/Users/me/.local/bin/tell-speak]
```

```sh
#!/bin/sh
# also gets TELL_TITLE, TELL_TYPE, TELL_PROJECT, TELL_URL
exec /usr/bin/say -f -
```

### Run a command, then notify

`tell run` runs one command in the foreground and notifies when it exits. The
command keeps the terminal, environment, and directory; Tell exits with its
status (128+N when killed by signal N).

```sh
tell run go test ./...                     # notifies "go test ./... finished in 1m24s" (success)
tell run --via desktop -t CI -- make test  # flags after the command belong to it
```

Ctrl-C stops the command without notifying. SIGTERM and SIGHUP sent to Tell
are forwarded, and the resulting exit is notified. A command that cannot start
exits 127 (not found) or 126 and sends nothing. Delivery problems print one line
on stderr and never change the exit status. `--json` is a usage error: stdout
belongs to the command.

### Pushover receipts

The `pushover` route calls the Pushover API directly. Its token and user key
stay in environment variables named in personal config (never shared
`tell.yaml`):

```yaml
pushover: {token_env: PUSHOVER_TOKEN, user_env: PUSHOVER_USER, priority: emergency, retry: 2m, expire: 1h}
```

```sh
tell --json notify --via pushover --pushover-tag inc-1 "Disk full"   # {"outcome":"accepted","receipt":"…",…}
tell notify --via pushover --pushover-priority high "Deploy stuck"   # one-call priority override
tell pushover status RECEIPT     # one request; exit 0 acknowledged, 3 not yet
tell pushover cancel --tag inc-1 # stop the repeating alert
```

Emergency alerts repeat on the phone until acknowledged or expired; Tell never
waits or polls. See [escalation](examples/escalate/README.md).

### Agent Inbox

The `inbox` route sends one-shot authenticated `POST /v1/events` JSON payloads
to an Agent Inbox server, automatically attaching `herdr` origin coordinates
(`machine`, `workspace_id`, `pane_id`, optional `agent`) when invoked inside
Herdr:

```yaml
# ~/.config/tell/config.yaml
notify:
  via: [inbox, pushover]
inbox:
  url: http://127.0.0.1:8766   # or url_env: AGENT_INBOX_URL (mutually exclusive)
  token_env: AGENT_INBOX_TOKEN
  machine: baja                # optional; defaults to local inside Herdr
```

If the Agent Inbox host itself invokes `tell notify` to reach you (for example
through `TellNotifier`), run it with a dedicated human-only `TELL_CONFIG`
(such as desktop/Pushover) so outbound alerts do not loop back into `inbox`.

### Ordered notify fallback

A list tries routes in order:

```yaml
notify:
  via:
    - apprise: {tag: phone}
    - apprise: {urls_env: TELL_CHAT_APPRISE_URLS}   # URLs stay in the environment
    - shoutrrr: {urls_env: PHONE_SHOUTRRR_URLS}     # built in; works without Apprise
    - imessage: {to: "+15551234567"}              # macOS Messages; no extra account
    - desktop
  fallback_notice: title    # later titles name the failed first step
```

| Step outcome | Cascade |
| --- | --- |
| accepted | stops |
| not_sent | advances |
| failed | stops unless `fallback_on: [not_sent, failed]` |
| uncertain | always stops; it may have arrived |

One `--timeout` covers the whole cascade; an alert's wait is extra time on
top of it, so `[alert, apprise]` still reaches the phone. `--via` or `TELL_NOTIFY_VIA` picks a
single route. `send` has no fallback: two agents doing the same work is worse
than none. Details: [fallback](docs/design.md#notify-fallback-cascades),
[examples](examples/fallback/README.md), [desktop](docs/design.md#desktop-delivery),
[alert](docs/design.md#alert-delivery),
[Pushover](docs/design.md#pushover-delivery), [Herdr](docs/design.md#herdr-delivery), [command](docs/design.md#command-delivery),
[escalation](examples/escalate/README.md).

### Notification levels

`--level low|normal|high|critical` (default `normal`) lets the caller state
urgency while personal config chooses where each level goes:

```yaml
notify:
  via: desktop                     # normal, and any unmapped level
  levels:
    low: stderr
    critical: [alert, desktop]
```

```sh
tell notify --level critical "Production is down"
tell run --level high -- make deploy
tell doctor --level critical     # checks that level's steps
```

`--via`, `TELL_NOTIFY_VIA`, and MCP `via` still win over a level. MCP `notify`
accepts `level` too. Details: [levels](docs/design.md#notification-levels).

## Agent messages

```yaml
send:
  via: hcom        # or herdr (also needs herdr.session)
  to: reviewer
```

```console
$ tell send "Tests failed; see noon logs 42"
tell send: route="hcom" recipient="reviewer" intent="inform" outcome=accepted

$ tell send hi        # unconfigured
tell send: route="" recipient="" intent="inform" outcome=not_sent reason=missing_route
tell send: choose send.via in personal config, --send-via, or TELL_SEND_VIA (hcom or herdr)
```

To pick `send.to`, list the recipients the configured route accepts. `targets`
is read-only and never chooses for you; `send` still needs one explicit
recipient. Unnamed Herdr agents are listed by pane ID.

```console
$ tell targets --send-via herdr --herdr-session default
TO        KIND    STATUS   READY
reviewer  claude  idle     yes
w1:p2     pi      working  no
```

hcom queues for the agent's next hook. Herdr types a turn only into an idle
agent, but the agent can start working between check and prompt; use hcom when
interruption matters. Accepted means dispatched, not done.
See [agent delivery](docs/design.md#agent-delivery).

## MCP server

`tell mcp` serves `notify`, `send`, and read-only `doctor` (with optional `level`) over stdio:

```sh
claude mcp add tell -- tell mcp
codex mcp add tell -- tell mcp
```

Agents use your configured routes and cannot pick destinations. To let them
list recipients with read-only `targets` (supporting optional `via` and
`herdr_session` filters) and choose among configured routes and one exact
recipient, opt in personally:

```yaml
# ~/.config/tell/config.yaml (never tell.yaml)
mcp:
  agent_targets: true
```

`tell mcp --mcp-agent-targets=false` revokes it for one client. Agents never
choose command executables, `urls_env`, credentials, sender, timeout, or
secret policy. See [MCP](docs/design.md#mcp) and
[the setting](docs/configuration.md#mcp-agent-target-overrides).

## Slack event capture

1. Enable Socket Mode on a Slack app and create an app token with `connections:write`.
2. Subscribe to bot events and scopes (e.g. `channel_created` + `channels:read`), then install the app.
3. Export the token as `TELL_SLACK_APP_TOKEN` and name it in personal config:

```yaml
# ~/.config/tell/config.yaml
listen:
  slack:
    app_token_env: TELL_SLACK_APP_TOKEN     # the variable name, never the token
  routes:
    - name: incident-kickoff
      source: slack
      type: channel_created
      match:
        event.channel.name: {prefix: "inc-"}
      run: [/Users/me/.local/bin/incident-to-noon]   # envelope JSON on stdin
    - name: notify-channel
      source: slack
      type: channel_created
      notify:
        title: "Channel ${data.event.channel.name} created"
        message: "Slack event ${id}"
```

```sh
tell listen                    # inspect only; no connections
tell listen --dry-run slack    # match and validate; deliver nothing
tell listen slack              # run matching actions
tell listen --print slack      # sensitive NDJSON export; no actions
tell listen --dry-run --events events.ndjson  # test routes against a capture offline
```

Each route has one `run`, `notify`, or inform-only `send` action. Run one
listener per Slack app (Slack splits deliveries across connections). Events
are held only in memory; restart or sleep can lose them. See
[listener examples](examples/listen/README.md) and the
[full contract](docs/listening.md).

## GitHub repository webhooks

```yaml
# ~/.config/tell/config.yaml
listen:
  github:
    secret_env: TELL_GITHUB_WEBHOOK_SECRET
    repository_ids: [123456789]      # numeric repository.id allowlist
  http:
    addr: 127.0.0.1:8787             # loopback only
  routes:
    - name: opened-pr
      source: github
      type: pull_request
      match: {action: opened}
      run: [/Users/me/.local/bin/handle-pr-event]
```

Run a named Cloudflare Tunnel yourself, forwarding only `/github`:

```yaml
# cloudflared config.yaml
tunnel: <TUNNEL-UUID>
credentials-file: /Users/me/.cloudflared/<TUNNEL-UUID>.json
ingress:
  - hostname: hooks.example.com
    path: ^/github$
    service: http://127.0.0.1:8787
  - service: http_status:404
```

In the repository's **Settings → Webhooks**, add
`https://hooks.example.com/github` with `application/json`, TLS verification,
and the same secret. Then run `tell listen github`.

Tell verifies the HMAC before parsing; the tunnel is transport, not
authorization. A 202 means received in memory, not that an action succeeded.
GitHub does not redeliver failures automatically, so reconcile important state.
Organization hooks and GitHub Apps are unsupported.
See [GitHub webhooks](docs/listening.md#github-webhooks).

## Outcomes

| Exit | Outcome | Resend? |
| --- | --- | --- |
| 0 | accepted | No. Not proof anyone read it, except alert's `acknowledged: true`. |
| 1 | config | After fixing. Nothing sent. |
| 2 | usage | After fixing. Nothing sent. |
| 3 | not_sent | Yes, or use another route. |
| 4 | failed | Not blindly. Some destinations may have it. |
| 5 | uncertain | Not without checking. It may have arrived. |

See [outcomes](docs/design.md#outcomes) and [message preparation](docs/design.md#message-preparation).

## Terminal output and completion

Styling is per stream and disabled for pipes, JSON, MCP, `--no-color`,
`NO_COLOR`, and `TERM=dumb`.

```bash
source <(tell completion bash)                          # ~/.bashrc
```

```zsh
autoload -Uz compinit && compinit                       # ~/.zshrc
source <(tell completion zsh)
```

```fish
mkdir -p ~/.config/fish/completions
tell completion fish > ~/.config/fish/completions/tell.fish   # regenerate after upgrades
```

## Examples

[examples/](examples/README.md): slow-command notifications, Claude Code and
Codex hooks, MCP agents, CI watchers that hand failures to agents,
transition-only checks, Slack routes and a [Noon handoff](examples/noon/README.md),
phone push via ntfy or Apprise, and fallback chains.

## Docs

- [Configuration](docs/configuration.md): files, keys, readiness, init
- [Design](docs/design.md): boundaries, outcomes, route behavior
- [Listening](docs/listening.md): Slack, GitHub, and Pushover listener contract
- [Development](docs/development.md): tasks, layout, testing, releases
- [Changelog](CHANGELOG.md)

MIT licensed.
