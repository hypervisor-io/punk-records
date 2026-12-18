# Operate Punk Records

## Upgrade an existing server

1. Back up the database. Use `punk backup --out before-upgrade.db` for SQLite or the PostgreSQL backup procedure for your deployment. See [transfer and recovery](transfer.md).
2. Pause writers and stop old server binaries before migrating. Check which database is selected by your configuration and environment.
3. Run `punk migrate --config config.yaml up` with the new binary. Confirm the applied version with `punk migrate --config config.yaml status` before restarting the server.
4. Check any work already in progress with the affected agents. A migration cannot stop a worker that received a conflicting lease before the upgrade.

Migration 0029 closes duplicate unreleased claims and adds a unique index on each namespace and key. It keeps the highest-ID unexpired lease when one exists. If all have expired, it keeps the highest-ID expired row until takeover. The remaining rows retain their ownership history. A downgrade cannot restore conflicting ownership.

Migration 0030 adds the reviewer and reason to proposal records. Pre-upgrade decisions keep unknown attribution. Export the decision history before rolling back a schema change.

Migration 0031 records delivery attempts, the last error and the next retry time for outbox events. If an earlier build recorded `outbox_attempts` as 0029, the upgrade moves that entry to 0031 and applies the missing migrations. Existing queued events keep their retry state.

After five failed attempts, automatic delivery stops. Inspect `memory_outbox` for undelivered rows with `attempts >= 5` and review `last_error`. Hourly maintenance removes delivered events after 24 hours and released claims and finished pipeline runs after seven days. It preserves undelivered events, active claims and pending or running work.

## Start and connect

Open `/ui#setup` on the running server. A keyless installation permits anyone who can reach it to use the API. On the server, create a key with `punk apikey create --name operator`. Store the printed key and enter it in the console. The console and `/brain` share the `amk` browser credential for this origin. Sign out on shared devices.

`punk demo` uses temporary SQLite storage and scripted workers. Its elapsed times measure the example run locally. It does not connect to your project. For a real handoff, follow the client commands under **Connect an agent**, restart your client and compare the reported namespace with the selected namespace. Send the write prompt in one session and the recall prompt in a second session. This exercise creates one test record in your selected namespace. Inspect the matching key, writer and timestamp in **Memory**.

See [client diagnostics](CONFIG.md#client-diagnostics) for the scope of verification. A server advertising messaging tools does not establish that a particular inbox has a live listener.

## Inspect a namespace

Each route below uses `GET /v1/namespaces/{ns}/` followed by the path shown. The namespace read grant applies when authorization is enabled.

| Path | What to expect |
| --- | --- |
| `tasks?columns=1&state=open&limit=20` | One board response with up to 20 rows per state. Omit `state` to include completed tasks, newest completed first. Use a single state without `columns` for offset paging. |
| `handoffs?limit=50` | Up to 100 recent claims, releases, expirations, messages, acknowledgements and task status changes, newest first. Message previews are limited to 240 characters. Viewing the timeline leaves the inbox unchanged. |
| `memories/explore?q=rollout&limit=50&offset=0` | Ranked live previews and a `more` flag. Session records are excluded before paging unless `sessions=1` is supplied. Up to 200 rows per page. |
| `memories/detail?key=%2Fdecisions%2Frollout` | Exact-key history, including tombstones, plus up to 25 active links in each direction. History defaults to ten revisions and accepts `limit` up to 50 and `offset`. |
| `memories/quality` | Counts and up to ten example keys per group for observations with newer evidence, records with outgoing contradiction links and revisions with no recorded search hits. |

The explorer uses lexical relevance. SQLite displays BM25 and PostgreSQL displays `ts_rank`, with higher scores first. Compare scores within a single search. The existing `memories/search` endpoint and agent retrieval behavior are unchanged. A zero hit count can include records read directly. Inspect the evidence before removing anything.

Live events prompt a refresh of the current view. The console also polls periodically for missed events and falls back to five-second checks if the stream is unavailable. Cross-namespace totals use a 20-second server cache with background refresh, so a new namespace can take another poll to appear. The header shows the snapshot age. Active search results stay in place until you search again or switch views.

## Review a change

In **Runtime**, open **Review change**. Check the target, exact parameters, task evidence, requester and deadline. When the ledger lacks a matching proposal event, the requester is unknown. Enter a reason and choose an action. The executing system is responsible for enforcing separation between requester and approver.

- `PATCH /v1/proposals/{id}` accepts `{"status":"rejected","reason":"Missing capacity evidence"}`. The API retains optional `reason` and `external_ref` for existing consumers. The console requires a reason.
- The server takes the reviewer from the verified subject, then the key ID, or `operator` on a keyless installation. A request body cannot override the reviewer.
- A proposal can move from `proposed` to `submitted` or directly to a final decision. A submitted proposal can be approved, rejected or expired. An identical retry returns the existing decision. A conflicting change returns HTTP 409. The status change and task event commit together.
- Reopen the task ledger to inspect the recorded decision. **Add correction** appends a separate event. The equivalent request is `POST /v1/proposals/{id}/corrections` with `{"reason":"This referred to staging"}`. Each successful POST adds a note. Contact the consumer to cancel an execution or request a new proposal for a changed decision.

## Check a local build

The UI is embedded. Rebuild the committed Tailwind output after editing the console HTML, JavaScript or CSS source. The browser test starts a private server with a temporary database and Chrome profile. Use Node 22 or newer and set `CHROME_BIN` to the Chromium executable if `google-chrome` is unavailable.

```sh
bash scripts/build-ui.sh
make build
make test-ui
node scripts/console-smoke.mjs
sh deploy/test-compose.sh
```
