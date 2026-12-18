# Transfer and verify memory

Use a JSONL transfer to move one namespace's memory and typed links between
SQLite and PostgreSQL. Use a database backup for disaster recovery. A namespace
export excludes grants, task ledgers, messages, pipeline jobs, outbox events and
other database state. Keep configuration, specs and credentials separately.

## Move a namespace

Use matching Punk versions, an empty destination and the same embedding model
if you rely on vector search. Confirm both configuration files point to the
intended databases. Environment variables `PUNK_DB_DRIVER` and `PUNK_DB_DSN`
override file settings. Keep both namespaces idle until verification finishes.
Even a search can change a ranking counter.

```sh
set -eu
umask 077
unset PUNK_DB_DRIVER PUNK_DB_DSN
punk migrate --config destination.yaml up
punk export --config source.yaml --ns repo-main > repo-main.jsonl
punk verify --config source.yaml --ns repo-main < repo-main.jsonl
punk import --config destination.yaml --ns repo-main < repo-main.jsonl
punk verify --config destination.yaml --ns repo-main < repo-main.jsonl
```

Check the export command's exit status before importing. Keep the original file
private. It includes deleted and expired text, metadata and stored embeddings.
The destination can use a different namespace name. Revision IDs are globally
unique within a database, so use a separate database when copying the same IDs.

Verification compares SHA-256 digests of the original stream and a fresh
deterministically ordered export. It exits nonzero on a difference, including
missing records, additional records, policy changes, edits to the JSONL file
or changes in ranking data. Both exports cover the complete history and graph
in one database snapshot. Use the original bytes including line endings.

Before switching clients, compare the same representative queries on each
server. For example, use the following requests with the same namespace, key
and historical instant. Pick an instant between a revision and its replacement.

| Check | GET request |
| --- | --- |
| Live facts and expiry | `/v1/namespaces/repo-main/memories?prefix=/plan` |
| Historical window | `/v1/namespaces/repo-main/memories?prefix=/plan&as_of=2026-01-03T10:00:30Z` |
| Revisions and live typed links | `/v1/namespaces/repo-main/memories/detail?key=/plan` |

Keep the source available until these checks pass. For a mismatch, check
destination policy and concurrent writes first. Import skips existing revision
IDs and existing link identities. Replaying a file cannot repair an existing
row with different content. Retry in a fresh destination after resolving the
difference.

## JSONL version 2

Each UTF-8 line is a JSON object carrying `version: 2`. Timestamps use UTC
with nine fractional digits. Revisions come first in creation and ID order,
then edges in source key, target key and type order. An import counts every
revision and edge. Malformed input, an unsupported version or a database error
rolls back that import. The maximum line size is 64 MiB.

- Revisions carry `id`, `key`, `action`, `body`, `attributes`, `author`,
  `writer`, `task_id`, `source_ref`, `confidence`, `expires_at`, `importance`,
  `access_count`, `feedback_weight` and `reinforcements`. Actions include
  tombstones. The importer computes the deduplication hash from stored content.
- An edge has a nested `link` object carrying `from_key`, `to_key`, `link_type`,
  `weight` and optional `description`. Closed links retain their history.
- Both record types carry `created_at`, `valid_at`, an optional `invalid_at`
  and an optional base64 `embedding`. Empty or unset fields can be omitted.
  The validity window includes its start and excludes its end.
- The destination's namespace defense policy takes precedence over its global
  setting. It checks revision bodies and link descriptions. Redactions discard
  the original embedding. Blocks skip that record. Both generate defense audit
  events with labels and fingerprints. Inspect warnings before switching
  clients. Attributes, keys and provenance fields can contain sensitive data.
- Legacy unversioned files and version 1 rows are partial transfers. The importer
  uses creation order within each key to reconstruct missing validity windows,
  including tombstones. Missing expiry, provenance, ranking signals, embeddings
  and links cannot be inferred. The CLI warns on these files. An old export
  cannot pass exact v2 verification. Re-export from the original database with
  the current binary whenever possible.

## Verify a SQLite snapshot

```sh
punk backup --config source.yaml --out snapshot.db
punk verify --backup snapshot.db
```

Backup reserves a new file, runs `VACUUM INTO`, then checks SQLite integrity,
core migration and memory tables, and foreign keys. The second command repeats
the checks after storage or transport. It opens a standalone snapshot read-only
and ignores journals. Never use it on a live WAL database. These checks detect
structural damage. They cannot establish that a valid file came from the intended
database or contains the expected application records.

To rehearse recovery, copy a verified snapshot to a fresh path, point a separate
configuration at the copy, run `punk migrate --config restore.yaml status` and
repeat the namespace verification against the copy. Keep the original snapshot
unchanged. Use `pg_dump` and a test restore for PostgreSQL backups.
