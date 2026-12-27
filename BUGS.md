# Known issues and deferred work

Findings left open after a stage's review rounds, to be fixed later. Each entry: id, severity, location,
scenario and the suggested fix.

## Timing-dependent tests

### B-001 — NATS leader hand-over test waits on wall-clock time

- Severity: low to medium until classified (a lost notification would be a product defect in leader election).
- Location: `coord/leadelect/providers/nats/resign_regression_test.go`
  (`TestProvider_StartContextCancelHandsOverWithoutSplitBrain`).
- Scenario: after cancelling the start context the test waits up to five seconds for the `lost` and `stopped`
  notifications. Under `go test -race` with coverage on two CPUs (2026-11-30) it failed once with
  `notification not delivered` and passed on the next run of the same commit.
- Open question: is the notification only late under load, or can the provider drop it when cancellation
  races the first lease renewal? Decide before changing the timeout.
- Suggested fix: reproduce under CPU pressure with `-race -count=300`; if delivery is merely slow, replace the
  fixed five-second wait with a wait bounded by the test deadline and drive the provider's timers through an
  injected clock; if a notification can be lost, fix the provider.
