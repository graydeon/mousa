-- The one Mousa store schema. Open sets application_id and user_version after
-- applying it; a store with any other identity or version is refused.

CREATE TABLE sources (
  id BLOB PRIMARY KEY NOT NULL
    CHECK (length(id) = 32 AND id <> zeroblob(32)),
  record_json BLOB NOT NULL CHECK (length(record_json) > 0)
) STRICT;

CREATE TABLE collections (
  name TEXT PRIMARY KEY NOT NULL
    CHECK (length(name) BETWEEN 1 AND 64 AND name GLOB '[a-z0-9]*'
      AND name NOT GLOB '*[^a-z0-9._-]*')
) STRICT;

CREATE TABLE collection_sources (
  collection TEXT NOT NULL REFERENCES collections(name) ON DELETE RESTRICT,
  source_id BLOB NOT NULL REFERENCES sources(id) ON DELETE RESTRICT,
  PRIMARY KEY (collection, source_id)
) STRICT;

CREATE TABLE observations (
  id BLOB PRIMARY KEY NOT NULL
    CHECK (length(id) = 32 AND id <> zeroblob(32)),
  source_id BLOB NOT NULL
    CHECK (length(source_id) = 32 AND source_id <> zeroblob(32))
    REFERENCES sources(id) ON DELETE RESTRICT,
  record_json BLOB NOT NULL CHECK (length(record_json) > 0)
) STRICT;

CREATE INDEX observations_source_id_idx ON observations(source_id);

CREATE TABLE artifacts (
  id BLOB PRIMARY KEY NOT NULL
    CHECK (length(id) = 32 AND id <> zeroblob(32)),
  observation_id BLOB NOT NULL
    CHECK (length(observation_id) = 32 AND observation_id <> zeroblob(32))
    REFERENCES observations(id) ON DELETE RESTRICT,
  record_json BLOB NOT NULL CHECK (length(record_json) > 0)
) STRICT;

CREATE INDEX artifacts_observation_id_idx ON artifacts(observation_id);

CREATE TABLE representations (
  id BLOB PRIMARY KEY NOT NULL
    CHECK (length(id) = 32 AND id <> zeroblob(32)),
  record_json BLOB NOT NULL CHECK (length(record_json) > 0)
) STRICT;

CREATE TABLE representation_inputs (
  representation_id BLOB NOT NULL
    CHECK (length(representation_id) = 32 AND representation_id <> zeroblob(32))
    REFERENCES representations(id) ON DELETE RESTRICT,
  ordinal INTEGER NOT NULL CHECK (ordinal >= 0),
  input_kind TEXT NOT NULL CHECK (input_kind IN ('artifact', 'representation')),
  artifact_id BLOB
    CHECK (artifact_id IS NULL OR
      (length(artifact_id) = 32 AND artifact_id <> zeroblob(32)))
    REFERENCES artifacts(id) ON DELETE RESTRICT,
  input_representation_id BLOB
    CHECK (input_representation_id IS NULL OR
      (length(input_representation_id) = 32 AND input_representation_id <> zeroblob(32)))
    REFERENCES representations(id) ON DELETE RESTRICT,
  PRIMARY KEY (representation_id, ordinal),
  CHECK (
    (input_kind = 'artifact' AND artifact_id IS NOT NULL AND input_representation_id IS NULL)
    OR
    (input_kind = 'representation' AND artifact_id IS NULL AND input_representation_id IS NOT NULL)
  )
) STRICT;

CREATE INDEX representation_inputs_artifact_id_idx
  ON representation_inputs(artifact_id)
  WHERE artifact_id IS NOT NULL;

CREATE INDEX representation_inputs_representation_id_idx
  ON representation_inputs(input_representation_id)
  WHERE input_representation_id IS NOT NULL;

CREATE TABLE segments (
  id BLOB PRIMARY KEY NOT NULL
    CHECK (length(id) = 32 AND id <> zeroblob(32)),
  representation_id BLOB NOT NULL
    CHECK (length(representation_id) = 32 AND representation_id <> zeroblob(32))
    REFERENCES representations(id) ON DELETE RESTRICT,
  selector_start BLOB NOT NULL CHECK (length(selector_start) = 8),
  selector_end BLOB NOT NULL
    CHECK (length(selector_end) = 8 AND selector_start < selector_end),
  record_json BLOB NOT NULL CHECK (length(record_json) > 0)
) STRICT;

CREATE INDEX segments_representation_id_idx ON segments(representation_id);

CREATE TABLE source_withdrawals (
  id BLOB PRIMARY KEY NOT NULL CHECK (length(id) = 32 AND id <> zeroblob(32)),
  source_id BLOB NOT NULL
    CHECK (length(source_id) = 32 AND source_id <> zeroblob(32))
    REFERENCES sources(id) ON DELETE RESTRICT,
  occurred_at_usec INTEGER NOT NULL CHECK (occurred_at_usec > 0),
  record_json BLOB NOT NULL CHECK (length(record_json) > 0)
) STRICT;

CREATE INDEX source_withdrawals_source_id_idx ON source_withdrawals(source_id);

CREATE TABLE source_ingest_state (
  source_id BLOB PRIMARY KEY NOT NULL
    CHECK (length(source_id) = 32 AND source_id <> zeroblob(32))
    REFERENCES sources(id) ON DELETE RESTRICT,
  collection_state TEXT NOT NULL CHECK (collection_state IN ('active', 'withdrawn')),
  current_withdrawal_id BLOB
    CHECK (current_withdrawal_id IS NULL OR (length(current_withdrawal_id) = 32 AND current_withdrawal_id <> zeroblob(32)))
    REFERENCES source_withdrawals(id) ON DELETE RESTRICT,
  CHECK ((collection_state = 'active' AND current_withdrawal_id IS NULL)
      OR (collection_state = 'withdrawn' AND current_withdrawal_id IS NOT NULL))
) STRICT;

CREATE TABLE lexical_scopes (
  id INTEGER PRIMARY KEY CHECK (id > 0),
  source_ids BLOB NOT NULL UNIQUE
    CHECK (length(source_ids) BETWEEN 32 AND 4096 AND length(source_ids) % 32 = 0)
) STRICT;

CREATE INDEX lexical_scopes_first_source_idx ON lexical_scopes(substr(source_ids, 1, 32));

CREATE TABLE segment_lexical_rows (
  rowid INTEGER PRIMARY KEY,
  scope_id INTEGER NOT NULL REFERENCES lexical_scopes(id) ON DELETE RESTRICT,
  segment_id BLOB NOT NULL UNIQUE
    CHECK (length(segment_id) = 32 AND segment_id <> zeroblob(32))
    REFERENCES segments(id) ON DELETE RESTRICT
) STRICT;

CREATE INDEX segment_lexical_rows_scope_idx ON segment_lexical_rows(scope_id);

CREATE VIRTUAL TABLE segment_lexical_fts USING fts5(
  text,
  content_sha256 UNINDEXED,
  tokenize='unicode61 remove_diacritics 2'
);

CREATE TABLE local_items (
  source_id BLOB NOT NULL REFERENCES sources(id) ON DELETE RESTRICT,
  item_id TEXT NOT NULL CHECK (length(item_id) > 0),
  representation_id BLOB NOT NULL REFERENCES representations(id) ON DELETE RESTRICT,
  active INTEGER NOT NULL CHECK (active IN (0, 1)),
  activation_seq INTEGER REFERENCES log(seq) CHECK (activation_seq IS NULL OR (activation_seq > 0 AND active = 1)),
  path TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (source_id, item_id)
) STRICT;

CREATE INDEX local_items_active_representation_idx
ON local_items(source_id, representation_id) WHERE active = 1;

CREATE TABLE item_changes (
  id BLOB PRIMARY KEY NOT NULL CHECK (length(id) = 32 AND id != zeroblob(32)),
  source_id BLOB NOT NULL REFERENCES sources(id) ON DELETE RESTRICT,
  record_json BLOB NOT NULL CHECK (length(record_json) > 0)
) STRICT;

-- Immutable durable notes. A note owns exactly one local item whose
-- representation holds the exact note bytes; the canonical record carries the
-- author and content digest.
CREATE TABLE notes (
    id BLOB PRIMARY KEY NOT NULL CHECK (typeof(id) = 'blob' AND length(id) = 32 AND id != zeroblob(32)),
    source_id BLOB NOT NULL CHECK (typeof(source_id) = 'blob' AND length(source_id) = 32 AND source_id != zeroblob(32)),
    item_id TEXT NOT NULL CHECK (typeof(item_id) = 'text' AND length(item_id) > 0),
    record_json BLOB NOT NULL CHECK (typeof(record_json) = 'blob' AND length(record_json) > 0),
    UNIQUE (source_id, item_id),
    FOREIGN KEY (source_id, item_id)
        REFERENCES local_items(source_id, item_id) ON DELETE RESTRICT
) STRICT;
