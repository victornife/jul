<#
.SYNOPSIS
    Cross-compiles Jul.IA for Windows and Linux and packages each build with
    its config and deploy assets into dist/ (plus .zip / .tar.gz archives).

.DESCRIPTION
    Go produces a single static, dependency-free binary per platform, so the
    target machine needs nothing installed — just the binary and a config file.
    Python 3 is also required to pin packaged README documentation links to the
    source commit.

    Run from the repository root:
        ./scripts/build-release.ps1
        ./scripts/build-release.ps1 -Version 1.2.3

.PARAMETER Version
    Version string stamped into the binary (main.version). Defaults to 0.1.0-dev.

.PARAMETER Targets
    Which os/arch pairs to build. Defaults to the common desktop/server set.

.PARAMETER Profile
    Build profile: `lean` (default, no optional features) or `full` (all opt-in
    features compiled in). Full adds tags for brotli, zstd, acme, console, otel,
    grpc, http3, importer, wasmplugins, stream, consul, kubernetes, and waf.
#>
[CmdletBinding()]
param(
    [string]$Version = "0.1.0-dev",
    [ValidateSet("lean", "full")]
    [string]$Profile = "lean",
    [string[]]$Targets = @(
        "windows/amd64",
        "windows/arm64",
        "linux/amd64",
        "linux/arm64",
        "darwin/amd64",
        "darwin/arm64"
    )
)

$ErrorActionPreference = "Stop"

# Build-tag mapping for the full profile.
$fullTags = "brotli zstd acme console otel grpc http3 importer wasmplugins stream consul kubernetes waf"

# Resolve the repository root (parent of this script's folder).
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
    $sourceRefOutput = git rev-parse --verify HEAD
    if ($LASTEXITCODE -ne 0) {
        throw "Could not resolve the source commit SHA for README links"
    }
    $sourceRef = ($sourceRefOutput -join "").Trim()
    if ($sourceRef -notmatch '^[0-9a-f]{40}$') {
        throw "Git did not return a full lowercase commit SHA for README links"
    }

    $distRoot = Join-Path $root "dist"
    if (Test-Path $distRoot) { Remove-Item $distRoot -Recurse -Force }
    New-Item -ItemType Directory -Path $distRoot | Out-Null

    $ldflags = "-s -w -X jul/internal/buildmeta.Version=$Version"
    # Pass -tags and its space-separated value as two native arguments.
    # PowerShell does not re-parse an interpolated string into CLI tokens.
    $buildTags = @()
    if ($Profile -eq "full") { $buildTags = @('-tags', $fullTags) }

    foreach ($target in $Targets) {
        $os, $arch = $target.Split("/")
        $name = "jul-$Version-$os-$arch-$Profile"
        $stage = Join-Path $distRoot $name
        New-Item -ItemType Directory -Path $stage | Out-Null

        $binName = if ($os -eq "windows") { "jul.exe" } else { "jul" }
        $binPath = Join-Path $stage $binName

        Write-Host "Building $target ($Profile) -> $binPath" -ForegroundColor Cyan

        # CGO is disabled so the binary is fully static and portable.
        $env:GOOS = $os
        $env:GOARCH = $arch
        $env:CGO_ENABLED = "0"
        go build @buildTags -ldflags $ldflags -o $binPath ./cmd/jul
        if ($LASTEXITCODE -ne 0) { throw "go build failed for $target" }

        Copy-Item (Join-Path $root "README.md") $stage
        Copy-Item (Join-Path $root "GOVERNANCE.md") $stage
        Copy-Item (Join-Path $root "SECURITY.md") $stage
        Copy-Item (Join-Path $root "LICENSE") $stage
        # Bundle the new mandatory provisioning/recovery instructions offline.
        $docDir = Join-Path $stage "docs"
        New-Item -ItemType Directory -Force -Path $docDir | Out-Null
        Copy-Item (Join-Path $root "docs/effective-versions.md") $docDir
        Copy-Item (Join-Path $root "docs/getting-started.md") $docDir
        python (Join-Path $root "scripts/package-readme.py") `
            (Join-Path $stage "README.md") $sourceRef (Join-Path $docDir "getting-started.md")
        if ($LASTEXITCODE -ne 0) { throw "README and guide packaging failed" }
        $assetDir = Join-Path $docDir "assets"
        New-Item -ItemType Directory -Force -Path $assetDir | Out-Null
        foreach ($asset in @("logo.png", "jul-demo-preview.png", "jul-demo.webm")) {
            Copy-Item (Join-Path $root "docs/assets/$asset") $assetDir
        }

        # Bundle a sample config and the matching deploy assets.
        Copy-Item (Join-Path $root "server.toml") (Join-Path $stage "server.toml")
        if ($os -eq "windows") {
            Copy-Item (Join-Path $root "deploy/windows/install-service.ps1") $stage
            Copy-Item (Join-Path $root "deploy/windows/new-secure-data-dir.ps1") $stage
        } elseif ($os -eq "linux") {
            Copy-Item (Join-Path $root "deploy/systemd/jul.service") $stage
            Copy-Item (Join-Path $root "deploy/systemd/jul-readonly.service") $stage
        }

        # Create an archive: .zip for Windows, .tar.gz for Linux.
        if ($os -eq "windows") {
            $archive = Join-Path $distRoot "$name.zip"
            Compress-Archive -Path $stage -DestinationPath $archive -Force
        } else {
            $archive = Join-Path $distRoot "$name.tar.gz"
            tar -czf $archive -C $distRoot $name
            if ($LASTEXITCODE -ne 0) { throw "tar failed for $target" }
        }
        python (Join-Path $root "scripts/verify-release-packages.py") `
            --staged-archive $archive --source-ref $sourceRef
        if ($LASTEXITCODE -ne 0) { throw "Staged archive verification failed for $target" }
        Write-Host "Packaged $archive" -ForegroundColor Green
    }

    Write-Host "`nDone. Artifacts in $distRoot" -ForegroundColor Green
}
finally {
    Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
    Pop-Location
}
