# Changelog

## v1.16.0 (2026-12-19)

Hardening, storage retention, Antigravity CLI v1.6.0 support,
slash-command arguments, role preservation across hooks, and operator
console/CLI improvements.

### Added

- **Antigravity CLI v1.6.0 adapter.** Adds `SessionStart`,
  `PreInvocation` (`lastUserInput`), `PostToolUse` (`toolCall`), and
  `Stop` (`continuationActive`) handling, switches to `systemMessage`
  output, supports `--ns` pinning and `url`/`serverUrl` config detection,
  and parameterizes `connect verify` warnings by client.
- **Slash-command arguments.** Adds explicit usage, argument, and header
  handling across all six punk commands (`punk-join`, `punk-peers`,
  `punk-send`, `punk-inbox`, `punk-handoff`, `punk-consolidate`),
  `Arguments: $ARGUMENTS` for OpenCode commands, optional `namespace`/
  `role`/`id` MCP prompt arguments, and Claude Code `argument-hint`
  metadata.
- **Background role preservation (`preserve_role`).** Adds
  `RegisterPreserveRole` and a `preserve_role` option on member
  registration so background hooks, the OpenCode plugin, and wake
  runners stop overwriting an agent's explicit role (such as `planner`).
- **Schema migrations `0029`–`0031` (SQLite + Postgres).** Adds
  `0029_unique_work_claims`, `0030_proposal_review`, and
  `0031_outbox_attempts`.
- **Console explorer and CLI tooling.** Adds memory explorer views,
  proposal review decisions and valid state transitions, and
  `punk demo`, `punk verify`, and expanded `punk doctor` checks, plus
  updated operator console, transfer, and Compose/Caddy documentation.

### Fixed

- **Security and authorization hardening.** Applies POSIX `ShellQuote`
  across hook and shell-env builders; hardens A2A push against SSRF,
  redirects, and token leakage with a bounded async worker pool;
  enforces `task.Source` read/write authz; prevents inbox-binding
  hijacking via `SetInboxBindingFor`; defaces `UNTRUSTED_DATA` fences;
  caps subagent autonomy and debits parent spend; hardens MCP client
  redirects/origins; cleans shell env on `logout` and blocks cleartext
  remote keys; gates the central Compose/Caddy bootstrap endpoint and
  configures `trusted_proxies`; and honors per-namespace
  `defense_policies` in `ImportJSONL` and `WriteDocument`.
- **Storage, memory, and runtime reliability.** Adds batched outbox,
  claim, and pipeline-run retention sweeps; enables
  `auto_vacuum(INCREMENTAL)` on fresh SQLite DBs; adds `DrainOutbox`
  retry/backoff; uses Postgres advisory locks in `ClaimWork`; stamps
  `created_at` inside the write transaction; prefixes `embedText(key, body)`
  with entity embedding reuse and a `source_facts` cap; guards
  `ReapExpired` atomically; adds `(created_at, id)` tie-breaks; fixes
  SQLite DSN `?`/`&` and `Rebind` single-quoted literal handling; uses
  `Reader()` and quarantine in `liveVectorRows`; and fixes LLM
  `wildcardMatch` and `context.WithoutCancel` usage recording.
- **OpenCode, wake, console UI, and installer.** Catches up OpenCode
  inbox during active turns; fixes wake TOCTOU/lock retention and
  `nativewake` monotonic clocks/`busyUntil`; fixes stale-namespace races,
  summary prefix lookup, null-prototype `agentsUnread`, non-destructive
  action error banners, and brain overflow indicators in the UI; and
  fixes `scripts/install.sh` and `skillmine` citation counts.

## v1.15.0 (2026-10-28)

The coordination phase. Agent messaging now gives every context-capable
client a routing identity, joins a region in one call, bounds the
long-lived operations per inbox, and treats a credential as something
that must be earned by the transport and the file it lands in.

### Added

- **Routing block for every context-capable client (P1-A).** Every
  client whose hook reply can carry text - Claude Code, Codex, Cursor,
  Copilot CLI, Antigravity, Hermes and Cline - receives a `[PUNK ROUTING]` identity block naming its real
  session address and namespace, on an empty inbox too (it is identity,
  not delivery: it ACKs nothing and is never stacked onto a delivered
  envelope). Wake wording stays with the two clients that have a native
  wake transport.
- **One-call join (P4-A).** The `join` MCP tool registers the session's
  address, binds its inbox and reports the address, namespace and active
  peers with a delivery tier each (`live` = a stream is listening now,
  `catch_up` = delivery waits for that peer's next hook/read/await),
  replacing the whoami + `register(inbox:true)` + `list_region_members`
  walk. An explicit `address` (the `[PUNK ROUTING]` one) is used when
  given; with none, a stable `<client>:<random>` address is minted per
  MCP session and returned with `minted_note`. The pinned host identity
  is never an address - it would fuse every session on a host into one
  mailbox - and survives as role metadata instead. The register+bind half
  needs a write grant; the peer listing rides the read grant and degrades
  to `peers_note` without one.
- **Auto-register (P4-B).** `send_message`, `read_messages`,
  `await_messages` and `ack_messages` register the calling identity as a
  **plain member** of the resolved namespace on its first call when it is
  not one already, so a first contact makes the caller a discoverable peer
  and its own sends pass the sender-membership check without a separate
  register round trip. Identity is the tool's explicit `agent`/`sender`
  argument, else the pinned `X-Punk-Agent`/`X-Punk-Subject` as membership
  metadata only. It never writes an inbox binding (that stays `join`'s
  explicit job), never mints an address, skips the anonymous `mcp`
  fallback, leaves known members untouched, and is fail-open - sending
  **to** a recipient still requires that recipient to be a member.
- **MCP prompts and native command files (P2-A/B/C).** The five punk
  commands - `punk-join`, `punk-peers`, `punk-send`, `punk-inbox`,
  `punk-handoff` - ship as skills, as MCP prompts, and as each client's
  native command file (OpenCode, Cline, Antigravity), all rendered from
  one shared body so the prose cannot drift. The render is client-neutral
  (`punk-join (/punk-join; $punk-join in Codex)`), which is what lets
  Codex dedupe the shared-root copy against its own.
- **Unread trailer (P1-C).** Non-message tool results carry a one-line
  unread count so an agent notices waiting mail without polling.
- **Hermes allowlist and doctor (P1-D).** `punk connect hermes`
  pre-approves its own shell hooks in
  `$HERMES_HOME/shell-hooks-allowlist.json`, and `punk doctor hermes`
  reports config, wiring, allowlist, credentials, reachability, messaging
  tools and the last hook diagnostic, one PASS/FAIL/WARN line each.
- **Request limits (P3-A).** Long-lived operations are capped per
  **inbox** (verified subject + namespace + address;
  `messaging.stream_limit`, default 4) with a loose per-IP backstop
  (`messaging.stream_ip_limit`, default 256) that honors
  `http.trusted_proxies`. Every JSON POST/PUT/PATCH body is capped
  (`http.max_body_bytes`, default 8 MiB), and the send/register endpoints
  are rate limited per IP. Overflow is 429 + `Retry-After` (HTTP) or a
  named tool error (MCP); a slot is released the moment a holder
  disconnects, is revoked, or its wait ends.
- **Namespace allowlist and binding visibility (P3-D).** A followed
  binding reports its setter and time (`Inbox bound to <ns> by <setter>
  at <time>`, `by` omitted when unknown) and the `cwd_namespace` it
  overrode. `PUNK_NAMESPACES` is the optional client-local allowlist of
  namespaces a hook may follow a binding into.
- **Codex Desktop recipe and probe (P4-C).** `docs/agent-messaging.md`
  documents the chat-attached scheduled-task delivery path for Codex
  Desktop (trusted `SessionStart` command hooks do not execute there,
  openai/codex#35863), and `punk doctor codex` inspects the
  installed hook and MCP scopes, including the shared app-server control
  socket.
- **Hermes Desktop plugin (P4-F).** `punk connect hermes` also writes and
  enables a Hermes plugin (`$HERMES_HOME/plugins/punk-memory`) so punk
  runs in the Hermes Desktop backend, which never registers shell hooks.
  The plugin shells out to the same binary with the same argv and stands
  down per event wherever a punk shell hook is registered, so a CLI or
  Gateway turn neither injects nor captures twice.
- **OpenCode 2.x (OC2).** The one generated OpenCode plugin loads on both
  1.x (`PunkMemoryPlugin`) and 2.x (`default.setup(ctx)`), sharing one
  core.
- **Codex Desktop credentials.** A global Codex MCP entry embeds a
  literal key as a static `Authorization` header (config.toml is mode
  0600), so a GUI launch authenticates without inheriting a shell
  environment.
- **`/punk-consolidate <namespace>`.** A sixth command skill (and MCP
  prompt `consolidate`) that folds a namespace into one summary. The
  agent pages the namespace through the new `consolidate` tool
  (`action: digest`, sections overview, tasks, facts by prefix and
  messages, with message bodies flagged as untrusted), writes a
  structured summary (purpose, timeline, decisions, work done, open
  items, agents, incidents), shows it to the user, and only then calls
  `action: apply` with `confirm` equal to the namespace. Apply stores the
  summary at `/consolidated/summary` and moves every other fact revision,
  its links and every read message, in one transaction, into
  `<namespace>-archive-YYYYMMDD` (UTC date), where recall, search and
  as-of reads still work. Open tasks, unread mail, claims, members and
  any `keep_prefixes` stay live. `/consolidated/status` records the
  outcome; the console shows a **consolidated** badge (with a hint when
  the namespace was written to since), tags archives and hides them with
  idle namespaces, and puts the summary at the top of the Memory tab.
  `punk archive-restore -archive NAME` moves an archive back.
- **Console pagination and faster loads.** The board pages on the server
  (`limit`/`offset`, `total` in the reply) with an `open` filter as the
  default; the overview table and namespace rail page in the browser;
  the Memory feed loads more on demand. On a 2 GB store sign-in went
  from 3.9 s to under 1 ms (new store-free `GET /v1/session` probe), the
  warm overview from 4.1 s to 1 ms (stale-while-revalidate, warmed at
  startup), and a 560-task board from 0.92 s to 0.03 s per page (the
  board read seeks the `/tasks/` key range instead of a case-insensitive
  `LIKE` scan). File-backed SQLite now runs long read-model scans on a
  separate read-only pool, so they no longer stall hooks, MCP calls and
  messaging behind the single read-write connection.
- **Kanban task board.** The board's state filter is a row of tabs
  (Open, All and each state) with per-state counts. Open and All show a
  kanban with one column per state, each loading 20 cards at a time;
  blocked and review cards show their status line. Clicking a card, a
  table row or the "next" chip opens a task modal with the full task
  text, status, holder and lease, dependencies and the tasks it blocks
  (each clickable), and any `/questions` or `/answers` for it. A single
  state shows the paged table. The namespace header shows its figures as
  stat chips, and members as chips sorted by last seen, with the full
  address and role on hover. `GET /v1/namespaces/{ns}/tasks?sort=recent` orders rows
  newest update first, which the Done column and tab use.

- **Connect and login export the server to new shells.** `punk connect
  <client>` and `punk login` write the resolved `PUNK_URL` and, when
  there is one, `PUNK_API_KEY` to `~/.punk/env` (owner-only, rewritten on
  every run) and add a marked block to `~/.bashrc` (and `~/.zshrc` when
  it exists) that sources it, so CLI hooks and terminal-launched clients
  use the same server and key. The key itself never goes into the rc
  file. `--no-shell-env` skips it. Services and desktop apps do not read
  shell rc files; they still take the key from the MCP entry connect
  writes and from the credentials file.
- **`punk connect opencode --messaging`.** OpenCode's messaging bridge
  was on only when `PUNK_MESSAGING=1` reached the OpenCode process, which
  a systemd `opencode serve` or the desktop app never gets from a shell rc
  file. The flag bakes messaging on into the plugin; a non-empty
  `PUNK_MESSAGING` still overrides it (`1` on, anything else off), a
  re-run without the flag keeps the installed setting, and
  `--messaging=false` turns it off.

### Changed

- **Exact-match sender allowlist (P3-C).** `PUNK_MESSAGING_FROM` entries
  now match a sender exactly; a trailing `*` opts into prefix matching
  (`planner*`). A bare `*` still allows everyone, and an unset or empty
  allowlist is unchanged.
- **Message injection hardening (P3-B).** Peer bodies can no longer open,
  close or forge an envelope marker or a hook-authored guidance prefix,
  and peer-supplied header values are defaced when they carry a protocol
  token, so a peer cannot smuggle framing into a header position.
- **Saved credentials drive every connector (P3-E).** `punk login`'s URL
  and key now reach all ten connectors through one resolver with one
  boundary: a saved key is used only when the selected server's canonical
  base URL matches, path included. Reconnect refreshes every
  already-enabled punk-managed capture, inbox and wake command without
  flipping opt-ins.
- **Credential safety (P3-E + rework).** A saved key is never sent over
  plain `http` to a non-loopback host (resolution refuses with a
  sanitized error; loopback http and https anywhere stay allowed, and an
  explicit `PUNK_API_KEY` is never refused). A literal key is never
  embedded in a project-scoped config: `--project` (Claude Code, Cursor,
  OpenCode, Antigravity, Copilot CLI, Codex) and, via a git work-tree +
  `git check-ignore` probe, a `--config`/`--home` target inside a repo
  (Hermes, OpenClaw) get the host's `PUNK_API_KEY` env reference plus one
  printed note instead. Global configs still embed the key at mode 0600,
  which is what makes a GUI launch authenticate. Cline is unaffected (its
  MCP settings are global even with `--project`).

### Fixed

- **OpenCode 2.x idle wake (opencode serve, desktop).** OpenCode 2.2.0
  reports a run only through `session.execution.started/succeeded/
  failed/interrupted`; `session.idle` and `session.status` are deprecated
  and never published. The plugin waited for `session.idle`, so after a
  session's first human turn every later message stayed
  `waiting_for_idle` and the wake never fired. The plugin now ends a turn
  on `session.execution.succeeded` (Stop capture plus the idle drain) and
  keeps `session.idle` as the end of turn only for hosts that never send
  the execution events. Headless `opencode serve` also loads plugins
  lazily per directory and unloads them after
  `experimental.location_idle_timeout` (default 60 minutes) without
  session activity, which stopped the wake on an idle server. `punk
  connect opencode` now sets `"experimental": {"location_idle_timeout":
  false}` in the opencode.json/opencode.jsonc it manages (comments kept;
  a value the user already chose is left alone; `--keep-idle-unload`
  skips it). After a restart the plugin still starts only when a client
  first touches the project directory.
- **Client-neutral command text.** The shared command render carried a
  per-client invocation token, so the Codex copy under `$CODEX_HOME` and
  the copy at the shared `~/.agents/skills` root differed and Codex listed
  every command twice.
- **Loud open-bind warning (P3-F).** `punk serve` warns before listening
  on a non-loopback address with zero API keys - bootstrap pass-through
  for anyone who can reach the host. Warning only: it never refuses to
  start and never changes the authz mode.
- **Join identity.** `join` never binds the host identity and mints per
  MCP session, so two sessions on one machine no longer share a mailbox.

## v1.14.2 (2026-10-10)

### Added
- Message content policy: `send_message` bodies matching a
  dangerous-intent registry (destructive filesystem/system/git/db/k8s
  commands, exfiltration phrasing, reverse shells, persistence,
  credential minting, instruction override, encoding evasion,
  replication, supply-chain redirects) are rejected before storage or
  delivery. Default `messaging.content_filter.mode: block`, with a
  namespace skip list and an off switch (`PUNK_MESSAGING_CONTENT_FILTER`).
  This is the server-side layer underneath the envelope framing, not a
  replacement for it: a regex cannot distinguish an attack from a
  security discussion that quotes the same words, so benign lookalikes
  are occasionally rejected with a named category the sender can
  rephrase around. HTTP 422; MCP surfaces the same error text.

## v1.14.1 (2026-10-09)

### Fixed
- Skills (`punk-memory`, `punk-plan`): rendered frontmatter was invalid
  YAML (unquoted description containing a colon); registration was
  described as if it granted access (it requires a namespace write
  grant and grants nothing); claim guidance conflated member heartbeat
  with claim expiry and told planners to release already-auto-released
  claims; the five optional messaging tools and the skill-index
  discovery workflow were undocumented; Pi was told to use MCP tools it
  does not have.
- Generated plugins (opencode, pi, openclaw): ignored per-address inbox
  bindings and cached one namespace globally, so a namespace switch
  could carry pending ACKs and leases across namespaces (a switch now
  builds cold coordination state and releases old leases in the old
  namespace). OpenCode acknowledged messages whose envelope failed to
  render. Pi's `--project` pin did not reach capture and context
  requests.
- Subprocess hooks: a cached registration timestamp suppressed
  re-registration forever, so a session resumed after member expiry or
  removal never recovered membership (all seven hook clients now
  re-confirm before each eligible poll).
- Client auth: OpenCode MCP entries used `${NAME}` instead of its
  `{env:NAME}` substitution; literal bearer tokens were written into
  group/world-readable configs (now owner-only everywhere, including
  the Hermes YAML writer, with mode repair and an AST guard classifying
  every `Connect*MCP` writer); `--verify` probed with a different
  credential than the written config uses and now fails closed when
  the selected variable is unset; JSON settings files with trailing
  content were silently truncated on rewrite.
- CI: `actions/setup-node` pinned by SHA so the Node-backed plugin
  tests execute instead of silently skipping; pre-existing lint
  findings cleared so the lint step passes.

### Changed
- Dependencies: otel sdk/exporters 1.44.0 -> 1.45.0 and grpc
  1.81.1 -> 1.83.2, clearing the published security advisories against
  these modules.

## v1.14.0 (2026-09-28)

### Added
- Dynamic inbox binding: `punk_register` accepts an optional `inbox`
  boolean that binds the agent address's inbox to that namespace (the
  latest explicit bind wins; a plain register never binds, so worktree
  hops cannot silently rewire delivery). The inbox hooks and the native
  wake listener resolve their namespace fresh on every hook event as
  `--ns` > `PUNK_NAMESPACE` > the server inbox binding > the cwd-derived
  namespace, so registering with `inbox: true` - or re-registering to a
  different namespace when switching coding agents - rewires delivery
  and idle wake on the next hook event with no client restart and no
  environment variable. Bindings live in additive migration
  `0027_agent_inbox_bindings` (SQLite and PostgreSQL), one row per
  address, independent of member expiry; `GET /v1/agent/namespace`
  gains an optional `agent` parameter (binding wins, otherwise the
  answer is unchanged). Trust note: any peer with a write grant on a
  namespace can rebind an address it can register - the same trust
  domain as messaging itself - and delivered envelopes remain
  untrusted-data framed with `PUNK_MESSAGING_FROM` still applied.

## v1.13.0 (2026-09-28)

### Added
- Opt-in native wake bridge: `punk connect claude-code --wake` and
  `punk connect codex --wake` (implies `--messaging`) add a third managed
  hook group whose ensure entries keep one detached listener alive per
  native session (SessionEnd stops it). The listener watches the
  session's own addressed inbox over SSE and nudges the IDLE session
  through its native transport - Claude Code's own-session messaging
  socket (live-proven on 2.1.283), or the owning Codex app-server daemon
  reached through `codex app-server proxy` with `thread/queue/add`
  (live-proven on 0.157.1; queueing means a racing human turn is never
  steered). The nudge is a routing notification only: peer bodies are
  never forwarded, the listener never leases or ACKs, and the existing
  inbox hooks still deliver and acknowledge on the woken turn. Wake
  volume shares the Stop-continuation budget knobs (default 5 per 600 s,
  persisted per identity so a restart cannot reset it), a 60 s
  unchanged-inbox cooldown, the `PUNK_MESSAGING_FROM` allowlist, and
  `PUNK_MESSAGING_MAX_CONTINUE=0` disables waking while monitoring
  continues. Unix-only; sessions without the native capability are
  reported unavailable and left alone.
- Delivery diagnostics: `POST/GET
  /v1/namespaces/{ns}/messages/diagnostics` store one bounded, latest
  bridge observation per address (state, machine reason, retry ETA,
  wake budget) in additive migration `0026` (SQLite and PostgreSQL),
  deleted with the member. Bridges and `punk hook inbox` report
  wait/failure states (waiting for idle, wake budget exhausted, sender
  filtered, handoff unconfirmed, ...); the operator console shows them
  as clearly-labelled "last reported" values that never override member
  liveness or ACK state, and degrade silently on older servers.
- OpenCode bridge restart recovery: the generated plugin persists the
  IDs it handed off but has not ACKed, plus its wake-window timestamps,
  in a local atomic state file (never credentials or bodies). A
  restarted bridge restores them before its first drain, so it re-ACKs
  handed-off messages without prompting the model again and keeps its
  wake budget. Corrupt or unwritable state fails open.
- Routing identity guidance: on every Claude Code SessionStart and
  UserPromptSubmit with an empty inbox, the hook prints the session's
  REAL punk address and namespace with the exact send/read/ack
  parameters, so agents stop inventing aliases in namespaces no hook
  reads (the observed failure mode behind "claude-code does nothing").
  A manual `punk hook inbox` run without native JSON on stdin now says
  so on stderr instead of looking like silent success.

### Fixed
- The OpenCode bridge drains a multi-batch backlog deterministically
  (one queued follow-up pass per clean batch) instead of depending on
  hint-storm timing.
- Node round-trip tests are hermetic: inherited `PUNK_*` variables and
  `XDG_STATE_HOME` no longer leak a developer shell's messaging flag or
  live server into the harnesses (this is what made two baseline tests
  flap).

## v1.12.1 (2026-09-26)

### Fixed
- The five message tools (`send_message`, `read_messages`,
  `ack_messages`, `await_messages`, `list_region_members`) no longer
  declare closed objects in their output schemas. MCP clients cache a
  tool's output schema when they connect and validate every result
  against it, so the `seq` field added in v1.11.0 made every session
  that connected before the upgrade fail with "Structured content does
  not match the tool's output schema". Sessions started before this
  release still need one restart to drop the cached closed schema;
  after that, new fields never break a running session again.

## v1.12.0 (2026-09-26)

### Added
- Namespace member expiry: the hourly maintenance tick now also removes
  members not seen in `messaging.member_expiry_days` days (default 7,
  `PUNK_MESSAGING_MEMBER_EXPIRY_DAYS`, 0 disables), skipping any member
  that currently holds an open inbox stream. `DELETE
  /v1/namespaces/{ns}/members/{agent}` removes one member on demand,
  with a 409 guard (bypassable with `?force=1`) against deleting a
  listening member.

## v1.11.1 (2026-09-26)

### Fixed
- Console conversation rows and the thread header wrap long session
  addresses instead of cutting them off, so both participants are
  always visible.

## v1.11.0 (2026-09-26)

### Added
- Operator console rebuilt at `/ui`: a responsive app shell (namespace
  rail, drawer below 1024 px, bottom bar below 768 px) with six views.
  Messages shows a namespace's conversations grouped by participant
  pair, the thread with one delivery state word per message (acked,
  leased, unread), reply links, task ids, participant liveness and live
  updates from the new stream. Agents shows registered members with
  listening, last seen, address kind (session inbox or plain name),
  unread count and a live-only filter, with the specialist registry as
  a collapsed panel. Board, Approvals (the former Inbox), Tasks and
  Costs keep their behaviour. Styling is Tailwind CSS v4 compiled by
  `scripts/build-ui.sh` into an embedded, committed file: no CDN, no
  font fetch, works offline.
- `GET /v1/namespaces/{ns}/messages/log`: read-only namespace message
  log including acknowledged rows, newest first, `agent` filter on
  either side, `limit` default 100 and max 500, `before` paging by the
  new `seq` field on every message.
- `GET /v1/namespaces/{ns}/messages/stream`: one SSE stream per
  namespace with `ready`, `message` and `ack` events carrying ids and
  addresses only. Both the HTTP ack route and the MCP `ack_messages`
  tool now publish an ack hint on the bus.

### Changed
- Messages carry `seq` in every response, including the MCP read
  tools; the messaging tool budget is re-measured for it.

## v1.10.1 (2026-09-26)

### Fixed
- Member discovery now tells agents which addresses are live inboxes:
  `list_region_members` and `GET /members` return `listening` (an open
  inbox stream on this server) and order listening members first, then
  most recently seen; `active_only: true` drops members neither listening
  nor seen in the last 10 minutes. Inbox reads and stream connects now
  refresh `last_seen_at`, so hook-only sessions stay visibly alive. The
  generated skill guidance says which addresses to message. Previously a
  namespace with many finished sessions and hand-registered names gave
  agents no way to pick a recipient that anything would read.
- The OpenCode bridge no longer registers and streams for every stored
  session of the project at startup (one process held about a hundred
  event streams). It binds the sessions the status snapshot reports busy
  and the most recently updated one, and binds any other session lazily
  on its first event or human message, which also gives a session resumed
  with `-s` an inbox; a successful status snapshot that omits a session
  now means idle instead of unknown, removing a delay of up to one turn.
- The OpenCode and Pi SSE backoff tests assert the delays requested from
  `setTimeout` instead of wall-clock gaps, which were unreliable on a
  loaded host.

## v1.10.0 (2026-09-25)

Agents registered to a namespace can now message each other. Eleven
messaging tasks were implemented and reviewed; automated verification and
remaining limits are recorded in
`docs/reports/2026-09-25-agent-messaging-review.md`. This release adds
migrations 0024 and 0025; back up the database before upgrading. Messaging
is opt-in on the server and per client.

### Added
- Durable namespace-scoped agent inboxes with registered session addresses,
  idempotent sends, threaded replies, owner-scoped delivery leases and
  release, explicit ACK, unread count, sender receipt view and authorized
  full-message recovery after ACK. Atomic unread cap defaults to 200;
  hourly retention deletes ACKed messages after 30 days, never unread ones.
  Idempotency lasts only while the message is retained, not forever.
- Opt-in MCP messaging (`messaging.enabled` / `PUNK_MESSAGING`), shared by
  HTTP and local stdio. Default lean schemas and guidance budget are
  preserved; historical full-toolset member discovery remains available.
  HTTP messaging routes retain namespace-grant checks independent of the
  MCP tool switch. SSE checks credentials and grants on idle keepalives.
- Shared inbox hooks for Claude Code, Codex, Cursor, Copilot CLI,
  Antigravity, Hermes and new Cline target, using each client's verified
  context/continuation fields. Client continuation caps, lease ownership,
  ACK-after-handoff and untrusted envelopes. ACK is host handoff, not proof
  of model completion. Hard total render caps include all envelope overhead;
  below the minimum safe envelope, no message is delivered/ACKed. Bounded
  leased-page allowlist scans avoid repeatedly fetching the same denied
  page (`PUNK_MESSAGING_SCAN_LIMIT`: subprocess default 200, clamp 50-1000).
- Pi/OpenCode idle-wake bridges and OpenClaw catch-up-only integration;
  extensions require runtime `PUNK_MESSAGING=1`. No unsupported OpenClaw
  wake or universal async-hook idle wake is claimed. Current OpenClaw
  manifest format is generated with user-file preservation. OpenCode now
  shares the renderer, owner-scoped leases and wake caps with the other
  generated bridges; extension scans are fixed at five pages of 50.
- Built-binary native-client and stdio gates, generated-JS behavioral
  coverage, opt-in guidance, client matrix and owner-only rollout notes in
  `docs/agent-messaging.md`. Real installed-client acceptance remains a
  release gate, not inferred from automated mocks. The seven-client
  installed-hook gate runs real `connect --messaging` output, not only
  direct `hook inbox` commands. PowerShell and Postgres runtime coverage
  remain unverified in this environment.

### Upgrade notes
- Migrations 0024 and 0025 apply through the normal owner-operated upgrade
  path after backup. 0025 rollback preserves messages; 0024 rollback drops
  them. No worker modifies or restarts the live coordination server.

## v1.9.0 (2026-09-08)

The improvement pipeline includes twenty-three feature tasks and a final
acceptance gate, all reviewed and accepted. Validation and limitations:
`docs/reports/punk-improvement-pipeline.md` (acceptance commit `b8738c3`).
This release adds migrations 0022 and 0023; back up the database before
upgrading. Namespace authorization enforcement and model-backed features
remain opt-in.

### Added
- Codex CLI 0.153.4 integration: native hook event normalization (the
  native `turn_id` becomes the prompt-capture identity; previously every
  native Codex prompt capture was silently dropped), idempotent
  `punk connect codex` with managed-block reconciliation, namespace
  diagnostics, server-side dedup of repeated context delivery with
  `/delivery` + `/injected` bookkeeping, a pinned native acceptance
  procedure and run record, and a documented mitigation for the upstream
  OSC 0 terminal-title stream (`[tui] terminal_title = []`).
- Opt-in namespace authorization: `authz` grants (read/write/admin per
  subject and namespace, migration 0022), enforced across REST, MCP
  (stdio trust stays explicit; HTTP MCP is credential-verified), hooks,
  brain surfaces, task board and subscriptions when
  `authz.enforcement: deny`; complete route/tool permission inventories
  guarded by tests.
- Typed entity extraction with exact source-revision provenance (G01)
  and reversible, type-aware entity alias merges with atomic apply/undo
  (G02).
- Document ingestion: stable chunk provenance and delta rewrite (I01),
  loader adapters for text/markdown/html/incident-json plus an external
  PDF adapter contract with bounded process handling (I02), and
  `punk ingest --dry-run` / `--allow-adapter` cost previews (P02).
- Durable enrichment pipeline (migration 0023): stage runs keyed by
  source revision and stage version, idempotent retries, crash recovery,
  and commit-time fences so stale workers cannot commit outdated derived
  state (P01).
- Scoped procedural skill discovery, immutable versions, run lineage and
  approval-gated improvement proposals (S01, S02).
- Inspectable retrieval strategies (`exact`, `semantic`, `historical`,
  `relationship`, `procedural`, deterministic `auto`) on REST search and
  MCP `search`/`unified_search` (R01); Go-library opt-ins for bounded
  reflect evidence expansion (R02) and source-linked hierarchical
  summaries (H01).
- Reproducible retrieval baselines and answer/citation/abstention
  evaluation fixtures under `scenarios/membench/` (E01, E02).

### Changed
- MCP initialize/tool-list guidance reduced (C07: ~28% smaller initialize
  instructions with C07's own per-tool schemas unchanged; the pipeline as
  a whole intentionally grows the schemas - R01 adds the `strategy`
  parameter and routed metadata, measured +1327B / ~332 estimated
  tokens), and omitted `await_tasks` waits now default to 45s with
  client-deferred deadline guidance (C07, C08).

## v1.8.1 (2026-09-05)

### Added
- `punk-plan` skill, the planner side of coordination: create a coordination namespace, write `/plan/summary`, conventions and one `/tasks/<id>` fact per task with `depends_on`, leave a `/plan/current` pointer in the repository namespace, hand workers a prompt, gate with `await_tasks` and `list_tasks`, review each finished task, release. Every `punk connect <agent>` now installs it beside `punk-memory` for all nine agents; `punk skill install|print|paths` handle both, `--name` picks one.

## v1.8.0 (2026-09-05)

### Added
- Task board: `list_tasks` and `GET /v1/namespaces/{ns}/tasks` join `/tasks` facts with live claims and members into one parsed view (state, status line, dependencies, holder, ready, next, counts). `await_tasks` and `?wait=` block until something under `/tasks` changes instead of polling. `set_task_status` and `POST /v1/namespaces/{ns}/tasks/{id}/status` write canonical status facts with structured attributes and release the caller's claim on done or blocked.
- Heartbeat: `region_members.last_seen_at` (migration 0021), updated by every coordination call; shown in members and the brain snapshot.

### Changed
- `register` is now in the agent toolset (the skill has always asked agents to register, but `/mcp?toolset=agent` hid the tool).
- The punk-memory skill's coordination section teaches the board flow: register, list_tasks, claim, set_task_status per phase, await_tasks.
- Brain log words status writes by state: finished, blocked on, sent to review, started.

## v1.7.1 (2026-09-04)

### Changed
- Brain view: region activity now glows on the cortex surface itself (shell shader emission around each region anchor) instead of floating haze sprites; stronger red throughout; every glow is red. Depth cues added: holographic ground rings under the brain, drifting dust around it, a scan band sweeping the shell, and a vignette.

## v1.7.0 (2026-09-04)

### Changed
- Brain view redrawn around an anatomical brain mesh (BodyParts3D, CC BY-SA 2.1 JP, attribution at `/brain/mesh/NOTICE`): a translucent glass shell with visible gyri, a lattice of neurons inside, signals that run along axons when memory is written, magenta haze on active regions, floating region labels, and a plain-language activity log that coalesces bursts and has a thin scrollbar.

## v1.6.0 (2026-09-04)

### Added
- The server root `/` (alias `/brain`) is now a live brain visualization of every memory namespace; regions glow with write, claim and task activity, sparks mark each event, and a side log narrates them. `punk brain --open` opens it; `punk brain serve` starts the server and prints the URL.
- `GET /v1/brain/snapshot` (per-namespace counts, members, claims, task tallies) and `GET /v1/brain/events` (server-wide SSE of bus events).
- `memory.TaskCounts`: done/blocked/pending digest of the `/tasks` convention.

## v1.5.3 (2026-09-04)

### Fixed
- MCP read tools always return at least the first matching fact, so a single document larger than the token budget is readable instead of coming back as an empty, truncated result.

## v1.5.2 (2026-09-04)

### Fixed
- Default read-tool budget lowered from 16000 to 8000 tokens: 16000 body tokens plus JSON overhead was 76 KB, still past OpenCode's 50 KB tool-output limit.

## v1.5.1 (2026-09-04)

### Fixed
- MCP read tools (`recall`, `recall_as_of`, `search`) cap their payload at 16000 tokens when `max_tokens` is unset and report `truncated`, `total` and a `note` when the cap cuts the result; pass `max_tokens: -1` for the old unbounded behaviour. An uncapped recall of a busy prefix (254 task bodies, 1 MB) exceeded OpenCode's 50 KB tool-output limit and reached the model as an empty truncation notice.
- `list_keys` no longer advertises a `max_tokens` argument it ignored.
- `punk-memory` skill: poll `/tasks` with `list_keys` and recall single keys instead of recalling the whole prefix.

## v1.5.0 (2026-09-03)

### Added
- `punk-memory` skill installed by every `punk connect` target (`punk skill install|print|paths`); MCP instructions are generated from the same text.

## v1.4.0 (2026-09-03)

### Fixed
- `punk connect opencode` wrote the MCP entry to `~/.config/opencode.json`; it now goes to `~/.config/opencode/opencode.json` where OpenCode reads it.
- `punk connect verify` advertises the working directory as a root, so the namespace it reports is the one a session gets.
- Codex `config.toml` files with CRLF line endings keep them.

### Added
- `punk connect codex`: capture hooks (`hooks.json`, passthrough payload) and the punk MCP entry in `config.toml`; `--project` derives the namespace from the git remote.

## v1.3.1 (2026-09-03)

### Fixed
- MCP server crashed on any method called without params (for example `tools/list` from a real client): the trace middleware dereferenced a typed-nil params pointer. Regression test added over HTTP.

## v1.3.0 (2026-09-03)

### Added
- `format: compact` on `search` and `unified_search` (MCP) and `?format=compact` (HTTP).
- MCP initialize instructions describing retrieval routing.
- `anchors` on hybrid scored search: exact phrase routes fused by rank.
- `repo_revision` / `?revision=` flags code-map hits from another revision as stale; `punk seed rinnegan` records the revision.
- `ai.embeddings.provider: local` with a pinned static model and `punk models pull`.
- `diagnose.oversize_embeddings` and `ai.embeddings.max_input_tokens`.
- `punk embed-backfill --force`.
- MCP calls join the caller's W3C trace context from `_meta`.
- `punk connect claude-code|cursor|opencode` register the MCP server (and the Claude Code permission rule); `--verify`, `--no-mcp`, `--force`.
- MCP: `whoami`; `namespace` optional on every memory and region tool, resolved from client roots; `remember_many`; `remember_document {path}` on the stdio server; subscribable `punk://memory/{ns}{prefix}` resources; `agent` and `full` toolsets (`punk mcp --toolset`, `/mcp?toolset=agent`).
- `punk login` / `punk logout`; hooks and connect read `~/.punk/credentials.json`.
- MCP entries carry `Authorization` (literal or `${VAR}` with `--api-key-env`), `X-Punk-Namespace`, `X-Punk-Agent`; `connect --verify` authenticates.
- `punk connect --project` derives the namespace from the git remote; `punk namespace`; `punk hook --ns`; `/v1/agent/hooks?ns=`.
- `claim_work`, `release_work`, `register` default holder/agent to the session identity; `whoami` reports `agent`.
- `docker compose --profile central` adds a Caddy TLS front; `deploy/Caddyfile`.
- `punk connect` registers the punk MCP server for Copilot CLI, Antigravity, Hermes and OpenClaw; the pi extension registers `punk_whoami`, `punk_recall`, `punk_search`, `punk_remember`.
- `GET /v1/agent/namespace?cwd=` returns the namespace a directory maps to.

### Changed
- Embedding input is `key: <key>` + body; re-embed with `embed-backfill --force`.
- Expanded search keeps each reformulation's top hit before filling by score.
- Document chunks are bounded (4000 chars); oversize paragraphs split at sentence or line breaks.

### Fixed
- Example config embeddings `base_url` no longer carries a `/v1` suffix.

- P0.1: repo skeleton - go module, cmd/amaterasu, internal packages, Makefile, lint config
- P0.2: CLI subcommands serve/migrate/validate stubs + --version
- P0.3: config package - YAML + PUNK_* env overrides, validation
- P0.4: slog logger, chi server, /healthz + /readyz, graceful shutdown
- P0.5: GitHub Actions CI - build, race tests, lint
- P1.1+P1.2: migration runner (up/down/status, embedded SQL) + core schema both dialects
- P1.3: store.Open (sqlite WAL / pgx simple protocol), WithTx, Rebind, time codec
- P1.4: CI postgres job; store suite verified on Postgres 16 locally
- P2.1-2.3: memory plane - remember/recall/list_keys/forget, quarantine, FTS both engines
- P2.4: REST /v1/namespaces/{ns}/memories + keys + search wired into serve
- P2.5: JSONL export/import CLI, idempotent restore, rollback on bad line
- P2.6: retention sweep config + hourly job in serve
- P3.1-3.4: spec parsers (agent frontmatter, SKILL.md, policy YAML), examples, validate CLI
- P3.5-3.6: registry with versioned atomic snapshots, agent_versions persistence, fsnotify+SIGHUP hot-reload
- P4: task ledger (state machine, events, dedup, leases) + deterministic router with recorded decisions + /v1/tasks API
- P5.1: LLM profiles (openai-go, any OpenAI-compatible base_url), noop fail-closed, llm_calls accounting
- P5.2: MCP client pool, namespaced tools, failed server skipped
- P5.3-5.7: budget enforcement, agent runtime loop, evidence-linked findings, subagents (results-only), serve dispatcher
- P6: policy engine (autonomy ladder, action classes), proposals + PATCH API, OTel spans, audit completeness
- P7: API keys (bootstrap-then-enforced bearer auth), MCP server (stdio + /mcp HTTP), generic webhook intake
- P8: Susanoo consumer (HMAC intake, finding comments, proposals -> pending_approval), database agent pack, demo
- P10.1+10.2: wall-clock budget enforced; live loops extend their lease
- P10.3: agents can remember/recall/list_keys (namespace = task source, attributed)
- P10.4: skill allowed-tools cap the agent tool surface
- P10.5-10.8: proposal expiry sweep, LLM tie-breaker, OPE propensity logging + epsilon exploration, handoff summary contract
- P11: MCP SDK v1.7.0-pre (2026-07-28 RC), task resources subscribable via bus
- P12: memory v2 - provenance, as-of reads, outbox subscriptions (SSE), ACLs, embeddings + hybrid RRF search, per-fact expiry, recency boost
- P16 deferred to backlog per owner
- P13: golden-ledger replay evals - snapshots, frozen-world rerun, trajectory scoring, label harvest, pass^k, replay CLI
- P14: cost governance - local price rating, per-agent daily budgets, burn table /v1/costs, projection alerts, kill switch
- P15: operator console at /ui - approval inbox, parked-task requeue/cancel, ledger timeline, spec browser, cost view
- P17: service topology (Backstage import, blast-radius routing enrichment), untrusted-telemetry fencing, auto-autonomy warning
- P18: A2A Agent Card discovery endpoints, API-key subject claim (Okta/Entra), evals doc; ITBench + full A2A transport to backlog
- B1: brain regions - registry, agent registration, spec regions field, MCP register/list tools
- B2: work-claim leases - conflict-free work partitioning (claim/release/list, single-winner races), MCP tools
- B3: content-hash dedup (idempotent concurrent identical writes)
- B4: brain-first MCP - search/hybrid, recall_as_of, forget tools
- B5: git branch/merge/federation over the JSONL substrate (fork a region, experiment, conflict-free merge back)
- B6: consolidation (Vegapunk daily-sync) - deterministic region compaction + optional LLM summarization
- B7: typed links / graph (link, neighbors); MCP link/neighbors tools; serve consolidation job
- B8: shared-brain demo (two satellites, one region, conflict-free concurrent writes + dedup + bi-temporal); docs + site repositioned to Punk Records model
- standalone: removed the Susanoo consumer bridge, config block, and /v1/intake/susanoo; generalized the example pack tool namespace to incidents__; generic webhook demo
- H1: per-turn prompt-scoped context injection (Claude Code + Hermes) with per-session dedup; configurable session-start inject components incl. directives; dream-scheduled per-namespace consolidation (write/idle/spacing triggers, memory-namespace iteration fix, `punk consolidate`, bus event + diagnose observability); reasoning-kind labels on observations (inductive needs two sources); cross-project user profile card (`punk card`); rolling recursive session summaries + "Last session" injection; reflect `level` + `schema` (structured answers); batched entity extraction; `punk skills insights` (memory -> proposed CLAUDE.md additions)
