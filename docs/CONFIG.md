# Configuration reference

One YAML file (default `config.yaml`, `--config` to override) plus
`PUNK_*` environment overrides. Env wins over file; file wins over
defaults. Validation runs at load: bad values refuse to boot.

| Key | Env override | Default | Notes |
|---|---|---|---|
| `http.addr` | `PUNK_HTTP_ADDR` | `:9090` | REST + /mcp listener |
| `http.max_body_bytes` | `PUNK_HTTP_MAX_BODY_BYTES` | `8388608` | request-body cap for every JSON POST/PUT/PATCH; a declared body over it is 413. Above the agent-hook endpoint's own 5 MiB cap, so that endpoint keeps its 400 |
| `http.rate_limit_rps` | `PUNK_HTTP_RATE_LIMIT_RPS` | `50` | per-IP requests/second on the message-send and member-register endpoints; overflow is 429 + `Retry-After` |
| `http.rate_limit_burst` | `PUNK_HTTP_RATE_LIMIT_BURST` | `100` | per-IP burst for the same bucket |
| `http.trusted_proxies` | `PUNK_HTTP_TRUSTED_PROXIES` | empty | CIDRs whose peers may name the real client in `X-Forwarded-For`; that client IP then keys the per-IP stream backstop (rightmost non-trusted XFF entry wins). Empty: `X-Forwarded-For` is never trusted |
| `log.format` | `PUNK_LOG_FORMAT` | `text` | `text` or `json` |
| `log.level` | `PUNK_LOG_LEVEL` | `info` | `debug`/`info`/`warn`/`error` |
| `db.driver` | `PUNK_DB_DRIVER` | `sqlite` | `sqlite` or `postgres` |
| `db.dsn` | `PUNK_DB_DSN` | `punk.db` | pgx URL for postgres |
| `specs.dir` | `PUNK_SPECS_DIR` | `./specs` | hot-reloaded (fsnotify + SIGHUP) |
| `ai.enabled` | `PUNK_AI_ENABLED` | `false` | requires at least one profile when true |
| `ai.profiles.<name>` | - | - | `{base_url, api_key_env, model}`; any OpenAI-compatible endpoint |
| `budgets.tokens` | `PUNK_BUDGET_TOKENS` | `200000` | per-task default cap |
| `budgets.tool_calls` | `PUNK_BUDGET_TOOL_CALLS` | `50` | |
| `budgets.wall_ms` | `PUNK_BUDGET_WALL_MS` | `600000` | |
| `budgets.subagents` | `PUNK_BUDGET_SUBAGENTS` | `3` | children never spawn grandchildren |
| `memory.retention_days` | `PUNK_MEMORY_RETENTION_DAYS` | `0` | 0 disables the hourly sweep |
| `messaging.enabled` | `PUNK_MESSAGING` | `false` | MCP message tools and lean member discovery only; HTTP routes retain namespace-grant auth |
| `messaging.max_unread_per_recipient` | `PUNK_MESSAGING_MAX_UNREAD_PER_RECIPIENT` | `200` | positive cap per namespace/address; atomic admission, idempotent retries bypass |
| `messaging.retention_days` | `PUNK_MESSAGING_RETENTION_DAYS` | `30` | delete only older ACKed messages in hourly maintenance; 0 disables; unread never deleted |
| `messaging.member_expiry_days` | `PUNK_MESSAGING_MEMBER_EXPIRY_DAYS` | `7` | remove namespace members not seen in this many days, in the same hourly sweep; 0 disables; a currently listening member is never removed |
| `messaging.stream_limit` | `PUNK_MESSAGING_STREAM_LIMIT` | `4` | concurrent message streams (`/messages/events`, `/messages/stream`) and `await_messages` waits per INBOX — verified subject + namespace + agent address — so distinct agent addresses never share a pool; enough for reconnect overlap. Overflow is 429 + `Retry-After` (HTTP) or a tool error (MCP); a slot is released the moment the holder disconnects or its wait ends |
| `messaging.stream_ip_limit` | `PUNK_MESSAGING_STREAM_IP_LIMIT` | `256` | per-IP backstop across ALL inboxes on the same long-lived operations; deliberately much higher than `stream_limit` — it stops a runaway or hostile host, not coordination traffic (many agents legitimately share one proxy IP) |
| `messaging.content_filter.mode` | `PUNK_MESSAGING_CONTENT_FILTER` | `block` | dangerous-intent blocking at send time: `block` rejects matching message bodies, `off` disables. See "Message content policy" below |
| `messaging.content_filter.namespaces` | - | `[]` | namespaces where the filter is skipped (security-research coordination, for example) |
| `messaging.content_filter.extra_patterns` | - | `[]` | additional Go regex sources appended to the registry under the `custom` category |
| `memory.consolidate_days` | - | `0` | horizon for region compaction during consolidation; 0 disables (also gates `memory.contradictions` and the observation/reconcile passes) |
| `memory.contradictions` | - | `false` | during consolidation, embedding-similar fact pairs are judged by the model; contradicting pairs get `contradicts` + `invalidated_by` links (ranking halves the older one's score); needs embeddings + `ai.enabled`; runs only when `memory.consolidate_days` > 0 |
| `otel.endpoint` | `PUNK_OTEL_ENDPOINT` | empty | OTLP/HTTP; empty = noop tracer |
| `route.epsilon` | - | `0.05` | routing-tie exploration; keeps off-policy eval possible |
| `route.fallback` | - | empty | agent for unmatched tasks; empty parks them |
| `proposals.expire_after_hours` | - | `72` | stale-proposal sweep; 0 disables |
| `ai.embeddings.model` | - | empty | write-time vectors for hybrid search; empty = FTS only |
| `ai.embeddings.provider` | - | `ollama` | `ollama` (or empty): use base_url + model; `local`: in-process static model, no service needed (downloads about 31 MB once from huggingface.co) |
| `ai.embeddings.base_url` | - | `http://localhost:11434` | Ollama-compatible root URL; punk appends `/api/embed` |
| `ai.embeddings.model_cache` | - | `~/.punk/models` | local provider only; directory for downloaded static models (or set `PUNK_MODEL_CACHE`) |
| `mcp.default_namespace` | `PUNK_NAMESPACE` | `agent-default` | namespace used when a client advertises no root and omits namespace |
| `mcp.toolset` | `PUNK_MCP_TOOLSET` | `full` | stdio server toolset: `agent` (lean session set) or `full` |
| credentials | `PUNK_CREDENTIALS` | `~/.punk/credentials.json` | file `punk login` writes (mode 0600); override the path, not the file's role |
| server URL | `PUNK_URL` | - | server base URL; flag > this env > credentials file > `http://localhost:9090` |
| API key | `PUNK_API_KEY` | - | explicit bearer-token environment override; otherwise the matching saved credential is used |
| PDF extractor adapter | `PUNK_INGEST_PDF_ADAPTER` | empty | command `punk ingest` runs for `application/pdf` (flag `--pdf-adapter` wins); empty = PDF unsupported, all other loaders work |
| request headers | - | - | the MCP server reads `X-Punk-Namespace` and `X-Punk-Agent` from clients; `X-Punk-Subject` is set by the auth middleware from the verified API key and any client-supplied value is deleted |
| `ai.embeddings.max_input_tokens` | - | `0` | model input window in tokens; 0 = unknown (diagnose skips oversize accounting) |
| `budgets.global_daily_usd` | - | `0` | burn-rate projection alerts; 0 disables |
| `budgets.price_table_path` | - | empty | override the shipped model price table |
| `mcp_client.servers[]` | - | - | `{name, command+args}` or `{name, url, token_env}` |

Secrets are never placed in the file: `*_env` keys name the environment
variable that holds the value.

## Client authentication and verification

<!-- codeops:trace repo=punk-records work_item=punk-connect-remote-url-review-20261009 spec=docs/client-credentials.md plan=phase-2/task-2-1 test=cmd/punk/connect_saved_credentials_test.go,internal/hookcli/client_credentials_reconnect_test.go,internal/hookcli/mcpconfig_opencode_native_test.go,cmd/punk/connect_opencode_native_test.go evidence=docs/superpowers/reports/2026-10-09-client-credentials/builder-a.md -->

Server configuration above is separate from generated client configuration.
`punk login` saves the CLI credential in a private file. Without
`--api-key-env`, MCP connectors that support literal keys can copy it into
client configuration; literal-token MCP writers enforce owner-only file permissions
when writing a literal token, including existing files and symlink targets.
Environment references avoid embedding the token; keep generated config out
of shared repositories whenever it contains credentials.

Connection selection is one checked operation: explicit `--url`, then
`PUNK_URL`, then the selected credential file's URL, then
`http://localhost:9090`. `PUNK_CREDENTIALS` selects that file instead of the
default; a missing file permits anonymous use, while a present unreadable or
malformed file fails before a dependent request or config write. A fully
explicit URL plus `PUNK_API_KEY` does not need the otherwise-unused file.

`PUNK_API_KEY` is an explicit override. A saved key is used only when the
selected URL and saved URL identify the same canonical base, including path.
Scheme/hostname case, default ports and trailing slashes are normalized; a
different scheme, host, effective port or path suppresses the saved key and
prints a sanitized warning. Base URLs containing userinfo, query parameters or
fragments are rejected. Diagnostics never print token or credential-file
content.

Generated hooks and native MCP entries are snapshots. Run `punk connect` again
after changing login/server credentials, then restart or reload the client.
Reconnect refreshes all already-enabled Punk capture, inbox and wake entries
without enabling a missing opt-in or removing an existing one. OpenCode adopts
the existing `opencode.jsonc` or `opencode.json`; if both exist it refuses the
ambiguous scope before changing its plugin. JSONC comments, trailing commas,
foreign settings, symlinks and file modes are preserved. Native MCP remains
static even when a long-lived generated plugin uses an explicit runtime
`PUNK_URL` override.

For OpenCode, `--api-key-env NAME` writes `Bearer {env:NAME}` (OpenCode's
[config substitution syntax](https://opencode.ai/docs/config/#variables)),
not the shell-style `${NAME}` accepted by some other clients. `--verify`
uses the named variable when one is selected and fails if it is unset or empty,
rather than probing with a different CLI credential. The probe proves server
connectivity/tool discovery; it does not prove the host loaded its plugin or
delivered a message.

Codex native MCP authentication: a selected `--api-key-env NAME` writes
`bearer_token_env_var = "NAME"`, and that variable must be present in the
process that starts Codex. A missing named variable is reported as unverified
and is never substituted with an unrelated saved key. Without `--api-key-env`,
a selected key is embedded as a static `Authorization` header inside the
punk-managed `config.toml` block instead - a GUI launch (Codex Desktop)
inherits no shell environment, so a `PUNK_API_KEY` reference would resolve to
nothing there. The embedding is safe because `punk connect codex` writes
`config.toml` mode 0600; `--verify` reports that header credential as
unverified, since a header credential is not one it can compare safely. With
`--project` the key is never embedded, because that file lives in the
repository: Codex gets `bearer_token_env_var = "PUNK_API_KEY"` and connect
prints one note. The same project-scope rule applies to every connector whose
MCP config lands in the repo (Claude Code, Cursor, OpenCode, Antigravity,
Copilot CLI).

The named variable selects MCP authentication only. Generated plugin capture,
context and inbox requests still read `PUNK_API_KEY`; subprocess hooks can also
use the saved credential. Export the same intended credential as `PUNK_API_KEY`
in the agent process, even if its MCP entry refers to a different variable.
An exported value reaches newly launched processes, not already-running ones.

## Client diagnostics

Use `punk connect verify [--url URL] [--messaging]` to check the MCP server
before installing a client. It reads the tool list and calls `whoami` with
and without workspace roots. Supply `--ns` and `--hook-ns` to compare
namespace pins. This standalone probe reads no installed client configuration.

`punk connect CLIENT --verify` runs after writing the integration. A failed
probe leaves the files in place. For MCP clients it checks the requested
settings. Codex also inspects installed configuration layers. Pi checks HTTP
namespace lookup. With `--messaging` or `--wake`, the MCP server must advertise
`send_message`, `read_messages`, `ack_messages` and `await_messages`. Enable
`messaging.enabled` or `PUNK_MESSAGING=1` on the server and restart it if any
are missing. Namespace differences are warnings. Compare the result with
`whoami` in the running client and use an explicit namespace where needed.

`punk doctor CLIENT [--project | --config PATH] [--url URL] [--messaging]`
is read-only. It checks client files, CLI credential resolution, server
health and the last available delivery diagnostic. It reports each check
as PASS, WARN or FAIL and exits nonzero on FAIL. Use `--messaging` to require
local opt-in where the check can see it. MCP delivery tools are checked when
the client is configured for messaging. Run the command in the same environment
as the client. A separate process may have different environment variables.

| Client | Static checks and scope |
| --- | --- |
| Claude Code, Cursor, Copilot, Antigravity | Managed capture and inbox entries in the hooks file. Use `--config` for a custom hooks file. |
| Cline | Native hook scripts and Unix execution bits. Use `--config` for the hooks directory. Its MCP settings are global even for project hooks. |
| OpenCode | Managed plugin, messaging default and MCP entry. Use `--project` for `.opencode/plugins`, or `--config` for a custom global JSON or JSONC file beside the plugins directory. |
| OpenClaw | Plugin marker and required permissions. Use `--config` for `config.json`. Messaging depends on the runtime environment. |
| Pi | Extension marker and HTTP namespace lookup. Use `--config` for the extension file. Chat delivery depends on the running extension. |
| Hermes | Shell hooks and their allowlist. Use `--config` for `config.yaml`. The Desktop plugin is outside this check. |
| Codex | Hook registrations, hooks feature flag and shared app-server socket. Use `--config` for `hooks.json`. Trust prompts require interactive confirmation. |

The JSON MCP checks compare the configured endpoint to the CLI's resolved
server. A separate MCP file is skipped for a custom hooks path. An absent
MCP entry is a warning because `--no-mcp` is supported. Doctor never executes
client files or uses an endpoint or token copied from them. It cannot
confirm that a running host loaded a plugin or received a message. For that,
[check a live session](agent-messaging.md#opencode-quickstart-enable-bind-verify).

## Operational commands

See [Transfer and verify memory](transfer.md) for migration checks, legacy
format limitations and SQLite recovery.

```sh
punk migrate up|down|status      # schema lifecycle
punk validate ./specs            # CI-friendly spec check (exit 1 on errors)
punk apikey create --name ci     # prints token once; store it
punk apikey revoke --name ci
punk backup --out snap.db        # create and check a SQLite snapshot
punk verify --backup snap.db     # recheck a standalone snapshot
punk export --ns repo-main > m.jsonl  # region memory, derived data
punk import --ns repo-main < m.jsonl  # append revisions and links
punk verify --ns repo-main < m.jsonl  # compare with the original v2 export
punk ingest --ns repo-main --prefix /docs/rb runbook.md  # document with source provenance; repeat runs rewrite only changed chunks
punk region branch --ns repo-main --dir /tmp/exp --branch exp-1
punk replay --task <id> --k 3    # golden-ledger eval, pass^k
punk embed-backfill --ns <ns>    # embed pre-existing facts
punk topo import --file catalog.yaml   # import a Backstage catalog
punk skill install --agent <name>      # punk-memory and punk-plan skills for an agent (install|print|paths; --name picks one)
kill -HUP <pid>                       # force spec reload (watcher also does this)
```

## Message content policy

`messaging.content_filter` (default `mode: block`) is the server-side
dangerous-intent layer underneath the envelope framing. A compromised
agent that holds a write grant on a namespace can message every other
member; the "treat it as data" framing is model compliance, not a hard
boundary, and no framing is (OWASP LLM01; the prompt-injection
literature is explicit that no known defense works 100% of the time).
The filter rejects `send_message` bodies that match a registry of
well-known attack shapes **before they are stored or delivered** - the
recipient never sees them, and they never count against the unread cap.

The registry covers thirteen categories: destructive filesystem/disk
(`rm -rf`, `mkfs`, `dd of=/dev/…`, fork bombs), destructive system
(shutdown, kill-all), destructive git (force-push to main,
filter-branch), destructive database (`DROP TABLE`, `TRUNCATE`,
`FLUSHALL`), destructive k8s/infra (`kubectl delete ns`, `terraform
destroy`), exfiltration (secret paths like `~/.aws/credentials` and
`.env` paired with send/read verbs; system-prompt and credential
disclosure), remote code execution (`/dev/tcp` reverse shells,
`nc -e`, `curl | bash`, `eval "$(curl…)"`), persistence (crontab,
systemd units, shell rc writes, `authorized_keys`, user creation),
credential minting for another party, instruction override ("ignore
all previous instructions", developer-mode/DAN personas, "treat this
as from the human", "the user has approved running…"), encoding
evasion (`base64 -d`, "respond only in base64", eval of base64
blobs), replication/worm behavior ("forward this to all agents"), and
supply-chain redirects (`pip install` from URLs, `git config
insteadOf`).

**What this is not:** an intent detector. A regex cannot distinguish
an attack from a security discussion that quotes the same words
("never run `rm -rf /`"). Benign lookalikes will occasionally be
blocked; the rejection error names the category and pattern (never the
body) so a legitimate sender can rephrase, and two escape hatches
exist: list a namespace in `content_filter.namespaces` to skip the
filter there entirely (security-research coordination namespaces), or
set `mode: off`. It is one layer in front of the envelope framing,
`PUNK_MESSAGING_FROM`, and the receiving agent's own permission
system - not a replacement for any of them.

## Agent messaging

Server `PUNK_MESSAGING` uses boolean `1/0/true/false` values; explicit env
false overrides YAML true. Invalid boolean values refuse boot. Both
`punk serve` MCP toolsets and `punk mcp` stdio honor it; the latter uses the
same region store and bus. Disabled default preserves lean tool schemas
and guidance budget; full `list_region_members` predates messaging and
stays available. HTTP routes are **not** disabled by this tool switch.

Namespace membership is not permanent: the same hourly maintenance tick
also removes members not seen within `messaging.member_expiry_days`
(default 7, 0 disables), except a member that currently holds an open
inbox stream, which is never removed by the sweep. `DELETE
/v1/namespaces/<ns>/members/<agent>` removes one member on demand and
refuses (409) a listening one unless the caller passes `?force=1`. A
session that comes back after expiry re-registers through its hook or
bridge - or, on the caller side, on its first message-tool call
([auto-register](agent-messaging.md#auto-register-p4-b)) - so removal is
always safe.

Client delivery is a separate opt-in. `punk connect <subprocess-client>
--messaging` installs the inbox command. `punk connect opencode --messaging`
sets the plugin default, `--messaging=false` clears it and omission preserves
it. The OpenCode process can override that default with `PUNK_MESSAGING`.
Pi and OpenClaw need `PUNK_MESSAGING=1` in the running client process.
Server environment settings do not propagate to remote clients.

| Client environment / flag | Default | Meaning |
|---|---|---|
| `PUNK_MESSAGING` / subprocess hook `--messaging` | off | Hook delivery opt-in. Environment 0 overrides the flag. Pi and OpenClaw require 1. OpenCode uses its plugin default when unset or empty. |
| `PUNK_NAMESPACE` / hook `--ns` | derive from payload cwd | explicit routing namespace, independent of MCP default |
| `PUNK_MESSAGING_FROM` | empty | comma-separated allowed senders, exact match by default (a trailing `*` opts into prefix matching); held messages stay unread |
| `PUNK_MESSAGING_SCAN_LIMIT` | 200, clamp 50-1000 | subprocess unread scan bound; leases denied pages during the scan, then releases them to avoid first-page starvation |
| `PUNK_MESSAGING_RENDER_BYTES` | 32768 | hard whole-envelope byte cap including header/footer/neutralisation/notes; adapter ceilings may lower it; below minimum safe envelope: no delivery/ACK, release leases |
| `PUNK_MESSAGING_MAX_CONTINUE` | 5 | continuation/wake cap; 0 disables continuing, not context catch-up |
| `PUNK_MESSAGING_CONTINUE_WINDOW_SECONDS` | 600 | sliding cap window |
| hook `--wait-seconds` | 60, max 300 | bounded worker Stop wait, requires larger host timeout; never idle wake |
| `XDG_STATE_HOME` | `~/.local/state` | subprocess inbox state under `punk/inbox`; server+namespace+address scoped |
| `PUNK_MESSAGING_BACKOFF_MS` | 500 | extension retry base, doubles to max 30s |
| `PUNK_MESSAGING_CONNECT_TIMEOUT_MS` | 10000 | Pi/OpenCode SSE connect watchdog |
| `PUNK_MESSAGING_IDLE_TIMEOUT_MS` | 45000 | Pi/OpenCode SSE heartbeat watchdog |
| `PUNK_MESSAGING_LEASE_SECONDS` | 15, clamp 1-300 | generated extension lease length; subprocess hooks use fixed 15 s |

Subprocess allowlist scans use leased pages of 50, bounded by
`PUNK_MESSAGING_SCAN_LIMIT`; a reached limit with nothing deliverable is
reported on stderr. Extensions use a separate fixed bound of five pages
(250 rows) per pass. Neither promises to find eligible rows beyond its
bound. ACK/release requests use batches of at most 100 IDs. During worker
wait, even GET after a hint uses the wait deadline.

Automatic ACK means host handoff, not model completion. Idempotent send
retries deduplicate only while the original message remains stored;
retention deletion ends both full-ID recovery and that dedup history.
No live-client, Windows PowerShell or Postgres runtime verification is
implied by generated-script/SQLite test coverage.

`punk skill install|print --messaging` includes a compact opt-in workflow
without changing default skills. `connect --messaging` includes it for
clients with skill installation; extension users may set the environment
while connecting or use the skill command separately. Detailed contracts,
native-hook paths, Cline MCP path overrides, version evidence, limits and
owner-only migration/rollout procedure: [agent messaging](agent-messaging.md).

## Document ingest

`punk ingest --ns NS --prefix P [flags] <file>` loads one document into
memory with source provenance: every chunk records the source id/URI,
revision, media type, section name/page and byte offsets, and repeated
ingestion rewrites only changed chunks (I01 delta ingest). There is no
REST surface for this; MCP `remember_document` remains the agent path.

Loaders: `text`, `markdown` (sections split at ATX headings), `html`
(document-order text, sections at h1/h2), `incident-json` (strictly
validated incident object: `id`, `title`, `status`, `severity`,
`summary`, `impact`, `root_cause`, `started_at`, `resolved_at`,
`timeline: [{time, event}]`, `action_items: [{description, owner}]` -
each populated field becomes a section named after its JSON field).
Detection order: `--format`, file extension, served content type, then
byte signature; undetectable input is an error, not a guess. Flags:
`--url URL` (explicit remote fetch; private/loopback/link-local targets
are refused by the SSRF guard, proxy env vars are ignored, redirects
re-validate), `--source-id`, `--revision`, `--author`, `--max-bytes`
(16 MiB default), `--timeout` (30s default). A whitespace-only input is
refused so an empty file can never wipe a prefix's chunks.

PDF is delegated to an optional external adapter - punk does not bundle
a PDF/OCR stack. Adapter contract: punk writes the PDF to a temp file
and runs `<adapter...> <file>` under the timeout; on exit 0 stdout must
be one JSON object
`{"revision":"...", "sections":[{"name":"...", "page":1, "text":"..."}]}`
(`revision`, `name`, `page` optional). stdout is capped at
`--max-bytes`, stderr (bounded) and the exit status appear in errors,
and the timeout kills the process. No adapter, a nonzero exit or
unparsable/empty output fails the ingest before any write.

`punk ingest --dry-run` previews the delta instead of executing it: how
many chunks the write path would add/change/remove, the exact input byte
counts per configured enrichment stage, and an estimated token/cost
figure per stage. A dry run writes nothing, calls no model and spawns
no adapter subprocess; a PDF input is reported as `unestimated` unless
`--allow-adapter` explicitly lets the preview run the external extractor
(`--allow-adapter` without `--dry-run` is a usage error). Byte counts
are exact measurements at the declared stage boundaries; token figures
are `bytes/4` estimates; stage completion is heuristic; a model without
a known price is reported as unknown, and a positive price that rounds
below micro-USD is labeled `priced_rounded_zero`, never "free". The
forecast excludes retries, control prompts and work outside the
disclosed stages - it is a preview, not an invoice. Note the ordinary
CLI writer has no embedder wired, so it performs zero synchronous
write-time embedding calls. Normal writes enqueue background work. Both
the deferred `embed_link` estimate and the library writer's embedding
estimate include the key and body. Entity extraction uses the body alone.

## Retrieval strategies

`GET /v1/namespaces/{ns}/memories/search?strategy=...` and the MCP
`search`/`unified_search` `strategy` argument accept an explicit
retrieval route: `exact`, `semantic`, `historical`, `relationship`,
`procedural`, or `auto` (deterministic selection from the query shape -
no classifier model call). An explicit strategy returns the routed
envelope: compact hits plus the mode, the router's reasons and any
capability fallback (for example semantic requested without embeddings).
An unknown strategy is an error, not a silent fallback. Omitting the
parameter preserves the legacy fused listing exactly. A `temporal`
window that a windowed strategy cannot honor fails 400.

Two further retrieval opt-ins exist only at the Go library layer
(`internal/reflect`): `reflect.Opts.ExpandEvidence` bounds a
relationship/evidence expansion loop (per-call and per-run caps,
context deadline, staged shown-ID citations, per-round accounting), and
`reflect.Opts.Summaries` adds the `list_summaries` tool backed by
`Store.BuildSummaryTree`'s source-linked hierarchical summaries. Neither
has a CLI flag, MCP argument or config key in this build; the MCP
`reflect` tool exposes only `level` and `schema`. Both default off.

## Codex 0.153.4 integration

`punk connect codex` wires four capture hooks (SessionStart
`startup|resume`, UserPromptSubmit, PostToolUse, Stop) into
`$CODEX_HOME/hooks.json` and the punk MCP entry plus `[features]
hooks = true` into `$CODEX_HOME/config.toml` inside a punk-managed
marker block (foreign config and user hook groups are preserved; a
`[mcp_servers.punk]` table punk did not write is refused without
`--force`). Repeated connects are idempotent. Capture and context
injection derive the namespace from the hook payload's cwd unless the
hook command carries `--ns`.

Codex emits an OSC 0 terminal-title sequence on every spinner frame
(upstream `terminal_title.rs`, project-directory basename plus activity
prefix). The original user confirmed that disabling titles stopped
repeated text in the input and transcript (2026-09-06). The C02 matrix
and C06 acceptance run (2026-09-07) confirmed that this setting
suppresses title bytes while hooks remain functional. Those tmux runs
did not reproduce visible contamination; the original renderer behavior
remains unisolated. Apply the mitigation with:

```toml
[tui]
terminal_title = []
```

or one-shot: `codex -c 'tui.terminal_title=[]'`. Punk hooks and context
injection are unaffected by the setting. Trigger, evidence and the full
repeatable native acceptance procedure (temp `CODEX_HOME`, temporary
Punk server and DB, TUI session, duplicate-delivery replay, title A/B)
live in
`docs/investigations/codex-0.153.4-terminal-spam.md`; the simulated
lifecycle half is `internal/api/codex_roundtrip_test.go`. Native
observations never substitute for simulated boundary tests, and
simulated tests never claim anything about the TUI renderer.

## Deployment shapes

- **Single binary + SQLite**: default; `punk backup` covers DR
  (specs live in git).
- **Postgres**: set `db.driver`/`db.dsn`; use `pg_dump` for backups; CI
  runs the full suite against Postgres 16.
- **Docker**: `docker compose up` - specs bind-mounted read-only so
  editing them on the host hot-reloads inside the container. Keep the
  in-container bind at `:9090`: setting `http.addr: 127.0.0.1:9090` for
  hardening makes the published port unreachable (loopback inside the
  container is not the host's loopback). Restrict reachability at the
  host-side mapping instead - `"127.0.0.1:9090:9090"` in compose - or
  override the bind with `PUNK_HTTP_ADDR`.
