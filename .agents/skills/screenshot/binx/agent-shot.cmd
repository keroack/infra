@rem # Native gap: A copied screenshot package needs Python discovery and module-path setup on Windows.
@echo off
setlocal EnableDelayedExpansion
rem agent-shot -- harness-neutral screenshot CLI for autonomous coding agents.
rem Windows launcher. Mirrors the POSIX `agent-shot` script next to it: finds a
rem usable Python 3 and runs the stdlib-only package. No install step.
rem
rem NOTE: this lives in binx\, not bin\, because MEGAsync refuses to sync a
rem directory named `bin`. Keep the name.

set "HERE=%~dp0.."
for %%I in ("%HERE%") do set "HERE=%%~fI"

set "PY="
if defined AGENT_SHOT_PYTHON if exist "%AGENT_SHOT_PYTHON%" set "PY=%AGENT_SHOT_PYTHON%"

if not defined PY (
  for %%C in (python.exe python3.exe) do (
    if not defined PY (
      for /f "delims=" %%P in ('where %%C 2^>nul') do (
        if not defined PY (
          rem The Microsoft Store stub named python3.exe is not a Python: it exits
          rem non-zero and opens the Store. Probe before trusting it.
          "%%P" -c "import sys;raise SystemExit(0 if sys.version_info>=(3,8) else 1)" >nul 2>&1
          if !errorlevel! equ 0 set "PY=%%P"
        )
      )
    )
  )
)

if not defined PY (
  for /f "delims=" %%P in ('py -3 -c "import sys;print(sys.executable)" 2^>nul') do set "PY=%%P"
)

if not defined PY (
  echo {"ok":false,"error":"no_python","message":"python3 ^>= 3.8 not found; install it or set AGENT_SHOT_PYTHON"} 1>&2
  exit /b 7
)

if defined PYTHONPATH (set "PYTHONPATH=%HERE%\lib;%PYTHONPATH%") else (set "PYTHONPATH=%HERE%\lib")
set "AGENT_SHOT_HOME=%HERE%"
"%PY%" -m agentshot %*
exit /b %errorlevel%
