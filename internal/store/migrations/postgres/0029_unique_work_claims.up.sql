-- Prior writers could leave multiple open rows. Keep the newest live
-- lease, falling back to the latest row when the entire group has expired.
-- Closing the others preserves the original acquisition history.
LOCK TABLE work_claims IN SHARE ROW EXCLUSIVE MODE;
WITH cutoff AS (SELECT to_char(statement_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US000"Z"') AS at),
ranked AS (
    SELECT id, ROW_NUMBER() OVER (
        PARTITION BY namespace, key
        ORDER BY (expires_at > cutoff.at) DESC, id DESC
    ) AS position
    FROM work_claims CROSS JOIN cutoff
    WHERE released_at IS NULL
)
UPDATE work_claims SET released_at = (SELECT at FROM cutoff)
WHERE id IN (SELECT id FROM ranked WHERE position > 1);

DROP INDEX idx_claims_active;
CREATE UNIQUE INDEX idx_claims_active ON work_claims(namespace, key) WHERE released_at IS NULL;
