# Release build runner for muse (Windows pwsh).
# Prefers native `go` when available; otherwise runs scripts/release.sh inside
# Docker `golang:1.26` with persistent Go module/build caches.
# Outputs dist/muse-<version>-<goos>-<goarch>.exe (+ .sha256).
# Does NOT overwrite any deployed outer muse.exe.
param(
    [string]$Version = "",
    [string]$GOOS = "windows",
    [string]$GOARCH = "amd64",
    [switch]$TagRelease,
    [switch]$Verify
)

$ErrorActionPreference = "Stop"

$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$GoImage = if ($env:MUSE_GO_IMAGE) { $env:MUSE_GO_IMAGE } else { "golang:1.26" }

if ([string]::IsNullOrWhiteSpace($Version)) {
    $verFile = Join-Path $RepoRoot "VERSION"
    if (Test-Path $verFile) {
        $Version = (Get-Content -Raw $verFile).Trim()
    } else {
        $Version = "v0.2.0-beta.1"
    }
}

$IncludeHash = if ($TagRelease) { "0" } else { "1" }
$GitHash = ""
if ($IncludeHash -eq "1" -and (Get-Command git -ErrorAction SilentlyContinue)) {
    $GitHash = (& git -C $RepoRoot rev-parse --short HEAD 2>$null).Trim()
}

$Stamp = if ($IncludeHash -eq "1" -and $GitHash -ne "") { "${Version}+${GitHash}" } else { $Version }
$SafeVer = $Stamp -replace '\+', '-'
$Ext = if ($GOOS -eq "windows") { ".exe" } else { "" }
$OutName = "muse-${SafeVer}-${GOOS}-${GOARCH}${Ext}"
$OutPath = Join-Path $RepoRoot (Join-Path "dist" $OutName)

function Convert-ToWslPath([string]$WinPath) {
    $full = (Resolve-Path $WinPath).Path
    if ($full -match '^([A-Za-z]):\\(.*)$') {
        $drive = $Matches[1].ToLower()
        $rest = $Matches[2] -replace '\\', '/'
        return "/mnt/$drive/$rest"
    }
    return ($full -replace '\\', '/')
}

function Resolve-DockerRunner {
    if (Get-Command wsl.exe -ErrorAction SilentlyContinue) {
        $distro = if ($env:MUSE_DOCKER_WSL_DISTRO) { $env:MUSE_DOCKER_WSL_DISTRO } else { "docker-debian" }
        $null = & wsl.exe -d $distro -- docker info 2>$null
        if ($LASTEXITCODE -eq 0) {
            return @{ Mode = "wsl"; Distro = $distro }
        }
    }
    if (Get-Command docker -ErrorAction SilentlyContinue) {
        $null = & docker info 2>$null
        if ($LASTEXITCODE -eq 0) {
            return @{ Mode = "native" }
        }
    }
    return $null
}

if (Get-Command go -ErrorAction SilentlyContinue) {
    Push-Location $RepoRoot
    try {
        $env:MUSE_GIT_HASH = $GitHash
        $distDir = Join-Path $RepoRoot "dist"
        New-Item -ItemType Directory -Force -Path $distDir | Out-Null
        $prevOS = $env:GOOS; $prevArch = $env:GOARCH; $prevCgo = $env:CGO_ENABLED
        try {
            $env:CGO_ENABLED = "0"
            $env:GOOS = $GOOS
            $env:GOARCH = $GOARCH
            Write-Host "building $OutPath (buildVersion=$Stamp)"
            go build -buildvcs=false -trimpath -ldflags "-s -w -X main.buildVersion=$Stamp" -o $OutPath ./cmd/muse
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        } finally {
            $env:GOOS = $prevOS; $env:GOARCH = $prevArch; $env:CGO_ENABLED = $prevCgo
        }
        $hash = (Get-FileHash -Algorithm SHA256 $OutPath).Hash.ToLower()
        Set-Content -Path "${OutPath}.sha256" -Value "$hash  $OutName" -NoNewline
        Add-Content -Path "${OutPath}.sha256" -Value ""
        Write-Host "checksum: ${OutPath}.sha256"
        $distDocs = Join-Path $distDir "docs"
        New-Item -ItemType Directory -Force -Path $distDocs | Out-Null
        foreach ($doc in @("playbook.md", "playbook-agent.md")) {
            $srcDoc = Join-Path $RepoRoot (Join-Path "docs" $doc)
            if (Test-Path $srcDoc) { Copy-Item -Force $srcDoc (Join-Path $distDocs $doc) }
        }
        Write-Host "docs: $distDocs (playbook.md, playbook-agent.md)"
    } finally {
        Pop-Location
    }
} else {
    $runner = Resolve-DockerRunner
    if (-not $runner) {
        Write-Error "Neither native 'go' nor a reachable 'docker' daemon (native or WSL docker-debian) is available."
        exit 1
    }
    $mountSrc = Convert-ToWslPath $RepoRoot
    $dockerArgs = @(
        "run", "--rm",
        "-e", "MUSE_GIT_HASH=$GitHash",
        "-v", "${mountSrc}:/src",
        "-v", "muse-gomodcache:/go/pkg/mod",
        "-v", "muse-gobuildcache:/root/.cache/go-build",
        "-w", "/src",
        $GoImage, "sh", "scripts/release.sh", $Version, $GOOS, $GOARCH, $IncludeHash
    )
    if ($runner.Mode -eq "wsl") {
        & wsl.exe -d $runner.Distro -- docker @dockerArgs
    } else {
        & docker @dockerArgs
    }
    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}

if ($Verify -and $GOOS -eq "windows") {
    $verOut = & $OutPath version
    if ($LASTEXITCODE -ne 0 -or $verOut -ne "muse $Stamp") {
        Write-Error "Release verify failed: got '$verOut', want 'muse $Stamp'"
        exit 1
    }
    Write-Host "verify ok: $verOut"
}

Write-Host ""
Write-Host "Built: $OutPath"
Write-Host "To deploy safely (Windows), archive the existing exe before swapping:"
Write-Host "  muse update `"$OutPath`""
