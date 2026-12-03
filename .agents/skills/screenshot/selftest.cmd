@rem # Native gap: Windows command lookup does not resolve this skill's bundled screenshot diagnostic.
@echo off
rem One-command, fresh-shell proof that the skill works end to end on Windows.
rem   selftest.cmd          human-readable
rem   selftest.cmd --json   machine-readable
"%~dp0binx\agent-shot.cmd" selftest %*
exit /b %errorlevel%
