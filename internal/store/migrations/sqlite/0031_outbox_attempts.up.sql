-- Add delivery attempt tracking and exponential backoff state to outbox rows.
ALTER TABLE memory_outbox ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memory_outbox ADD COLUMN last_error TEXT NOT NULL DEFAULT '';
ALTER TABLE memory_outbox ADD COLUMN next_attempt_at TEXT;
