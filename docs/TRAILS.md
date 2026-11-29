# Stored query trail v1

A `mousa.trail.v1` record describes a lexical query, its source decisions,
its candidate ranking, and what fit in the byte budget. A receipt carries
the exact stored record. The caller view returned by the HTTP API omits
some of these fields.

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
| Trail | `as_of` snapshot index, `id` trail digest, `request` object, `result_sha256` digest, `schema` string `mousa.trail.v1`, `sources` array of source decisions, `store_id` 16-byte ID. Optional `candidates` array, `packing` and `retrieval` objects, `supersession` array. |
| Request | `budget` object, `caller` and `request_id` nonempty strings, `limit` integer 1 through 200, `mode` string `lexical`, `requested_at_usec` positive integer, `scope` object, `texts` array of one to four distinct strings of 1 through 4096 UTF-8 bytes each. Optional `purpose` string and `include_superseded` boolean. |
| Budget | `limit` positive integer, `unit` string `bytes`. |
| Scope | `kind` string `source`, `list` or `collection`, `sources` array of resolved source IDs. `source` has exactly one ID and `list` has at least one. `collection` can have zero and requires `name`; other kinds omit it. Names have 1 through 64 ASCII characters, starting with a lowercase letter or digit and then allowing those characters and `.`, `_`, and `-`. All scopes have at most 128 IDs in strictly increasing byte order with no zero ID. |
| Source decision | `access` string `default`, `allow` or `deny`, `outcome` string `allow` or `deny`, `reasons` array of strings, `source_id` ID. Optional `access_event_id` ID, `head` object, `withdrawal_id` ID. |
| Source head | `leaf_sha256` nonzero digest, `seq` positive log sequence number at most `as_of`. |
| Retrieval | `branches` array of branch objects, optional `fusion` and `tier` strings. |
| Branch | `dropped_not_allowed`, `dropped_unknown` and `proposed` counts, `kind` string `lexical`, `scoring` string, `term_policy` string `original` or `dedup`, `terms` array of nonempty strings, `text` zero-based request text index. Optional `shared_bm25` object. |
| Shared BM25 statistics | `documents` and `tokens` counts, `frequencies` array of document counts aligned with `terms`. |
| Candidate | `content_sha256` digest, `cost` integer, `packed` string, `range` object, `rank` integer, `representation_id` and `segment_id` IDs, `scores` array, `source_ids` array. Optional `duplicate_of` segment ID, `omitted` string and `rejected` array. The current policy requires `extracts` to be absent. |
| Range | `start` inclusive and `end` exclusive offsets in normalized UTF-8 bytes, with `start < end`. |
| Candidate score | `branch` zero-based branch index, `level` string `block`, `rank` integer, `value_bits` string. Optional `bm25` object. |
| Shared BM25 match | `frequencies` array of occurrence counts aligned with `terms`, `length` token count. |
| Packing | `policy` string `first-fit-v1`, `used` integer. |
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

## First-fit replay

Replay in the verified candidate order. Only `full` and `none` are
valid `packed` values. There is no partial packing or `extracts`.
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
