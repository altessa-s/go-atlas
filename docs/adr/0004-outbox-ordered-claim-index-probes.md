# ADR 0004. Ordered outbox claims on PostgreSQL probe the ordering index per candidate

Accepted on 2026-12-04.

## Context

With `sqldb.WithKeyOrder()`, a claim takes a candidate only while no earlier undelivered event of its ordering key exists and no event of the key
is in progress. The PostgreSQL statements expressed this as `NOT EXISTS` over the events table. PostgreSQL turns `NOT EXISTS` into an anti join
and picks the join method from table statistics.

Statistics taken before a backlog mislead that choice. When the last `ANALYZE` saw no undelivered events, PostgreSQL chose a nested-loop anti join
whose inner side read the whole partial ordering index for each candidate. A claim of 256 events from 24,000 queued over 6,000 keys took about a
second; on 100,000 queued events it took 5.6 seconds. Eight concurrent dispatchers drained 6,000 events in 17 seconds instead of 0.4. The plan
stayed until an automatic `ANALYZE` refreshed the statistics.

An `OFFSET 0` fence keeps `NOT EXISTS` as a subplan, which fixes the stale case. With fresh statistics on a few deep keys, the subplan switches to
a bitmap scan that reads every queued event of the key for each candidate: 6,000 events over three keys took 140 ms per claim, and 20,000 over four
keys about a second.

## Decision

The PostgreSQL claim statements and the re-check of the locked candidates evaluate each candidate through subplans that take the candidate's key
and sequence as parameters:

1. The first subplan seeks the nearest earlier undelivered event with the same 255-byte key prefix through
   `ORDER BY prefix DESC, seq DESC LIMIT 1`. This shape favors a backward scan of the partial index, which can stop at the first qualifying
   entry. A matching complete key blocks the candidate.
2. When that entry belongs to a longer key with the same prefix, a second subplan compares complete keys among the earlier events.
3. Only a candidate with no earlier event looks at its successors: the claim for an in-progress one, the re-check also for one a competing
   claim has locked.

A `CASE` fixes that order, since PostgreSQL may reorder the conditions of a `WHERE` clause. The claim transaction sets `jit = off`: the
per-candidate subplans raise the estimated cost past `jit_above_cost` on large backlogs, and compiling took up to 240 ms for a claim that ran in
one. MySQL and MariaDB keep their statements.

## Consequences

On backlogs of 6,000 to 100,000 events over 1,500 keys, a claim of 256 events took between 0.5 and 6 ms with stale or fresh statistics.
The predecessor probe found at most one row per candidate in the measured plans. On a prefix collision the exact-key fallback can scan
unrelated entries across the earlier part of that prefix. Successor checks can scan the later part of the prefix and run even for heads
that `FOR UPDATE SKIP LOCKED` subsequently skips. The number of rows examined can exceed the claim batch size.

After applying DDL, `EnsureSchema` asks PostgreSQL to explain the production pending-claim statement with a representative batch size.
The first ordered claim runs the same check for migration-managed schemas. The check uses the store's pool and a read-only transaction with
local settings that discourage sequential, bitmap, and TID scans and sorts. The JSON plan walk identifies the limited nearest-predecessor
subplan by the alias assigned in the claim SQL. The outbox scan must use the prefix equality followed by the sequence bound in its index
condition and produce rows in probe order. A sequence-first index can return rows in sequence order while scanning earlier rows across
all prefixes. A prefix applied as a filter or as an index condition after the sequence bound is insufficient and returns a configuration
error with repair SQL.

Both entry points cache successful and inconclusive checks per store. PostgreSQL ignores invalid indexes left by failed concurrent builds.
Rebuild an invalid index or create a usable index, then retry. Restart dispatchers to check subsequent index changes. The pool retries a
driver-confirmed pre-send connection loss with a fresh read-only transaction. Other failures to obtain or decode the plan are returned by
`EnsureSchema`. Claims reserve part of their deadline for dispatch, log a check failure once per store, and proceed. Claim-time retries
are spaced at least one minute apart after these failures. Cancellation or expiration of the caller's context leaves the next claim eligible to check again.

Correlated row-level security subqueries folded into the same plan are a known limit of this check. If the walk cannot isolate one
nearest-predecessor subplan, schema setup and claims proceed with one inconclusive-verification warning per store. This keeps valid
deployments running while making the lack of verification visible. When the walk identifies the probe and its access path is unsuitable,
schema setup and claims still return the configuration error.

On declaratively partitioned tables, every partition scan in the identified predecessor subplan must satisfy the same index condition.
The walk checks all copies when the plan attaches the same named subplan to several candidate scans.

A claim still walks the queued events in `(created_at, seq)` order until it has a batch of heads. A backlog spread over a few keys holds few heads,
so each claim walks most of it. A single claim over 6,000 events on three keys takes about 20 ms, as before. With eight dispatchers the subplans
cost more than the old join on that shape: 15 ms instead of 12 ms per claim at the median, and 86 ms instead of 58 ms for 20,000 events on four
keys. The ordering index definition and table schema stay unchanged. Each ordered claim on PostgreSQL issues `SET LOCAL jit = off`.
