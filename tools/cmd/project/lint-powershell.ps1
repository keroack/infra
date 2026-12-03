#Requires -Version 7.6
# Native gap: PSScriptAnalyzer's severity filter omits parser errors; Infra also needs a pinned module cache.

[CmdletBinding()]
param(
  [Parameter(Mandatory = $true)]
  [ValidatePattern('\A[0-9]+\.[0-9]+\.[0-9]+\z')]
  [string] $AnalyzerVersion,
  [Parameter(Mandatory = $true, ValueFromRemainingArguments = $true)]
  [ValidateNotNullOrEmpty()]
  [string[]] $Path
)

Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'

$resolvedPaths = @(foreach ($file in $Path) {
  $item = Get-Item -LiteralPath $file -Force
  if ($item.PSIsContainer -or $item.Extension -notin @('.ps1', '.psm1', '.psd1')) {
    throw "Expected a PowerShell file: $file"
  }
  # PSScriptAnalyzer's Warning/Error severity filter omits parser errors.
  $tokens = $null
  $parseErrors = $null
  $null = [System.Management.Automation.Language.Parser]::ParseFile(
    $item.FullName, [ref] $tokens, [ref] $parseErrors
  )
  if ($parseErrors.Count -gt 0) {
    throw "PowerShell syntax error in ${file}: $($parseErrors[0].Message)"
  }
  $item.FullName
})

function Get-CachedAnalyzer {
  param([string] $Cache, [string] $Version)
  $modules = Join-Path -Path $Cache -ChildPath 'powershell-modules'
  $saved = Join-Path -Path $modules -ChildPath "PSScriptAnalyzer/$Version"
  $manifest = Join-Path -Path $saved -ChildPath 'PSScriptAnalyzer.psd1'
  if (Test-Path -LiteralPath $manifest -PathType Leaf) {
    return $manifest
  }
  $staging = Join-Path -Path $modules -ChildPath ".staging-$([guid]::NewGuid().ToString('N'))"
  $null = New-Item -ItemType Directory -Force -Path $staging
  try {
    Save-Module -Name PSScriptAnalyzer -RequiredVersion $Version -Repository PSGallery `
      -Path $staging -Force
    $null = New-Item -ItemType Directory -Force -Path (Split-Path -Parent -Path $saved)
    if (-not $IsWindows) {
      # act's containers run with an open umask; code other users could rewrite must not load.
      & chmod -R go-w -- $modules
      if ($LASTEXITCODE -ne 0) {
        throw "Could not restrict write access to $modules"
      }
    }
    try {
      # Concurrent runs each save a copy; the first rename wins and the others keep it.
      [IO.Directory]::Move((Join-Path -Path $staging -ChildPath "PSScriptAnalyzer/$Version"), $saved)
    } catch [IO.IOException] {
      if (-not (Test-Path -LiteralPath $manifest -PathType Leaf)) {
        throw
      }
    }
  } finally {
    Remove-Item -LiteralPath $staging -Recurse -Force -ErrorAction SilentlyContinue
  }
  return $manifest
}

$module = Get-Module -ListAvailable -Name PSScriptAnalyzer |
  Where-Object { $_.Version -eq [version] $AnalyzerVersion }
if ($null -eq $module -and $env:KEROACK_DOWNLOAD_CACHE) {
  # Local CI starts each run in a fresh container, whose user modules do not last.
  Import-Module -Name (Get-CachedAnalyzer -Cache $env:KEROACK_DOWNLOAD_CACHE `
      -Version $AnalyzerVersion) -ErrorAction Stop
} else {
  if ($null -eq $module) {
    Install-Module -Name PSScriptAnalyzer -RequiredVersion $AnalyzerVersion `
      -Repository PSGallery -Scope CurrentUser -Force -Confirm:$false
  }
  Import-Module -Name PSScriptAnalyzer -RequiredVersion $AnalyzerVersion -ErrorAction Stop
}

$issues = @(foreach ($resolvedPath in $resolvedPaths) {
  # Invoke-ScriptAnalyzer accepts wildcard paths and has no LiteralPath parameter.
  Invoke-ScriptAnalyzer -Path ([WildcardPattern]::Escape($resolvedPath)) -Severity Warning,Error
})
foreach ($issue in $issues) {
  [Console]::Error.WriteLine(
    '{0}:{1}: {2} {3}: {4}',
    $issue.ScriptPath, $issue.Line, $issue.Severity, $issue.RuleName, $issue.Message
  )
}
if ($issues.Count -gt 0) {
  exit 1
}
