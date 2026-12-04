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

A missing or invalid ordering index can cause a scan and sort for each predecessor probe. `EnsureSchema` checks the catalog after
applying DDL and uses the pool's retry for a connection loss before the catalog query is sent. The first ordered claim checks the catalog
for migration-managed deployments. Both entry points cache acceptance per store.

The catalog check resolves the outbox relation, requires a valid, ready, live B-tree, and checks the first and second key slots for a
noncollatable byte expression and the `seq` attribute, in ascending order with default null ordering and operator classes.
Trailing keys are accepted because the leading two still provide the required order and range. `INCLUDE` columns store values without
participating in the ordering. The check works with different index names and qualified table names.

The stored PostgreSQL expression tree identifies the documented prefix by function and attribute numbers and the documented
partial predicate by its `status` attribute, collation, equality operator, and status constants. This avoids the session-specific
SQL rendering. PostgreSQL's internal node format can change between versions, and custom predicates can be equivalent without
sharing the documented tree. If the shape is unrecognized, including a candidate with no partial predicate, warn once per store
about possible slow claims and allow dispatch. If every index is certainly incompatible, return a configuration error with the
recommended index definition. Failed checks can be retried after repair. Restart dispatchers after index changes.

A claim still walks the queued events in `(created_at, seq)` order until it has a batch of heads. A backlog spread over a few keys holds few heads,
so each claim walks most of it. A single claim over 6,000 events on three keys takes about 20 ms, as before. With eight dispatchers the subplans
cost more than the old join on that shape: 15 ms instead of 12 ms per claim at the median, and 86 ms instead of 58 ms for 20,000 events on four
keys. The ordering index definition and table schema stay unchanged. Each ordered claim on PostgreSQL issues `SET LOCAL jit = off`.
