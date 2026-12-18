-- Superseded leases stay closed.
DROP INDEX idx_claims_active;
CREATE INDEX idx_claims_active ON work_claims(namespace, key) WHERE released_at IS NULL;
