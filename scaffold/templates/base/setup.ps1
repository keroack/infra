#Requires -Version 5.1
# Native gap: the WinGet first install, the native argv round-trip through real Git Bash and
# the 194->3010 bridge are witnessed only by portable mocks; native Windows runs are deferred.
# Infra owns this stub (its docs/consumer-contract.md): it only installs or discovers full Git
# for Windows and hands every task to the adjacent setup.sh in its Bash, which checks the
# pinned Infra gitlink itself. `bash setup.sh refresh` rewrites it from the pinned templates.

Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'
$script:ExitStatus = 0

function Assert-Windows {
  if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) {
    throw 'Windows is required'
  }
}

function Get-Usage {
  return @(
    'Project setup bootstrap for Windows',
    '',
    'Usage: setup.ps1 [TASK] [options]',
    '',
    'When full Git for Windows is missing, it is installed for this user through WinGet;',
    'every TASK then runs the adjacent setup.sh in Git Bash. The tasks and their options',
    'belong to that Bash setup:',
    '  bash setup.sh help'
  )
}

# The adjacent setup.sh is the trust boundary: the pinned-Infra checks are its, never
# duplicated here. It must exist physically beside this stub before anything is launched.
function Assert-AdjacentScript {
  param(
    [Parameter(Mandatory = $true)]
    [string] $Root
  )

  $path = [IO.Path]::GetFullPath([IO.Path]::Combine($Root, 'setup.sh'))
  $item = Get-Item -LiteralPath $path -Force -ErrorAction SilentlyContinue
  if ($null -eq $item -or $item.PSIsContainer) {
    throw "the adjacent setup.sh is missing or not a regular file: $path"
  }
  if (($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
    throw "the adjacent setup.sh must not traverse a symlink or reparse point: $path"
  }
  return $item.FullName
}

# A wrapper derived from an application Git's own exec-path; a broken PATH Git yields none and
# must not stop the registry candidates that follow.
function Get-ExecPathWrapper {
  $candidates = @()
  $commands = @(Get-Command -Name 'git' -CommandType Application -ErrorAction SilentlyContinue)
  if ($commands.Count -gt 0) {
    $output = @()
    $status = 0
    try {
      $output = @(& $commands[0].Source --exec-path)
      $status = $LASTEXITCODE
    } catch {
      $status = -1
    }
    if ($status -eq 0) {
      try {
        $execPath = @($output | ForEach-Object { ([string] $_).Trim() } |
          Where-Object { -not [string]::IsNullOrWhiteSpace($_) } | Select-Object -First 1)
        if ($execPath.Count -gt 0 -and [IO.Path]::IsPathRooted($execPath[0])) {
          $candidates += [IO.Path]::GetFullPath(
            [IO.Path]::Combine($execPath[0], '..', '..', '..', 'bin', 'bash.exe'))
        }
      } catch {
        return @()
      }
    }
  }
  return $candidates
}

function Get-RegistryInstallPath {
  foreach ($key in @('HKCU:\SOFTWARE\GitForWindows', 'HKLM:\SOFTWARE\GitForWindows')) {
    if (-not (Test-Path -LiteralPath $key -ErrorAction SilentlyContinue)) {
      continue
    }
    $properties = Get-ItemProperty -LiteralPath $key -ErrorAction SilentlyContinue
    if ($null -eq $properties.PSObject.Properties['InstallPath']) {
      continue
    }
    $path = [string] $properties.InstallPath
    if (-not [string]::IsNullOrWhiteSpace($path)) {
      $path
    }
  }
}

# Only the Bash that full Git for Windows installs is ever launched: never a PATH bash (which
# can be a WSL launcher), a mintty starter, or MinGit's bare usr/bin shell. Portable full Git
# qualifies through the wrapper its own git.exe reports.
function Get-GitBashPath {
  $candidates = @(Get-ExecPathWrapper)
  foreach ($install in @(Get-RegistryInstallPath)) {
    $candidates += [IO.Path]::GetFullPath([IO.Path]::Combine($install, 'bin', 'bash.exe'))
  }
  foreach ($candidate in $candidates) {
    $item = Get-Item -LiteralPath $candidate -Force -ErrorAction SilentlyContinue
    if ($null -ne $item -and -not $item.PSIsContainer -and
      ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) -eq 0) {
      return $item.FullName
    }
  }
  return $null
}

# The one dependency this bootstrap installs: full Git for Windows, user scope, from WinGet's
# own source. No elevation, no other packages, no vendor installer downloads, no reboot.
function Install-GitForWindows {
  $winget = Get-Command -Name 'winget' -CommandType Application -ErrorAction SilentlyContinue
  if ($null -eq $winget) {
    throw ('Git for Windows with its Bash components is required and WinGet is not ' +
      'available; install it manually from https://gitforwindows.org, then run setup.ps1 again')
  }
  $status = Invoke-NativeProcess -FileName $winget.Source -Arguments @(
    'install', '--id', 'Git.Git', '--exact', '--source', 'winget', '--scope', 'user',
    '--silent', '--disable-interactivity', '--accept-package-agreements',
    '--accept-source-agreements')
  if ($status -ne 0) {
    Write-Error `
      -Message "the Git for Windows installation exited with status $status" `
      -ErrorAction Continue
    $script:ExitStatus = $status
    return $false
  }
  return $true
}

# Windows argv serialization, not shell escaping: every argument is quoted; a run of n
# backslashes before a literal quote becomes 2n+1 backslashes and the quote, and a terminal
# run doubles before the closing quote. NUL cannot cross a native command line.
function ConvertTo-NativeArgument {
  param(
    [Parameter(Mandatory = $true)]
    [AllowEmptyString()]
    [string] $Argument
  )

  if ($Argument.Contains("`0")) {
    throw 'arguments must not contain a NUL character'
  }
  $builder = [Text.StringBuilder]::new(2 * $Argument.Length + 2)
  $null = $builder.Append('"')
  $backslashes = 0
  foreach ($character in $Argument.ToCharArray()) {
    if ($character -eq '\') {
      $backslashes++
      continue
    }
    if ($character -eq '"') {
      $null = $builder.Append('\', 2 * $backslashes + 1)
      $null = $builder.Append('"')
    } else {
      $null = $builder.Append('\', $backslashes)
      $null = $builder.Append($character)
    }
    $backslashes = 0
  }
  $null = $builder.Append('\', 2 * $backslashes)
  $null = $builder.Append('"')
  return $builder.ToString()
}

# Launches a native child with a real argument vector, joined only at this boundary. The
# child inherits this process's standard handles, and BASH_ENV and ENV never reach it.
function Invoke-NativeProcess {
  param(
    [Parameter(Mandatory = $true)]
    [string] $FileName,
    [Parameter(Mandatory = $true)]
    [AllowEmptyCollection()]
    [AllowEmptyString()]
    [string[]] $Arguments,
    [string] $WorkingDirectory = ''
  )

  $information = [Diagnostics.ProcessStartInfo]::new()
  $information.FileName = $FileName
  $information.Arguments =
    ($Arguments | ForEach-Object { ConvertTo-NativeArgument -Argument $_ }) -join ' '
  $information.UseShellExecute = $false
  if (-not [string]::IsNullOrEmpty($WorkingDirectory)) {
    $information.WorkingDirectory = $WorkingDirectory
  }
  $information.EnvironmentVariables.Remove('BASH_ENV')
  $information.EnvironmentVariables.Remove('ENV')
  $process = [Diagnostics.Process]::new()
  $process.StartInfo = $information
  try {
    $null = $process.Start()
  } catch {
    $process.Dispose()
    throw
  }
  $process.WaitForExit()
  $status = $process.ExitCode
  $process.Dispose()
  return $status
}

function Invoke-Bootstrap {
  param(
    [AllowEmptyCollection()]
    [AllowEmptyString()]
    [string[]] $Arguments = @()
  )

  $action = if ($Arguments.Count -eq 0) { 'help' } else { $Arguments[0] }
  if (@('-h', '--help', 'help') -ccontains $action) {
    foreach ($line in Get-Usage) {
      [Console]::Out.WriteLine($line)
    }
    return
  }
  Assert-Windows
  $root = [IO.Path]::GetFullPath($PSScriptRoot)
  $adjacent = Assert-AdjacentScript -Root $root
  $bash = Get-GitBashPath
  if ($null -eq $bash) {
    if (-not (Install-GitForWindows)) {
      return
    }
    # WinGet changed the machine, not this process's PATH: rediscover from Git and the
    # registry keys, which need no refreshed environment.
    $bash = Get-GitBashPath
    if ($null -eq $bash) {
      throw 'Git for Windows was installed but its bin\bash.exe was not found; install it manually from https://gitforwindows.org, then run setup.ps1 again'
    }
  }
  $status = Invoke-NativeProcess -FileName $bash -WorkingDirectory $root -Arguments @(
    @('--noprofile', '--norc', '--', ($adjacent -replace '\\', '/')) + $Arguments)
  # Bash's reserved reboot status crosses to the outer Windows PowerShell convention.
  if ($status -eq 194) {
    $status = 3010
  }
  $script:ExitStatus = $status
}

if ($MyInvocation.InvocationName -cne '.') {
  try {
    Invoke-Bootstrap -Arguments ([string[]] $args)
  } catch {
    Write-Error -Message "error: $($_.Exception.Message)" -ErrorAction Continue
    exit 1
  }
  exit $script:ExitStatus
}
