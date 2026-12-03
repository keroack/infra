---
description: Apply PowerShell conventions to changed PowerShell scripts and manifests.
trigger: glob
globs: "**/*.ps1, **/*.psm1, **/*.psd1"
paths:
  - "**/*.ps1"
  - "**/*.psm1"
  - "**/*.psd1"
---

# PowerShell conventions

Apply to changed PowerShell. Do not restyle unrelated scripts. A `.psd1`
holds data, not a script: only encoding, quoting, and path rules apply.

- `#Requires -Version` is a minimum. `-PSEdition Core` is every Core from
  6.0, not 7.x; pair both for a 7-only feature. Use `-Version 5.1` only
  for dual-compat launchers.
- Only the error stream is stderr: `Write-Error` and
  `[Console]::Error.WriteLine()`. `Write-Warning`/`Verbose`/`Host` are
  stdout. Console.Error bypasses redirection (unassertable).
  `Write-Error` terminates under `Stop`; use `-ErrorAction Continue`
  for a non-fatal testable diagnostic.
- `$null` on the left of `-eq`. Wrap pipelines in `@(...)` before
  `.Count`; never wrap to read `.Length`.
- `-LiteralPath` for data paths. Resolve absolute before `[IO.*]` or
  `FileInfo`; .NET CWD is not `$PWD`. `[IO.Path]::Combine` drops a
  rooted base. Reject reparse points when traversal matters.
- Write UTF-8 no BOM: `-Encoding utf8NoBOM` or
  `[Text.UTF8Encoding]::new($false)`. `[Text.Encoding]::UTF8` writes a
  3-byte BOM (tolerate on read only). ASCII is lossy. No ANSI pages.
