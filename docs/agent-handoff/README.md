# Agent handoff

Start with [the current progress log](progress-2026-12-08.md). It records the
active objective, completed changes, verification evidence, running commands and
remaining work so another agent can resume after a usage limit or server restart.

The [December 25 release handoff](progress-2026-12-25.md) records beta.6 publication and production verification.

Check the current branch, issue tracker and release state before acting on dated notes.
Earlier notes are in the [handoff archive](archive/README.md).
The [dependency migration record](issue-262-dependency-forks.md) contains its source and publication receipts.

Keep this directory current during ongoing work:

1. Record meaningful changes and results in the dated progress log.
2. Before a handoff, update its **Resume here** section and pending checks.
3. When starting another day, create a new dated log and update this link. Move superseded logs into the archive and update incoming links.
4. Record actual exit codes and coverage limits. Keep earlier results dated;
   never turn pending work or historical evidence into a passing claim.
5. Keep credentials, tokens, environment contents and private runtime data out
   of these files. Link to sanitized local artifacts when useful.

The repository's [AGENTS.md](../../AGENTS.md) still governs implementation.
This handoff is a work log, not additional authorization or a replacement for
current source, tracker and process inspection.
