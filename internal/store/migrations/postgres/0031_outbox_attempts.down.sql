-- Rollback drops outbox retry metadata, preserving queued/delivered rows.
ALTER TABLE memory_outbox DROP COLUMN next_attempt_at;
ALTER TABLE memory_outbox DROP COLUMN last_error;
ALTER TABLE memory_outbox DROP COLUMN attempts;
