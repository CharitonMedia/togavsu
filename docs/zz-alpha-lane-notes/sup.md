# Lane sup notes

Done:
- kdfIterations is a package var test hook; TestStalledPostgresCleanupStillRestartsWriters lowers it to the minimum.
- Caddy tests use a mutex-guarded log sink (syncLog) and a temp HOME.

Next:
- Supervisor test container (sudo, openssh-server, non-root user, docker CLI) and CI job running the suite in it.
- Open PR, watch CI.
