-- The store log keeps one leaf per retained write, with historical sequence
-- gaps where schema 13 removed old record kinds.
CREATE TABLE log (
    seq INTEGER PRIMARY KEY NOT NULL CHECK (seq > 0),
    kind TEXT NOT NULL COLLATE BINARY CHECK (kind IN ('item_change', 'source_withdrawal', 'note', 'path_move')),
    record_id BLOB NOT NULL CHECK (typeof(record_id) = 'blob' AND length(record_id) = 32 AND record_id != zeroblob(32)),
    source_id BLOB NOT NULL CHECK (length(source_id) = 32 AND source_id != zeroblob(32)) REFERENCES sources(id) ON DELETE RESTRICT,
    leaf_hash BLOB NOT NULL CHECK (typeof(leaf_hash) = 'blob' AND length(leaf_hash) = 32),
    change_agent TEXT NOT NULL DEFAULT '',
    change_at_usec INTEGER NOT NULL DEFAULT 0,
    change_why TEXT NOT NULL DEFAULT '',
    UNIQUE (kind, record_id)
) STRICT;

CREATE INDEX log_source_kind_seq_idx ON log(source_id, kind, seq);
CREATE INDEX log_source_seq_idx ON log(source_id, seq);

-- A removed tail sequence must not be reused, even when no log rows survive.
CREATE TABLE log_migration_tail (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    seq INTEGER NOT NULL CHECK (seq >= 0)
) STRICT;
INSERT INTO log_migration_tail(singleton, seq) VALUES (1, 0);
