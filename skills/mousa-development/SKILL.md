---
name: mousa-development
description: Implement or review Mousa changes against its canonical records, SQLite migrations, lexical retrieval and public behavior.
---

# Develop Mousa

Read the current task, repository documentation and operator-supplied workflow before work. Follow the authorized scope and execution environment. This skill supplies product-specific guidance; it does not authorize publication, model calls, source access or infrastructure changes.

## Find the affected contract

Read [CAPABILITIES](../../docs/CAPABILITIES.md) for input formats and limits, and the relevant implementation and callers before editing.

Trace changed symbols and record callers and compatibility impact using available local code intelligence. Apply source and item eligibility before the ranked passage limit.

## Preserve canonical behavior

Keep earlier schema versions, public signatures, canonical encodings and identity goldens unchanged unless the task explicitly authorizes a compatibility change. Preserve canonical bytes and item identity across migration. Verify lineage and lifecycle from the same SQLite snapshot.

Reuse the supplied SQLite transaction for candidate, administrative and provenance reads. Calling a public method that opens another transaction can mix snapshots. Distinguish verified no history from damaged recorded state: a missing event named by an existing projection is corruption; an unknown identity requested directly from a historical reader can be not-found. Fail without manufacturing, repairing or committing partial records.

## Prove and deliver the change

Use focused regression checks that fail for the intended behavior before the fix and pass afterward. Missing symbols are compile-stage evidence, not behavioral proof. Use real temporary SQLite stores for storage and transaction claims, explicit ordering for snapshot tests, and recomputed identities for corruption tests when a stale ID would obscure the invariant. Retain independent golden expectations and negative observations.

Apply installed simplification, Go compatibility, documentation and quality-review guidance when relevant. Inspect supported Go versions and CI before choosing APIs. Run the same checks CI runs on the final tree before committing, and distinguish local results from CI results.

Update public capability and usage docs with the actual supported behavior. Use Conventional Commit subjects. Maintainer work is committed directly to `main`, without issues or pull requests; outside contributions use pull requests. Report what was tested, the evidence and any unresolved findings.

Behaviour is proven by tests in this repository. [mousa-benchmarks](https://github.com/graydeon/mousa-benchmarks) publishes retrieval quality, quality per token budget, and ingest and query speed at scale; per-feature protocol captures are no longer produced. Preserve historical archive pins and do not fabricate measurements.
