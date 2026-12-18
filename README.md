<p align="center">
  <img src="docs/assets/banner.webp" alt="Punk Records - the shared brain for AI agents" width="100%">
</p>

# Punk Records

**Where intent becomes coordination.**

Punk Records is a self-hosted, Go-native **shared brain** for domain AI
agents - a Punk Records: memory partitioned into **regions (namespaces)**
that specialist agents register to and coordinate through, reached over
**MCP**. Agents append to a region concurrently and never conflict
(append-only is the coordination substrate); they claim work so they
don't overlap; they read the region as of any past instant; they can fork
a region to a git branch, experiment, and merge back. Around that brain
it also routes tasks to agents, holds them to budgets and policy, and
returns **evidence-linked findings - never unreviewed actions**.

Free software (LGPL-2.1 or LGPL-3.0), from ServerGurus. Reached over MCP by
any agent you build.

## Mental model

One brain, many satellite agents. Agents are **files on disk**, not code.
The brain never touches production; it proposes, a human approves, the
consumer executes.

```mermaid
flowchart TB
    subgraph INTENT["INTENT arrives"]
        W["webhook intake<br/>(any consumer)"]
        R["REST /v1/tasks"]
        M["MCP submit_task"]
    end

    subgraph BRAIN["PUNK RECORDS / CORE-01"]
        direction TB
        ROUTE["Router<br/>declarative triggers, rules first,<br/>every decision recorded"]
        LEDGER["Task Ledger<br/>event-sourced, append-only,<br/>the audit log IS the system"]
        POLICY["Policy Engine<br/>observe - advise - propose - auto<br/>checked per tool call"]
        BUDGET["Budgets<br/>tokens, tool calls, time, subagents<br/>exhaustion parks, never truncates"]
    end

    subgraph AGENTS["DOMAIN AGENTS - specs/ on disk, hot-reloaded"]
        DB["database.md<br/>+ 4 SKILL.md procedures"]
        NET["network.md<br/>(next pack)"]
        APP["application.md<br/>(next pack)"]
    end

    subgraph WORLD["TOOLS and CONSUMER"]
        MCPT["MCP tool servers<br/>(metrics, logs, incidents)"]
        SUS["consumer<br/>the only executor"]
    end

    W --> ROUTE
    R --> ROUTE
    M --> ROUTE
    ROUTE --> LEDGER
    LEDGER --> DB & NET & APP
    DB & NET & APP -->|"tool calls"| POLICY
    POLICY -->|"allow (read)"| MCPT
    POLICY -->|"propose (write)"| SUS
    DB -->|"findings + evidence"| LEDGER
    LEDGER -->|"comment on timeline"| SUS
    BUDGET -.enforced on every step.- DB

    style BRAIN stroke:#ffb64d,stroke-width:2px
    style AGENTS stroke:#3fe0ff
    style WORLD stroke:#ff4fd8
```

The loop, in one line:

> **intake → route → investigate → findings (with evidence) → propose → learn**

## Why it is safe by construction

| Principle | Mechanism |
|---|---|
| Deterministic-first | Routing, dedup, ledger, budgets, policy all run with `ai.enabled=false`. The model only adds judgment. |
| Diagnosis-first | Agents propose mutations. The consumer enforces separation of requester and approver and controls execution. Punk records the review in the task ledger. |
| Evidence or it did not happen | Findings must cite the exact `tool_call_seq` events behind them; the runtime rejects unsupported findings and demands correction. |
| Budgets are hard | Token / tool-call / wall-time / subagent caps per task. Exhaustion parks the task `input_required` with the trail on the ledger. |
| Everything audited | Every route, tool call, refusal, proposal, finding and status change is an append-only ledger event. OTel spans mirror it. |

## The memory engine

The brain's memory is not a vector store with a REST hat. It is an
append-only, bi-temporal fact store with a scoring pipeline that explains
itself — every recall hit carries `score_components` showing exactly why
it surfaced (the search-side analogue of the findings evidence contract).

```mermaid
flowchart LR
    subgraph WRITE["WRITE PATH"]
        W["remember / remember_document"] --> DEF["defense<br/>off | redact | block"]
        DEF --> HASH["content-hash dedup"]
        HASH --> DB[("append-only region<br/>bi-temporal facts + typed links")]
        DB --> OUTBOX["outbox → bus"]
        OUTBOX --> ENR["async enricher<br/>embeds + similar_to links"]
        ENR --> ENT["entity extraction<br/>(opt-in) /entities/ + mentions/co_occurs"]
    end

    subgraph SLEEP["CONSOLIDATION — the Vegapunk sync"]
        C1["compaction<br/>superseded revisions fold"]
        C2["staleness-gated rollup<br/>no new facts → no LLM call"]
        C3["creative pass<br/>REM-like similar_to discovery"]
        C4["observations<br/>beliefs + source_ids + proof_count"]
        C5["reconcile<br/>merge near-duplicate beliefs"]
    end

    subgraph LEARN["LEARNING LAYER"]
        MM["mental models<br/>curated top-tier syntheses"]
        RF["reflect<br/>models → observations → raw<br/>verify · validated citations"]
    end

    subgraph RECALL["RECALL PATH"]
        Q["query"] --> TMP["temporal parse<br/>'errors last month' → window"]
        TMP --> FTS["FTS arm"]
        Q --> VEC["vector arm<br/>int8 quant · IVF index (opt-in)"]
        Q --> ENT["entity arm<br/>fuzzy name match (opt-in)"]
        FTS --> CAP["per-source caps"]
        CAP --> FUSE["RRF k=60<br/>or interleave"]
        VEC --> FUSE
        ENT --> FUSE
        FUSE --> BRIDGE["bridge discovery<br/>weighted graph, tanh-saturated"]
        BRIDGE --> BOOST["bounded boosts<br/>recency · importance · access · feedback · reinforce · proof · model"]
        BOOST --> PREF["models &gt; observations &gt; raw<br/>invalidated demoted · stale flagged"]
        PREF --> RERANK["cross-encoder rerank<br/>optional, opt-in"]
        RERANK --> BUDGET["token budget<br/>agents ask in tokens, not top-k"]
        BUDGET --> OUT["scored facts<br/>+ score_components"]
    end

    DB -. "ticker" .-> SLEEP
    SLEEP -. "writes back" .-> DB
    SLEEP --> LEARN
    LEARN -. "reflect reads" .-> RECALL
    DB --> RECALL
```

| Capability | What it does |
|---|---|
| Typed link taxonomy | 14 validated edge types with weights: 11 authorable (`relates_to`, `leads_to`, `occurred_before`, `prefers_over`, `exemplifies`, `contradicts`, `reinforces`, `invalidated_by`, `evolved_into`, `derived_from`, `part_of`) plus 3 the machine passes add (`similar_to`, `mentions`, `co_occurs`); recall demotes invalidated facts and walks the graph |
| Bridge discovery | A fact linked to ≥2 search hits surfaces even when it matches the query textually not at all — the principle behind two decisions gets found |
| Salience | `importance` (author-declared) + `access_count` (bumped on hits) fold into ranking as bounded multiplicative boosts; absent signal = exactly ×1.0 |
| Observations | Consolidation folds raw facts into beliefs carrying `source_ids` + `proof_count`, each labeled with its reasoning `kind` (explicit, deductive, inductive, abductive - inductive requires two sources or the belief is dropped); recall prefers the belief and drops its cited evidence; near-duplicate beliefs reconcile into one; surfaced beliefs are flagged `stale` when newer evidence exists |
| Mental models | Curated top-tier syntheses under `/mental-models/` outrank observations and are never superseded — the layer `reflect` checks first |
| Reflect | An agentic loop that gathers evidence hierarchically (mental models → observations → raw recall to verify), then answers with citations validated against what it actually retrieved — the evidence contract, applied to reasoning. Tunable per call: `level` (minimal→max scales the tool-round budget) and `schema` (a JSON Schema the answer conforms to, returned as a parsed `structured` value) |
| Secret scrubbing | `defense: redact\|block`, per-namespace, scrubs API keys, DSNs, JWTs at every write path (incl. JSONL import + region merge); a trigger emits an audit event with length-aware fingerprints — never the raw secret |
| Token-budget recall | `max_tokens` on recall/search fills the context budget with ranked facts instead of returning an arbitrary top-k |
| Time travel + language windows | `recall_as_of` any past instant; a query like "errors last month" parses to a time window, and windowed search spreads results across 8 time buckets so "what happened in June" spans June |
| Delta document ingest | `remember_document` chunks by paragraph and rewrites only changed chunks on re-ingest |
| Entity graph (opt-in) | With `memory.entities` on, an LLM extracts named entities per fact into `/entities/` nodes, links each mention, and counts co-occurrences — a knowledge graph over the region. Extraction batches under bursts (8 pending facts or 30s, one model call per batch, per-fact fallback on a malformed answer). Off by default; no model, no entities |
| Cross-encoder rerank (opt-in) | Set `reranker_url` to a TEI-style endpoint and scored search re-ranks its top candidates through it; `score_components` gains a `rerank` term. Empty URL = byte-identical, single-binary preserved |
| Vector quantization (opt-in) | `quantize_vectors` stores embeddings as int8 — 4× smaller, integer-dot-product scan, ~2% recall cost. Tagged encoding coexists with existing float32 vectors, no migration |
| Approximate index (opt-in) | `ivf_nprobe` enables an in-memory IVF index (deterministic k-means clusters, probed per query) for sublinear vector search past the brute-force ceiling — recall@10 ≈ 0.97 vs brute force, with a current-liveness guard so tombstones and updates are always honored |
| Benchmark | `punk membench` scores recall@k + MRR against a JSONL dataset — deterministic, no LLM judge; `--rerank` measures the cross-encoder delta; `--locomo` runs the LoCoMo retrieval benchmark (evidence-in-top-k over the gold annotations) |

## Install

```sh
# 0. Install script (linux/macOS, needs only curl and tar): downloads the
#    latest release, verifies the checksum, installs the binary, and --init
#    runs first-time migrations
curl -fsSL https://hypervisor-io.github.io/punk-records/install | bash -s -- --init

# 1. Prebuilt binary (tagged releases; linux/macOS/windows, amd64/arm64)
#    grab the archive for your platform from the Releases page, then:
tar xzf punk_*_linux_amd64.tar.gz && ./punk --version

# 2. From source (Go 1.26+)
go install github.com/hypervisor-io/punk-records/cmd/punk@latest

# 3. Container
docker compose up            # local server on http://127.0.0.1:9090
```

The binary uses SQLite by default. Local Compose needs no domain or TLS setup.
Check the local profile with `docker compose config --quiet`.

## Quickstart

Try `punk demo` after installation, or `make build && ./bin/punk demo` from
a checkout. Two scripted workers share an in-memory SQLite database. The
builder records a decision and claims a task. The reviewer sees its competing
claim rejected, receives a handoff when the build finishes, then retrieves the
decision to complete the dependent review. The command shows the original
fact timestamp and elapsed time to cross-session recall and verified handoff
for this local run. It checks each result and discards the database on exit. It needs no server, model, credentials or
configuration.

To start a persistent server, run the following commands from the checkout.

```sh
make build                       # -> bin/punk
./bin/punk migrate up       # SQLite by default; Postgres via config
./bin/punk validate specs   # the shipped database pack must pass
./bin/punk serve            # API :9090, dispatcher, hot-reload watcher

make demo                        # end-to-end: signed webhook -> routed ->
                                 # audited park (no model required)
```

Enable the model when ready (any OpenAI-compatible endpoint, Ollama
included): copy `punk.example.yaml` to `config.yaml`, set
`ai.enabled: true` and one profile.

## Central server

One punk, many machines.

Set `PUNK_DOMAIN=punk.example.com` in the server's `.env`, using your public
hostname. Start Punk on loopback, create the first key and save it securely.
Then start Caddy.

    docker compose up -d punk
    docker compose exec punk punk apikey create --name alice --subject alice
    docker compose --profile central up -d

The central profile requires a domain and a 401 response from Punk's
unauthenticated `/v1/session` endpoint. If the proxy exits, check
`docker compose logs caddy punk`. The loopback profile needs no domain.

For separate tenants, mount [deploy/central.yaml](deploy/central.yaml) as
`/app/config.yaml:ro` in the `punk` service before startup. It enables
deny-by-default namespace access. Grant each subject access with
`punk authz grant` before connecting clients.

On each developer machine (needs the punk binary; see Install):

    punk login --url https://punk.example.com --api-key prk_...
    # Open a new shell so the project MCP entry can read PUNK_API_KEY.
    cd ~/src/billing
    punk connect claude-code --project --verify

The hooks can use matching saved credentials. The project MCP entry reads
`PUNK_API_KEY` from the client environment. Both use the namespace derived from
the Git remote, so clones of `billing` share `agent-billing-<hash>`. Check it
with `punk namespace`. Keep `/mcp` and `/v1` behind TLS to protect bearer tokens.

Compose sets `PUNK_HTTP_TRUSTED_PROXIES` to the `punk-net` subnet
(`172.28.0.0/24`). If you change the network, update the trusted range too.
Punk uses the rightmost untrusted address in `X-Forwarded-For` for the
per-IP stream limit. The per-inbox limit still applies to each subject,
namespace and agent address.

## Using Postgres

SQLite is the default and needs nothing. To run on Postgres instead —
same schema, same migrations, same tests — point the `db` block of your
config at it. The Postgres driver is pure Go (no CGO), so the binary stays
one static artifact.

**1. Provision a database and a role:**

```sql
CREATE ROLE punk WITH LOGIN PASSWORD 'secret';
CREATE DATABASE punk OWNER punk;
```

Or spin one up with Docker:

```sh
docker run -d --name punk-pg -p 5432:5432 \
  -e POSTGRES_USER=punk -e POSTGRES_PASSWORD=secret -e POSTGRES_DB=punk \
  postgres:16
```

**2. Point the config at it** (`config.yaml`) — set the driver to
`postgres` and give a connection string:

```yaml
db:
  driver: postgres
  dsn: postgres://punk:secret@localhost:5432/punk?sslmode=disable
```

(For a managed Postgres, drop `sslmode=disable` and use the provider's
`sslmode=require` URL. Never put the password in a shared file — use an
env-interpolated DSN or a secret store.)

**3. Migrate and serve** — every `punk` subcommand reads the same `db`
config, so migrations run against Postgres and the coordinator serves from
it:

```sh
punk migrate --config config.yaml up        # runs the Postgres migrations
punk validate specs
punk serve           --config config.yaml   # API + /mcp on :9090
```

`punk migrate --config config.yaml status` shows the applied version;
`punk migrate --config config.yaml down` rolls back one step. To move a namespace, export it from the source, import it
into an empty destination, then compare the destination with the original
export before switching clients. Use `punk verify --config destination.yaml
--ns repo-main < repo-main.jsonl`. A namespace transfer covers memory history
and links. Use `punk backup --out snapshot.db` and `punk verify --backup
snapshot.db` for a SQLite snapshot. See [Transfer and verify memory](docs/transfer.md)
for the full procedure and the limits of legacy exports.

## Use as agent memory

Punk Records doubles as persistent memory for the agents you already run: a
hook or plugin captures what the agent does, and the next session starts with
the project's memory injected as context. Eight of the ten targets below are
coding agents; Hermes Agent and OpenClaw are general assistants with their own
hook and plugin systems, wired the same way.

```sh
punk serve                # memory server on :9090
punk connect claude-code  # or cursor, opencode, pi, antigravity, copilot, hermes, openclaw, codex, cline - see the matrix below
```

`punk connect claude-code` (also `cursor`, `opencode`) now wires three things: the capture and injection hooks, the punk MCP server entry (`/mcp?toolset=agent`, the lean session toolset), and, for Claude Code, the `mcp__punk` permission rule so calls never prompt. Add `--verify` to open a real MCP session and call `whoami` before you trust it. Use `--no-mcp` to keep the old hooks-only behaviour and `--force` to replace an `mcpServers.punk` entry punk did not write.

Inside an MCP session, `whoami` shows the default namespace and routing identity. Tools that accept an omitted namespace resolve it from the header, advertised workspace root, then server default; inspect the tool schema rather than assuming every parameter is optional. Hooks and project pins can resolve differently. Pass an agreed coordination namespace explicitly. Registration creates region membership on demand but, under enforced HTTP authorization, requires a write grant first; it neither grants access nor changes the MCP defaults. `search_skills` and `load_skill` have a separate skill-index default and may need a separate read grant. `remember_many` writes up to 200 facts; `remember_document` accepts text or source sections, and a local path on stdio only. Subscribe to `punk://memory/<namespace>/<prefix>` to be notified of changes without polling.

Agent messaging is opt-in. Enable `messaging.enabled` or `PUNK_MESSAGING=1`
on the server and restart it. Use `punk connect <client> --messaging --verify`
for subprocess clients and OpenCode. OpenCode saves this default in its plugin.
Omit the flag to keep the current setting or use `--messaging=false` to turn
the default off. A nonempty `PUNK_MESSAGING` in OpenCode's environment
overrides the default, with `1` enabling delivery. Pi and OpenClaw use
`PUNK_MESSAGING=1` in the running client.

Message tools use explicit session addresses and namespace/sender arguments, which can differ from MCP identity defaults. `list_region_members` orders live inboxes first (`listening`, `last_seen_at`; `active_only: true` filters); stale memberships expire under the server's configured policy. To join, call **`join`** once with your session's actual address, the authorized namespace and a role: it registers the address, binds its inbox, and returns the address, the namespace and the active peers with a delivery tier each (`live` = a bridge stream is listening now, `catch_up` = delivery waits for that client's next hook, read or await). Pass the address from the `[PUNK ROUTING]` block every context-capable client receives on each prompt; with no address `join` mints a stable `<client>:<random>` one for the MCP session, and that minted address has **no hook reader** - receive with `read_messages`/`await_messages`. The register+bind half needs a write grant; the peer listing rides the read grant and degrades to a note without one. See [joining a region](docs/agent-messaging.md#joining-a-region) and [dynamic binding](docs/agent-messaging.md#dynamic-inbox-binding) for pin precedence and delivery timing. The server switch hides MCP message tools, not authorized HTTP routes. Reading, ACK, task completion and review approval are separate operations.

### Agent commands and MCP prompts

Use `/punk-join billing reviewer` to register in `billing` as a reviewer.
Codex uses `$punk-join billing reviewer`. An explicit namespace overrides
the session default. Brackets indicate optional arguments. Omit the
brackets and angle brackets when entering a command.

| Command | MCP prompt | MCP arguments |
|---|---|---|
| `/punk-join [namespace] [role]` | `join` | `[namespace] [role]` |
| `/punk-peers [namespace]` | `peers` | `[namespace]` |
| `/punk-send [namespace] <recipient> <message>` | `send` | `[namespace] recipient text` |
| `/punk-inbox [namespace] [message-id]` | `inbox` | `[namespace] [id]` |
| `/punk-handoff [namespace] <recipient> <task>` | `handoff` | `[namespace] recipient text` |
| `/punk-consolidate <namespace>` | `consolidate` | `namespace` |

Get the recipient’s exact address from `/punk-peers`. Use the message ID
to retrieve an acknowledged message while it is still retained.
Consolidation asks for approval before archiving history. It keeps the
summary and open work in the original namespace. Use `punk archive-restore`
to restore archived records.

Long-lived operations are capped per inbox, not per host: `messaging.stream_limit` (default 4) bounds concurrent streams and `await_messages` waits for one verified subject + namespace + address, with a loose per-IP backstop (`messaging.stream_ip_limit`, default 256) behind it - set `http.trusted_proxies` when a reverse proxy fronts the server. Request bodies are capped (`http.max_body_bytes`, default 8 MiB) and the send/register endpoints are rate limited per IP (`http.rate_limit_rps`/`burst`). See [request limits](docs/agent-messaging.md#request-limits-and-bind-safety) and [CONFIG.md](docs/CONFIG.md).

You do not have to register before your first message: the first `send_message`, `read_messages`, `await_messages` or `ack_messages` call auto-registers the calling identity as a **plain** member of the resolved namespace (explicit `agent`/`sender` argument first, else the pinned `X-Punk-Agent`/`X-Punk-Subject` identity as metadata only). It never binds an inbox and never mints an address - that stays `join`'s job - the anonymous `mcp` fallback is skipped, known members are left untouched, and a registration failure is swallowed so the tool still answers. Sending **to** a recipient still requires that recipient to be a member. See [auto-register](docs/agent-messaging.md#auto-register-p4-b).

Two operational notes. `punk serve` prints a loud **open-bind warning** when it is about to listen on a non-loopback address with zero API keys - that is bootstrap pass-through for anyone who can reach the host; create a key or bind loopback. And credentials are never leaked by convenience: a saved key is never sent over plain `http` to a non-loopback host, and a literal key is never embedded in a **project-scoped** config (`--project`, or a `--config`/`--home` target inside a git work tree and not gitignored) - those get the host's env reference to `PUNK_API_KEY` plus a printed note instead. Global configs still embed the key at mode 0600 so GUI launches authenticate. See the [credential contract](docs/client-credentials.md).

| Target | Capture hooks | In-session tools | Configuration | Scope and verification | Inbox opt-in |
| --- | --- | --- | --- | --- | --- |
| claude-code | settings.json | MCP | `~/.claude.json` or `.mcp.json`, `mcp__punk` permission | `--project`, `--verify` | `--messaging`, `--wake` |
| cursor | hooks.json | MCP | `~/.cursor/mcp.json` or `.cursor/mcp.json` | `--project`, `--verify` | `--messaging` |
| opencode | plugin | MCP | `opencode.json` or `opencode.jsonc`, `mcp.punk` | `--project`, `--verify` | `--messaging` or `PUNK_MESSAGING=1` |
| copilot | hooks/punk.json | MCP | `~/.copilot/mcp-config.json`, `.copilot/mcp-config.json` or `$COPILOT_HOME/mcp-config.json` | `--project`, `--verify` | `--messaging` |
| antigravity | hooks.json | MCP | `~/.gemini/config/mcp_config.json` or `.agents/mcp_config.json` | `--project`, `--verify` | `--messaging` |
| hermes | CLI/Gateway shell hooks and Desktop plugin | MCP | `~/.hermes/config.yaml`, `mcp_servers.punk` | `--config`, `--verify` | `--messaging` |
| openclaw | plugin | MCP | `config.json`, `mcp.servers.punk` | `--home`, `--verify` | `PUNK_MESSAGING=1` |
| codex | hooks.json, `[features] hooks = true` | MCP | `$CODEX_HOME/config.toml` or `.codex/config.toml`, `[mcp_servers.punk]` | `--project`, `--verify` | `--messaging`, `--wake` |
| cline | native event files | MCP | `~/.cline/data/settings/cline_mcp_settings.json`, `CLINE_MCP_SETTINGS_PATH` or `--mcp-settings` | `--project`, `--verify` | `--messaging` |
| pi | extension | HTTP | `punk_whoami`, `punk_recall`, `punk_search`, `punk_remember` in the extension | `--project`, `--verify` | `PUNK_MESSAGING=1` |

All MCP connectors support `--verify`, `--no-mcp`, `--force`, `--api-key-env NAME`,
`--agent NAME` and `--no-skill`. Pi's `--verify` checks its HTTP namespace endpoint.
Use `--project` to install in the current repository where supported. Hermes
uses `--config` and OpenClaw uses `--home`. Cline installs native command skills
and supports [catch-up delivery](docs/agent-messaging.md#cline-file-hooks-catch-up-only)
on TaskStart and UserPromptSubmit in version 4.1.20 or later.

### Check the connection

```sh
punk connect verify --messaging             # probe the server without writing client files
punk connect opencode --messaging --verify  # install and check advertised capabilities
punk doctor opencode --messaging            # inspect the installation, read-only
```

Replace `opencode` with any client in the table for `punk doctor`. Add
`--project` to inspect a project installation. A failed check returns a nonzero
exit code. A setup failure means installation could not finish. A verification
failure after installation leaves the files in place. The MCP probe calls `whoami` with and without workspace roots and
requires all four delivery tools when messaging is requested. Compare its
namespaces with `whoami` in the actual session. For live delivery, check the
[listener after joining](docs/agent-messaging.md#opencode-quickstart-enable-bind-verify).
See [client diagnostics](docs/CONFIG.md#client-diagnostics) for the checks and limits.

Every `punk connect <agent>` except Cline also installs two skills where that agent loads skills from (`~/.claude/skills`, `$CODEX_HOME/skills`, `~/.agents/skills` for OpenCode, Cursor, Copilot and OpenClaw, `~/.gemini/config/skills`, `~/.hermes/skills/memory`, `~/.pi/agent/skills`; `--project` writes the project-local equivalent). `punk-memory` teaches retrieval, capability discovery, namespace permissions, claims and task reporting. `punk-plan` covers planning and review; commits and delivery actions still require user authorization. Pi's skills distinguish its four memory tools from MCP-only claim operations. Files without the managed marker are preserved; retaining that marker allows regeneration of the whole file, including manual edits. Global Codex skill reconciliation additionally preserves differing existing copies. Back up custom content before refreshing. `punk skill print --agent <name> [--name punk-memory|punk-plan]` previews the render; `--messaging` adds optional messaging guidance and `--no-skill` skips installation during connect.

<!-- codeops:trace repo=punk-records work_item=punk-agent-refresh-20261009 spec=docs/agent-messaging.md plan=agent-guidance test=internal/hookcli/agent_guidance_test.go doc=README.md -->

Codex asks once to trust the punk hook. Project installs read `PUNK_API_KEY` from the process environment. Global installs may use a private static header for Desktop launches.

| Agent | Wire up | Capture | Context injection |
|---|---|---|---|
| Claude Code | `punk connect claude-code` | hooks (SessionStart, UserPromptSubmit, PostToolUse, Stop) | native: SessionStart's `additionalContext` |
| Cursor | `punk connect cursor` | a hooks.json merge covering six events and a Punk MCP entry | a project rules file with `--project`, otherwise paste into Cursor Settings → Rules |
| OpenCode | `punk connect opencode` | a JS plugin written to `.opencode/plugins/` (or `~/.config/opencode/plugins/` without `--project`) | system-prompt injection once per session, via OpenCode's `experimental.chat.system.transform` hook (marked experimental upstream) |
| pi | `punk connect pi` | a TS extension written to `.pi/extensions/` (or `~/.pi/agent/extensions/` without `--project`; project-local extensions only load once pi has trusted the project) | system-prompt injection once per session, via pi's `before_agent_start` hook (fires once per submitted prompt upstream; gated here to the session's first prompt) |
| Antigravity CLI | `punk connect antigravity` | Merges `SessionStart`, `PreInvocation`, `PostToolUse` and `Stop` into `~/.gemini/config/hooks.json` or `.agents/hooks.json` with `--project`. The first invocation of each turn captures a nonempty `lastUserInput`. | `SessionStart` supplies memory via `injectSteps[].systemMessage.systemMessage`. Use `--messaging` for inbox delivery at `PreInvocation` and eligible `Stop` events. |
| GitHub Copilot CLI | `punk connect copilot` | punk's own `.github/hooks/punk.json` (or `~/.copilot/hooks/punk.json` without `--project`): SessionStart, UserPromptSubmit, PostToolUse, Stop, and SessionEnd, registered under their PascalCase names to select Copilot's snake_case "VS Code compatible" payload shape | additionalContext on SessionStart (documented in the hooks reference; fail-safe if ignored) |
| Hermes Agent | `punk connect hermes` | a `~/.hermes/config.yaml` merge of shell-hook entries (`on_session_start`, `pre_llm_call`, `post_tool_call`, `post_llm_call`); `on_session_end` is left unwired on purpose so its bare completed/interrupted pair cannot overwrite `post_llm_call`'s real assistant text on the same capture key. Hermes prompts for hook consent on first run unless `hooks_auto_accept` is set | native: `pre_llm_call` answers `{"context": ...}`, gated to the session's first turn via the payload's own `is_first_turn` |
| OpenClaw | `punk connect openclaw` | a JS plugin written to `~/.openclaw/plugins/punk-memory/` plus a `config.json` entry enabling it (`session_start`, `before_prompt_build`, `after_tool_call`, `agent_end`). Connecting also sets that entry's `hooks.allowConversationAccess` and `hooks.allowPromptInjection`, without which OpenClaw blocks the capture/injection hook | native: `before_prompt_build` returns `prependContext`, once per session |
| Codex CLI | `punk connect codex` | a `$CODEX_HOME/hooks.json` merge (SessionStart `startup\|resume`, UserPromptSubmit, PostToolUse, Stop) plus the `[features] hooks = true` flag and the punk MCP entry in `$CODEX_HOME/config.toml` inside a punk-managed block; accept the one-time hook-trust prompt | native: the same nested `hookSpecificOutput.additionalContext` envelope on SessionStart and UserPromptSubmit; set `[tui] terminal_title = []` to suppress upstream spinner title re-emission (the original user confirmed this stopped visible repetition) (see `docs/investigations/codex-0.153.4-terminal-spam.md`) |
| Cline | `punk connect cline` | six native hook files in the global Hooks directory or the project's `.clinerules/hooks` | catch-up on TaskStart and UserPromptSubmit in Cline 4.1.20+ |

### Seeding an existing codebase

Hook capture is forward-looking: it learns what happens after you connect,
so a repository with years of history starts empty. `punk seed` closes that
gap from a deterministic code-knowledge tool:

```sh
rinnegan map --json | punk seed rinnegan     # one fact per architecture domain
```

[Rinnegan](https://github.com/hypervisor-io/rinnegan) derives the domain
map from the AST, so the seed is reproducible rather than model-generated:
the same corpus yields a byte-identical index, every edge is tagged with
its provenance (`ast_exact` through `unresolved`), and nothing leaves the
machine. Run both as MCP servers and an agent gets `understand`/`lookup`
for what the code is alongside `recall`/`remember` for why it got that
way; `rinnegan install <agent>` prints its own registration.
Facts land under `/code-map/` in the same `agent-<dir>` namespace hook
capture uses, so a freshly connected agent opens already knowing the shape
of the tree. Re-seeding is delta-based: an unchanged domain writes nothing,
a changed one supersedes itself, and a domain that no longer exists is
tombstoned so a deleted package stops being injected. Facts you wrote by
hand under the same prefix are never touched.

`/code-map/` is deliberately the ordinary raw tier, not `/mental-models/`:
a derived map goes stale on the next commit, and the tier that is never
superseded is the wrong place for anything a machine regenerates.

What happens per session, whichever agent you wired up:

- session starts, prompts, tool calls, and final answers land as facts
  under `/agent-sessions/<id>/` in a per-project namespace (`agent-<dir>`),
  replay-deduped per key, secret-scrubbed when `memory.defense` is set, and
  picked up by the async enricher for embedding (if `ai.embeddings.model`
  is set) and entity extraction (if `memory.entities` and `ai.enabled` are
  on)
- on the next session start, context injection (see the matrix above)
  delivers a memory block: your profile card, the last session's rolling
  summary, known entities, then important and recent facts,
  token-budgeted (`memory.inject` selects the components; add
  `directives` for a fixed memory-usage note)
- with `ai.enabled` and `memory.session_summary_tokens` set, a rolling
  recursive summary per session (`/agent-sessions/<sid>/summary`) folds
  prior summary + new events every time enough new capture accumulates,
  so long sessions stay compressed mid-flight
- on every prompt after that, agents with a per-turn contract (Claude
  Code and Hermes today) also get a small prompt-scoped block: hybrid-
  search hits for the prompt text, minus everything the session was
  already shown, budgeted by `memory.turn_context_tokens` (default 600;
  0 disables)
- consolidation folds sessions into observations over time (with
  `ai.enabled` and `memory.consolidate_days` > 0); raw capture stops
  being retrievable after 30 days, and rows are physically purged only
  once `memory.retention_days` enables the hourly sweep. Passes are
  dream-scheduled per namespace - enough new writes (20), a 30-minute
  idle debounce so a mid-burst region isn't consolidated between two
  writes, at least 6h between passes, at most 24h behind any activity -
  and a quiet namespace is skipped entirely. `punk consolidate [--ns]`
  runs a pass immediately, and `diagnose` reports
  `last_consolidated_at` + `writes_since_consolidation`

A cross-project **profile card** can be included in a
session-start block when the caller can read `user-profile`: stable user-managed facts about you,
kept under `/profile/` in the global `user-profile` namespace and capped
at 40 entries. Manage it with:

```sh
punk card add "Prefers table-driven tests"
punk card add --key timezone "Works from IST"
punk card list
punk card remove --key timezone
```

Environment for the hook or plugin process: `PUNK_URL` (default
`http://localhost:9090`), `PUNK_API_KEY` (required once API keys exist).
Capture is fail-open: a dead server never breaks the coding session.

If the `punk` binary is moved or removed after connecting, rerun `punk
connect <target>` to repoint the hook entries at the new path: Cursor's
`beforeSubmitPrompt` entry invokes `punk` directly and fails per Cursor's
own hook-error semantics if that path is gone, unlike capture elsewhere,
which stays fail-open.

Captured tool output re-enters the next session's context, so untrusted
content an agent reads can come back as injected context; set
`memory.defense` (`redact` or `block`) to scrub secrets at capture, and
review what lands under `/agent-sessions/` when working in untrusted
repos.

Mine recurring investigations into skill drafts (needs `ai.enabled`; reads
`config.yaml` by default, `--config` to override):

```sh
punk skills propose --min-count 3      # writes proposed-skills/<slug>/SKILL.md
punk skills insights --ns agent-myproj # distills a project's memory into
                                       # proposed-insights/<ns>/CLAUDE-additions.md -
                                       # style/workflow/architecture/gotcha rules, each
                                       # citing the fact IDs behind it; merge by hand,
                                       # punk never edits CLAUDE.md itself
```

## Declaring an agent

```markdown
---
name: database
version: 0.2.0
description: Database domain specialist
autonomy: propose            # observe | advise | propose | auto
triggers:
  - source: incidents
    labels: { domain: database }
tools: [incidents__*]
skills: [db-connection-triage, db-lock-contention]
budgets: { tokens: 120000, tool_calls: 30 }
---
You are the database domain agent. Work the evidence...
```

Drop it in `specs/agents/`, and the running coordinator validates and
hot-swaps it (bad edits keep the previous snapshot; in-flight tasks finish
on the version they started with). Skills are
[agentskills.io](https://agentskills.io)-conformant `SKILL.md` folders.

## Interfaces

| Surface | What |
|---|---|
| REST `/v1` | tasks, proposals, memory, webhook intake, agent hooks - bearer-keyed (`punk apikey create`) |
| MCP | `punk mcp` (stdio) or `/mcp` (HTTP). Connect selects the lean `agent` toolset: memory reads/writes, `search_skills`/`load_skill`, registration, taskboards, claims and feedback. Messaging adds four message tools and `list_region_members`. The `full` toolset adds domain-agent tasks, history, relationship editing, diagnostics and other operator tools; inspect `tools/list` for the actual server capabilities. |
| A2A (in) | `POST /v1/a2a` (Agent2Agent v0.3 JSON-RPC + SSE): `message/send`, `message/stream`, `tasks/{get,cancel,resubscribe}`, push configs; card at `/.well-known/agent-card.json` |
| A2A (out) | delegate to foreign agents: `punk a2a card\|send` (CLI) or the `delegate` MCP tool over `a2a.remotes` |
| CLI | `demo` / `doctor` / `verify` / `serve` / `migrate` / `validate` / `apikey` / `export` + `import` (memory JSONL) / `a2a` / `itbench` / `membench` / `hook` / `connect` / `skills` |
| Evals | `punk replay` (golden-ledger trajectory), `punk itbench run` (ITBench SRE faulty-entity scoring), `punk membench` (recall@k + MRR) |
| OTel | `invoke_agent`, `chat`, `execute_tool`, `task.route` spans, OTLP export |

Agents should ask for `format: compact` (MCP) or `?format=compact` (HTTP): each hit becomes key, clipped body, score and flags, which is what an agent needs to judge relevance and roughly a third of the tokens of a full fact. Put exact identifiers, error strings or file names in `anchors`; each becomes an extra phrase-match route in the fusion rather than a filter. Pass `repo_revision` to have code-map facts seeded from another revision flagged `stale`.

With `ai.embeddings.provider: local`, punk embeds in-process with a pinned static model (about 31 MB, downloaded once from huggingface.co) and needs no Ollama. Run `punk embed-backfill --ns <ns> --force` after switching providers or upgrading past a release that changed the embedding input.

## Task board

Agents coordinate through `/tasks/<id>` facts; the task board reads them back as data. `list_tasks` (MCP) or `GET /v1/namespaces/<ns>/tasks` returns one row per task with its parsed state (`pending`, `in_progress`, `review`, `blocked`, `done`), the first line of its status, `depends_on`, the live claim holder and lease, whether it is `ready` (pending, unclaimed, dependencies done), plus `next`, per-state counts and the region's members with `last_seen_at`.

`await_tasks` (MCP) or `GET /v1/namespaces/<ns>/tasks?wait=55` blocks until a task, status or claim changes in the namespace, then returns the board with `changed` and the keys that fired. `set_task_status` (MCP) or `POST /v1/namespaces/<ns>/tasks/<id>/status` writes the status fact in the canonical shape with structured attributes; `done` and `blocked` release the caller's claim on the task.

Give each concurrent worker a session-unique coordination ID, not a shared
`user@host`. Use it consistently for registration, claim/release `holder` and
status `agent`. Claim the task and shared files before editing; renew leases
before expiry. A heartbeat does not renew a lease, and an old member timestamp
does not cancel a live claim. Check `released_claim` on terminal status writes
and release separate file claims yourself. A status fact, message ACK or worker
completion report is not independent evidence that the work passed review.

```json
{
  "namespace": "punk-task-board",
  "next": "D3",
  "counts": {"total": 6, "pending": 3, "in_progress": 1, "review": 0, "blocked": 0, "done": 2},
  "tasks": [
    {"id": "D1", "title": "memory.ListTasks and taskboard.Build", "state": "done", "status": "done: 1a2b3c board added; tests: go test ./internal/taskboard/", "updated_at": "2026-09-05T10:02:11Z", "by": "worker-1", "ready": false},
    {"id": "D3", "title": "list_tasks, await_tasks, HTTP board", "state": "pending", "depends_on": ["D1", "D2"], "ready": true}
  ],
  "members": [{"namespace": "punk-task-board", "agent": "worker-1", "role": "worker", "joined_at": "...", "last_seen_at": "..."}]
}
```

Every coordination call by a registered agent updates its `last_seen_at`, so a quiet region can be told apart from a dead one. A holder re-claiming its own key extends the lease.

## Operator console

Open `/ui` to check **Overview**, **Board**, **Memory**, **Messages**, **Agents**
and **Runtime**. Start at `/ui#setup` for a two-agent demo, connection checks
and a write-and-recall exercise. The Board shows task dependencies and the
handoff timeline. Memory includes ranked search, revision history and linked
evidence. Review proposed changes in Runtime before recording a decision.

The console follows live events and periodically reconciles with the server.
Global counts come from a cached overview. The Board updates its selected
namespace from the same response as its columns. See the
[operator guide](docs/operator-console.md) for upgrades, API examples,
approval rules and testing instructions.

## Brain view

Open `/` or `/brain` to see activity by namespace. The home page links to the
console and connection guide. A keyed server prompts you to sign in through
the console. Both pages use the same browser credential. The activity log
and navigation also work without WebGL.

The brain mesh is derived from BodyParts3D (CC BY-SA 2.1 JP). Attribution
lives in `internal/api/ui/mesh/NOTICE` and is served at `/brain/mesh/NOTICE`.
Use `scripts/brain-mesh/build.py` to rebuild the mesh.

```sh
punk brain            # print the brain URL of a running server
punk brain --open     # ...and open it in the default browser
punk brain serve      # start the server and print the brain URL first
```

The page loads one snapshot and then follows the event stream.

`GET /v1/brain/snapshot`: per-namespace counts, members, claims, task tallies and the 5-minute write rate, sorted by most recent write:

```json
{
  "version": "v1.6.0",
  "now": "2026-09-04T03:20:11Z",
  "namespaces": [
    {
      "name": "agent-codehamsa",
      "facts": 412, "observations": 3, "models": 0,
      "members": [{"namespace":"agent-codehamsa","agent":"worker-2","role":"worker","joined_at":"..."}],
      "claims":  [{"namespace":"agent-codehamsa","key":"/tasks/S1A-4","holder":"worker-2","claimed_at":"...","expires_at":"..."}],
      "tasks": {"total": 261, "done": 12, "blocked": 1, "pending": 248},
      "writes_5m": 17,
      "last_write_at": "2026-09-04T03:19:58Z"
    }
  ]
}
```

`GET /v1/brain/events`: server-wide SSE of bus events, one JSON envelope per event; a `hello` frame comes first and `: ping` keepalives run every 15 seconds:

```
event: memory
data: {"ts":"2026-09-04T03:20:12Z","kind":"memory","namespace":"agent-codehamsa","key":"/tasks/S1A-4/status","data":{"action":"add","writer":"worker-2","namespace":"agent-codehamsa","key":"/tasks/S1A-4/status"}}
```

## Repo map

```
cmd/punk/          one binary: serve, migrate, validate, apikey, mcp, export, import
internal/
  spec, registry    agent/skill/policy parsing + hot-reload snapshots
  task              event-sourced ledger, budgets, leases
  route             deterministic router, recorded decisions
  agent             investigation runtime, subagents, evidence contract
  policy            autonomy ladder, action classes, proposals
  memory            fact store: scored recall, bridges, observations,
                    mental models, reconciliation, salience, temporal
                    parsing, per-ns secret scrub, token budgets, doc ingest,
                    entity graph (opt-in), cross-encoder rerank (opt-in)
  reflect           agentic hierarchical retrieval, validated citations
  membench          deterministic recall benchmark (recall@k, MRR)
  llm, mcpclient    OpenAI-compatible profiles, MCP tool pool
  mcpserver, api    the two front doors (same service layer)
  region            brain regions, agent registration, work-claim leases
specs/              the shipped database pack (agent + 4 skills + policy)
docs/               operator documentation (configuration reference)
site/               GitHub Pages landing page
```

## Documentation

- [docs/CONFIG.md](docs/CONFIG.md) - every configuration key, with defaults

## License

Punk Records is free software, dual-licensed under **LGPL-2.1 or LGPL-3.0**,
at your option - the same arrangement [Ceph](https://github.com/ceph/ceph/blob/main/COPYING)
uses, and for the same reason: the version 3 option keeps the code combinable
with Apache-2.0 software, which punk already depends on.

```
SPDX-License-Identifier: LGPL-2.1-only OR LGPL-3.0-only
```

Full texts: [COPYING-LGPL2.1](COPYING-LGPL2.1), [COPYING-LGPL3](COPYING-LGPL3),
and [COPYING-GPL3](COPYING-GPL3) (LGPL-3.0 is written as additional permissions
on top of GPL-3.0, so its text is needed to read LGPL-3.0). Summary in
[LICENSE](LICENSE).

Copyright (c) 2026 ServerGurus and contributors. Trademarks are not licensed:
the software is free, the names are not. Licensing inquiries:
legal@servergurus.com.
