# Test fixtures

The schema 7 to 9 fixtures were removed: stores older than schema 11 migrate with an earlier release first. The schema-10 fixture stays for the refusal test.

## Schema-10 fixture

`schema10_fixture.sqlite.gz` is the synthetic schema-9 fixture upgraded by
the schema-10 binary at `79a33b6`. It retains its note with a citation,
query trails, request history, and restored document activation. The same
binary also ran `access --source second --create allow`, `collection create
sample`, and `collection add --source second sample` before compression
with `gzip -n`. No principal or token is stored in the fixture.

## Schema-11 fixture

`schema11_fixture.sqlite.gz` is the synthetic schema-10 fixture upgraded by the
unmodified `3233133` binary. Generation used a `git archive` of that commit in
fresh scratch, decompressed `schema10_fixture.sqlite.gz`, then ran:

    mousa -store STORE migrate --offline
    mousa -store STORE agent grant fixture-reader --read source:fixture-docs
    mousa -store STORE verify

Verification reported nonzero note, trail, request, grant and collection-member
counts. The closed store was compressed with `gzip -n -c`; no SQLite CLI or live
store was used.

## Schema-12 fixture

`schema12_fixture.sqlite.gz` starts from the schema-11 fixture and was built
with the `5534521` CLI. After `migrate`, `sync` adds a document to
`fixture-docs`, `query` and `remember --from` cite it in `fixture-notes`,
and `move` relocates it without changing its item ID. The fixture also has a
superseded note, a document with an imported origin timestamp, and documents
in two hidden sources: one denied with `access deny`, the other withdrawn.
A note exported from a second synthetic store and then imported supplies
the foreign citation. A final `query` leaves a trail at the highest old
log sequence. The closed database passed `verify` before `gzip -n -c`.
