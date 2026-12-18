-- The proposal row shows the latest review. Prior transitions and
-- decisions are preserved by the append-only task ledger.
ALTER TABLE proposals ADD COLUMN reviewer TEXT NOT NULL DEFAULT '';
ALTER TABLE proposals ADD COLUMN reason TEXT NOT NULL DEFAULT '';
