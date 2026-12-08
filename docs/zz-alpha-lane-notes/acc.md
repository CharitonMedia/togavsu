# acc lane notes (delete before hand-back)

Done:
- Main Full acceptance (runs at 8d0756a0, daa4444f, 28c73cda, 04a58e17): passed 50, pending 2.
  Pending: AC-001 (only desktop-install fails; by design, needs Docker Desktop) and
  AC-041 (operator evidence stale: core.Dockerfile, defaults.go, editor/cli.go, env_test.go changed since a3f40353).
- AC-018, AC-040, AC-050: every check passed on main; not pending in the runner.
- AC-041 watched changes: LawCraft pin unchanged, web/editor unchanged, editor build stage unchanged,
  cli.go adds a nil-by-default Converter hook. None changes the saved DOCX, but the record needs a Word run.

Next:
- Confirm with the 295a6145 run, then decide what is closable without a manual Word run.
