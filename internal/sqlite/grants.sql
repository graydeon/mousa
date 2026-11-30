CREATE TABLE grant_events (
    id BLOB PRIMARY KEY NOT NULL CHECK (length(id) = 32),
    record_json BLOB NOT NULL,
    principal TEXT GENERATED ALWAYS AS (json_extract(CAST(record_json AS TEXT), '$.principal')) NOT NULL,
    direction TEXT GENERATED ALWAYS AS (json_extract(CAST(record_json AS TEXT), '$.direction')) NOT NULL,
    target TEXT GENERATED ALWAYS AS (json_extract(CAST(record_json AS TEXT), '$.target')) NOT NULL
) STRICT;

CREATE INDEX grant_events_principal_idx ON grant_events(principal, direction, target);

CREATE TABLE collection_member_events (
    id BLOB PRIMARY KEY NOT NULL CHECK (length(id) = 32),
    record_json BLOB NOT NULL
) STRICT;
