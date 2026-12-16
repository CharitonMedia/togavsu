# Supervisor test runs stop after 30 minutes (Dec 12, 2026)

Decision owner: Patrick Nolan, product owner.

## Decision

Each `go test` run of the supervisor packages (`internal/supervisor`, `cmd/supervisor`) in CI has a 30 minute limit. A normal run finishes well inside it, so a busy runner does not trip it, and a test that hangs fails at 30 minutes instead of holding the runner until GitHub's 360 minute job cap.

Scope: `scripts/ci/test-supervisor.sh`, `scripts/ci/test-backup-integration.sh`, and the supervisor packages in `scripts/ci/go-test-shard.py` and `scripts/ci/test-core.sh`. Every other package keeps no test-time limit, and Product CI jobs still set no `timeout-minutes` (see "No time limits on CI checks" in `docs/build/AUTOMATION.md`).

This replaces per-wait early failure as the guard against hangs in these tests. The tests' few-second give-up waits were removed because they failed correct runs on loaded runners. Patrick was offered two ways to keep a broken test from hanging: give each remaining wait its own way to fail at once when the work quits early, or one limit per supervisor test run. He chose the single limit. Reviews of these tests should treat a wait that depends on this limit to fail as intended, not as an unbounded wait.

## Record

- Dec 12, 2026, 7:04 PM UTC, the question put to Patrick: "I took the 3 to 5 second give-up limits out of the supervisor tests. Codex now flags the other side of that: with no limit, a test that breaks could hang the runner for 6 hours instead of failing. ... 1. Which do you want? a. No limit. I add a way for each of about five waits to fail at once if the work quits early. This is slower, and Codex may find more. b. One 30 minute limit on each whole supervisor test run. A normal run takes 15, so busy runners won't trip it, and a real hang fails in 30."
- Dec 12, 2026, 7:06 PM UTC (1:06 PM CT), Patrick: "b"
