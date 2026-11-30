# Stored query trail v1

A `mousa.trail.v1` record describes a lexical query, its source decisions,
its candidate ranking, and what fit in the byte budget. A receipt carries
the exact stored record. The caller view returned by the HTTP API omits
some of these fields.

Every answer's trail is durable before the answer is returned. An offline
query writes the trail and its log leaf in one transaction. A served query
first writes the exact trail bytes to the request stage (`STORE.stage`) and
the daemon appends them to the log just after, so the trail's leaf can follow
later writes. In both cases the leaf follows the trail's snapshot (`as_of` is
below its leaf index) and every check below is made at `as_of`. A served
trail is no proof that its sources were unchanged between the snapshot and
the leaf; the leaf position never was evidence of that for verification.

## Canonical JSON

Encode one compact UTF-8 JSON object with no BOM, whitespace between
tokens, or trailing LF. Sort object fields by name and preserve array order.
Field names are ASCII and case-sensitive. Reject duplicate or unknown
fields and require byte equality with the canonical encoding. Use decimal
integers without a sign, leading zeroes, fraction or exponent. All integer
fields in a valid trail are in the range 0 through 9007199254740991, subject
to the tighter limits below. Fixed-size digests and IDs are lowercase
hexadecimal strings. IDs and SHA-256 digests occupy 32 bytes unless
specified otherwise.

For string values and keys, escape quotation mark and backslash as
`\"` and `\\`. Encode backspace, form feed, LF, CR and tab as `\b`, `\f`,
`\n`, `\r` and `\t`. Encode other U+0000 through U+001F controls with
lowercase four-digit `\u` escapes. The serializer also escapes U+2028 and
U+2029 as `\u2028` and `\u2029`. Use literal UTF-8 for the remaining
characters, including non-ASCII letters, supplementary code points,
`<`, `>`, `&` and `/`. Preserve the original Unicode characters without
normalizing them. Unpaired surrogates are invalid. Request text and
metadata and retrieval terms must be valid UTF-8 and cannot contain
U+2028 or U+2029 even when escaped.

For example, the following is the canonical spelling of a string
containing a quotation mark, backslash, tab, LF and U+0001 after the
visible text.

```json
"<é>& 😀 \"\\\t\n\u0001"
```

## Object fields

In the tables, every listed field is required unless marked optional.
Absent optional fields are omitted from the object. Do not substitute
`null`. Omit empty optional strings and arrays, absent optional objects
and IDs, and the false value of `include_superseded`. An array required
by the schema uses `[]` when it has no elements.

| Object | Fields and types |
| --- | --- |
| Trail | `as_of` snapshot index, `id` trail digest, `request` object, `result_sha256` digest, `schema` string `mousa.trail.v1`, `sources` array of source decisions, `store_id` 16-byte ID. Optional `candidates` array, `packing`, `principal` and `retrieval` objects, `supersession` array. |
| Principal | `grant_seq` is the newest grant event sequence for this principal at `as_of`, including write events and revokes, or zero if none. `id` is the authenticated principal ID, matching `request.caller`. `sources` maps each read-granted source ID in scope to `"full"` or a nonempty, sorted list of distinct path grants. With no read grants in scope it is `{}`. |
| Request | `budget` object, `caller` and `request_id` nonempty strings, `limit` integer 1 through 200, `mode` string `lexical`, `requested_at_usec` positive integer, `scope` object, `texts` array of one to four distinct strings of 1 through 4096 UTF-8 bytes each. Optional `purpose` string and `include_superseded` boolean. |
| Budget | `limit` positive integer, `unit` string `bytes`. |
| Scope | `kind` string `source`, `list` or `collection`, `sources` array of resolved source IDs. `source` has exactly one ID and `list` has at least one. `collection` can have zero and requires `name`; other kinds omit it. Names have 1 through 64 ASCII characters, starting with a lowercase letter or digit and then allowing those characters and `.`, `_`, and `-`. All scopes have at most 128 IDs in strictly increasing byte order with no zero ID. |
| Source decision | `outcome` string `allow` or `deny`, `reasons` array of strings, `source_id` ID. `access` string `default`, `allow` or `deny` except for `not_granted`. Optional `access_event_id` ID, `head` object, `withdrawal_id` ID. |
| Source head | `leaf_sha256` nonzero digest, `seq` positive log sequence number at most `as_of`. |
| Retrieval | `branches` array of branch objects, optional `fusion` and `tier` strings. |
| Branch | `dropped_not_allowed`, `dropped_unknown` and `proposed` counts, `kind` string `lexical`, `scoring` string, `term_policy` string `original` or `dedup`, `terms` array of nonempty strings, `text` zero-based request text index. Optional `shared_bm25` object. |
| Shared BM25 statistics | `documents` and `tokens` counts, `frequencies` array of document counts aligned with `terms`. |
| Candidate | `content_sha256` digest, `cost` integer, `packed` string, `range` object, `rank` integer, `representation_id` and `segment_id` IDs, `scores` array, `source_ids` array. Optional `duplicate_of` segment ID, `omitted` string, `rejected` array and `extracts` array. |
| Range | `start` inclusive and `end` exclusive offsets in normalized UTF-8 bytes, with `start < end`. |
| Extract | `range` object inside the candidate's range, in the same absolute byte coordinates, and `sha256`, the nonzero digest of that slice. |
| Candidate score | `branch` zero-based branch index, `level` string `block`, `rank` integer, `value_bits` string. Optional `bm25` object. |
| Shared BM25 match | `frequencies` array of occurrence counts aligned with `terms`, `length` token count. |
| Packing | `policy` string `first-fit-v1` or `extract-v1`, `used` integer. |
| Supersession effect | `note_id` and `segment_id` IDs, `superseded_by` nonempty array of replacement note IDs. |

The source decisions match the scope IDs in order. `default` access has no
`access_event_id`; `allow` and `deny` require a nonzero one. A decision for
an unknown source uses `default` with no withdrawal and has only
`unknown_source` as its reason. Otherwise, use `source_withdrawn` as the
first reason for a nonzero `withdrawal_id`, or `missing_source_state` if
recorded. Append `access_default` for `default`
or `access_denied` for `deny`. A nonempty reason list denies access and
omits the head. If the list would be empty, allow access with the sole
reason `allow` and include the head.

For a served collection query, a member outside the caller's read grants has
outcome `deny` and only the reason `not_granted`. Its decision has no `access`,
`access_event_id`, `withdrawal_id` or `head`. The caller view omits that member
from both source lists and reports the count in `not_granted`.

New served query trails include `principal` in the full stored record, even
if no source is granted. The caller view omits it because `grant_seq` is a
global log position, like `as_of`. Direct queries omit it. Older trails without
the section still verify. Older binaries and receipt verifiers reject new
trails with `principal` as an unknown field; they do not ignore it.

`verify --trail ID` and full-store `verify` check the principal against the
request admission and replay grants at `as_of`, using collection membership
and, for `all`, sources with a log entry at that point. A bare source row
without an entry cannot release evidence or prove when it was registered.
The recorded read grants must match, each
allowed source must be covered, and each released path must be covered at the
same snapshot. An offline receipt verifies the section's format and that the
checkpoint commits to its bytes. It cannot prove the grants without the store
log.

When no source is allowed, omit `candidates`, `packing`, `retrieval` and
`supersession`. An empty scope still has `"sources":[]` at both the trail
and scope levels. When any source is allowed, require `candidates`,
`packing` and `retrieval`, including `"candidates":[]` and
`packing.used: 0` for a query with no hits.

Candidate segment IDs are unique. Each candidate's segment ID,
representation ID and content digest are nonzero. Its `source_ids` are
nonempty, strictly increasing and drawn from the allowed source IDs.
`rejected`, when present, contains exactly one of `content_mismatch`,
`source_withdrawn` or `source_state_missing`. A supersession effect names
an unrejected candidate by segment ID. Effects are strictly sorted by
segment ID. Each replacement list is strictly sorted by ID and excludes
the effect's own note ID. All note IDs in effects are nonzero.

## Digests

First compute `result_sha256`. Hash a canonical object with `request`,
`schema` and `sources`, plus `candidates`, `packing`, `retrieval` and
`supersession` whenever present in the trail. Use the same optional-field
rules, including retaining `"candidates":[]` for an allowed query with no
hits. Remove `caller`, `purpose`, `request_id` and `requested_at_usec`
from the digest's request object. Each denied source contributes only its
`outcome` and `source_id`. Copy allowed source decisions in full.
For `not_granted` decisions, omit their IDs from the request's scope and omit
their decisions from `sources`. Add their positive count as `not_granted`
on the digest object instead.

Do not include `principal` in `result_sha256`.

Then compute `id` as SHA-256 of the canonical trail object without the
`id` field, including the computed `result_sha256`. Both digests use the
canonical bytes with no LF.

### Optional abstention decision

Builds with the `zero-df-v1` policy also recognize an optional top-level
`abstention` object. It contains `missing`, a nonempty array of strings,
and `policy`, the string `zero-df-v1`. Include the object in the result
digest when present. Builds predating this policy reject the new field.

If present, the decision requires at least one allowed source and a
shared BM25 branch for every query text. Each branch must have at least
one term with zero document frequency. Visit branches in text order and
terms in term order, collecting those terms and retaining only their
first occurrence. That list must equal `missing`. Trails with the field
absent remain valid under the original replay rules. This decision has
no effect on candidate order or packing.

## Ranking replay

Retrieval has one branch per request text, in text order. Each branch's
`proposed` is at most the request's candidate limit. Subtract
`dropped_not_allowed` and `dropped_unknown` from `proposed` to get the
number of recorded scores for that branch, including scores of rejected
candidates. Each candidate has at least one score, with distinct branch
indexes in increasing order.

A branch's `scoring` is `fts5-bm25`, `fts5-bm25-ancestry-shard-v1` or
`bm25-shared-v1`. If one branch uses shared BM25, all do, and at least
two sources are allowed. Shared branches have `shared_bm25`, and their
scores have `bm25`; other branches and scores omit these fields. Set
`fusion` as follows.

| Branch scoring | One text | Multiple texts |
| --- | --- | --- |
| Non-shared BM25 | omit | `rrf-k60-v1` |
| Shared BM25 | `bm25-shared-v1` | `bm25-shared-rrf-k60-v1` |

The score spelling is exactly 16 lowercase hexadecimal digits for the
IEEE 754 binary64 bit pattern, most significant digit first. Decode to a
finite number and compare numerically, with lower scores first. Positive
and negative zero compare equal. Rank the unrejected scores for each
branch starting at 1, breaking ties by ascending segment ID. A rejected
candidate has rank 0 and all its scores have rank 0.

For one text, order unrejected candidates by branch rank. For multiple
texts, sum the exact fractions `1 / (60 + branch rank)` for each
candidate's recorded scores. Sort by decreasing sum and then by
ascending segment ID. A missing branch contributes zero. For either
case, assign candidate ranks starting at 1. Place rejected candidates at
the end in ascending segment ID order. Compare the recorded order,
candidate ranks and branch ranks to the replay.

For shared BM25, also recompute the score from recorded statistics. The
statistics and match frequency arrays have one entry per term, including
repetitions. Document frequency cannot exceed `documents` and is zero
when `tokens` is zero. Zero documents require zero tokens. A match has
`0 < length <= tokens`, at least one nonzero term frequency, and no term
frequency above `length` or nonzero when its document frequency is zero.

For a matched candidate, set `average = tokens / documents` and
`norm = 1.2 * (0.25 + (0.75 * length) / average)`. For each term, compute
`idf = ln((documents - df + 0.5) / (df + 0.5))` and replace a nonpositive
value with `1e-6`. Sum `idf * ((tf * 2.2) / (tf + norm))` in term order
and negate the sum. Use binary64 arithmetic. Verify the recorded value
within `1e-9 * max(1, abs(recorded))` of the computed score and use the
recorded value for ranking. Scoped and legacy BM25 ranking replays from
recorded score bits alone.

### Optional all-terms tier

Builds with the `all-terms-first-v1` policy also recognize an optional
`tier` string in `retrieval`, whose only value is `all-terms-first-v1`.
It is part of `retrieval` and so of the result digest. Builds predating
this policy reject the new field.

If present, retrieval has exactly one branch, it uses shared BM25, and it
has at least two informative slots. Visit the branch terms in order and
take the slot of each term's first occurrence, skipping terms in the
Lucene English stop set: `a an and are as at be but by for if in into is
it no not of on or such that the their then there these they this to was
will with`. After the ranking replay above, stably move every unrejected
candidate whose first score's `bm25.frequencies` is nonzero at every
informative slot ahead of the other unrejected candidates. Rejected
candidates stay last in their replayed order. Then reassign the ranks of
unrejected candidates starting at 1 and compare as above. Branch ranks
are unchanged. Trails with the field absent replay without the tier.

## Packing replay

Replay in the verified candidate order using the recorded policy. The
earlier `first-fit-v1` policy stays valid for stored trails. New allowed
queries record `extract-v1`.

### First-fit replay

Only `full` and `none` are valid `packed` values. Omit `extracts`.
An unpacked candidate has `cost: 0`. A packed candidate has cost
`range.end - range.start` and omits both `omitted` and `duplicate_of`.

For each candidate, apply the first matching rule.

1. A rejected candidate stays unpacked with neither an omission reason
   nor a duplicate pointer.
2. A candidate with recorded `omitted: "meta-path-v1"` stays unpacked.
   This reason is only valid in a collection. The trail records the path
   decision. Checking the path at the recorded snapshot requires store
   history.
3. If a supersession effect names the candidate and the request omitted
   `include_superseded`, leave it unpacked with `omitted: "superseded"`.
   Supersession effects can also be present when superseded passages were
   requested.
4. If a candidate with the same `content_sha256` has already packed,
   leave it unpacked with `omitted: "duplicate"` and put the prior
   segment's ID in `duplicate_of`. Only packed candidates establish
   duplicates.
5. If the byte range is larger than the remaining budget, leave it
   unpacked with `omitted: "budget"` and continue to the next candidate.
6. Otherwise pack it in full and charge its range length, including when
   it exactly fills the remaining budget.

`duplicate_of` appears only for rule 4. The checked sum of full costs
must equal `packing.used` and cannot exceed the request budget. Replay
checks the trail's recorded decisions. Actual source heads, historical
paths, corpus statistics and candidate content need store evidence.

### Extract replay

`extract-v1` is first-fit with a per-candidate allowance and marked
extracts. A replay that has the segment text can re-derive every
decision. Without it, the recorded ranges and outcomes are checked for
consistency only (see the end of this section).

**Values per trail.** `budget` is `request.budget.limit`. `share` is
`floor(budget / 4)`. `used` starts at 0. Weights come from
`retrieval.branches` (below).

**Per candidate, in the verified order.** Reset the candidate to
`packed: "none"`, `cost: 0`, no `omitted`, no `duplicate_of`, no
`extracts`. Then apply the first matching step.

1. Rejected: stay unpacked (first-fit rule 1).
2. Recorded `omitted: "meta-path-v1"`: stay unpacked with that reason
   (first-fit rule 2).
3. Superseded: `omitted: "superseded"` (first-fit rule 3).
4. Duplicate: if a candidate with the same `content_sha256` was already
   released, in full or as extracts, set `omitted: "duplicate"` and
   `duplicate_of` to that earlier segment ID (first-fit rule 4).
5. Otherwise let `size = range.end - range.start`,
   `room = budget - used` and `limit = min(share, room)`.
   - a. If `size <= limit`, release in full.
   - b. Else if `size <= room` and the segment is its whole item, release
     in full. A segment is its whole item when `range.start` is 0 and
     `range.end` equals the `byte_length` of its representation.
   - c. Else, if `limit > 0`, pick extracts from the segment text with
     `limit` (below). If the pick is nonempty, release the extracts.
   - d. Else if `size <= room`, release in full. This covers text without
     line breaks, text where no line contains a query term, and text whose
     matching lines do not fit `limit`.
   - e. Else set `omitted: "budget"`.

A full release sets `packed: "full"` and `cost = size`. An extract
release sets `packed: "extract"`, `cost` to the summed extract lengths,
and `extracts` to the picked ranges in source order, made absolute by
adding `range.start`. Each extract records `sha256`, the SHA-256 of
exactly those bytes. Both kinds add `cost` to `used` and mark the
segment's `content_sha256` as released for step 4. `packing.policy` is
`extract-v1` and `packing.used` is the final `used`.

**Weights.** For each branch in order and each term at index `i` of its
`terms`: the weight is 1, unless the branch has `shared_bm25` and
`i < len(shared_bm25.frequencies)`. Then it is
`max(1, bitlen(floor(documents / max(frequencies[i], 1))))`, where
`bitlen(0) = 0` and otherwise `bitlen(x)` is the number of binary digits of
`x` (`bitlen(1) = 1`, `bitlen(8) = 4`). A term that occurs more than once,
in one branch or several, keeps its largest weight. All arithmetic is
unsigned 64-bit integers.

**Line splitting.** Split the segment bytes after each LF (0x0A). Each
line keeps its LF. The last line has no LF if the text does not end with
one. Empty text has no lines. Text that ends with LF has no empty final
line. Line `j` has a byte range relative to the segment start.

**Line terms.** Decode the line bytes as UTF-8, replacing each invalid
byte with U+FFFD. Split it into maximal runs of code points that are
ASCII letters, ASCII digits or any code point at or above U+0080. All
other code points separate runs. Trim Unicode white space (Go
`unicode.IsSpace`, for example U+00A0 and U+3000) from both ends of each
run (white space inside a run, such as U+3000 between two
letters, stays), then lowercase each code point with its simple one-to-one Unicode
mapping (Go `unicode.ToLower`; U+0130 becomes `i`, not `i` plus a
combining dot). Drop runs that end up empty. Query terms are recorded in
`terms` already in this form. A line's weight is the sum of the weights
of its distinct terms that appear in the weight table. Matching is exact
string equality, so accents are kept even where SQLite's tokenizer
folded them.

**Headings.** A line is a heading if, after trimming ASCII and Unicode
white space from both ends of its bytes (this removes the LF), one of
these holds:
- it starts with `#`; or
- all of these hold: it is nonempty and at most 60 bytes; it contains no
  two consecutive ASCII spaces; its last byte is none of `. : ; , ) ! ?`;
  and it starts with none of `- `, `* `, `| ` (each a character and a
  space).

The heading of line `j` is the nearest line `h < j` in the same segment
that is a heading, or none. A heading line can itself be matched. Its
own heading is then the nearest earlier heading.

**Pick.** Order the lines with positive weight by weight descending,
then by line index ascending. Start with no line chosen and
`picked = 0`. For each line `j` in that order, take the set {`j`, heading
of `j`}. Let `cost` be the summed byte lengths of the lines in the set
that are not yet chosen. If `picked + cost <= limit`, choose them and add
`cost` to `picked`. Otherwise skip `j` and continue with the next line;
the pick does not stop at the first misfit. Finally, walk the chosen
lines in source order and merge consecutive lines into one range. The
pick is the resulting list of ranges, possibly empty.

**Passages.** Each extract is returned as one passage with
`extract: true`, the extract's absolute range, its bytes as `text`
and their SHA-256 as `content_sha256`. A full release is one passage
for the whole segment, as with first-fit.

**Checks without segment text.** The recorded `extracts` must be
nonempty for `extract` and absent otherwise. Ranges must be nonempty,
sorted, disjoint and inside the candidate range. Their total must not
exceed `limit` at that point in the replay, and it must equal `cost`. A
`full` candidate with `limit < size <= room` is accepted as either 5b or
5d. All costs must sum to `packing.used`, within the budget.

**Checks with store evidence.** The store verifier also checks 5b against
the representation's `byte_length`. Where the segment text is indexed or
kept, it re-runs the pick and requires the recorded ranges, the 5d
fallback and every extract digest to match exactly. When a candidate
needs this replay but its text is unavailable, verification uses its
recorded outcome for accounting and continues checking the remaining
candidates. It reports the count as `unverifiable_extract_candidates`
when nonzero.
