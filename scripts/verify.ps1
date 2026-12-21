# Agent-first verification runner for muse (Windows pwsh).
# Prefers native `go` when available; otherwise runs scripts/verify.sh inside
# Docker `golang:1.26` with persistent Go module/build caches.
param(
    [Parameter(Mandatory = $true)]
    [ValidateSet("fast", "scope", "full", "smoke")]
    [string]$Mode,

    [Parameter(Position = 0)]
    [string]$Target = ""
)

$ErrorActionPreference = "Stop"

$RepoRoot = (Resolve-Path (Join-Path $PSScriptRoot "..")).Path
$GoImage = if ($env:MUSE_GO_IMAGE) { $env:MUSE_GO_IMAGE } else { "golang:1.26" }

function Convert-ToWslPath([string]$WinPath) {
    $full = (Resolve-Path $WinPath).Path
    if ($full -match '^([A-Za-z]):\\(.*)$') {
        $drive = $Matches[1].ToLower()
        $rest = $Matches[2] -replace '\\', '/'
        return "/mnt/$drive/$rest"
    }
    return ($full -replace '\\', '/')
}

function Invoke-NativeGo {
    Push-Location $RepoRoot
    try {
        switch ($Mode) {
            "fast" {
                go vet ./...
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                go test -failfast -short ./...
                exit $LASTEXITCODE
            }
            "scope" {
                if ([string]::IsNullOrWhiteSpace($Target)) {
                    Write-Error "verify:scope requires a test regex (e.g. task verify:scope -- TestParseDelta)"
                    exit 2
                }
                go vet ./...
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                go test -failfast -count=1 -run $Target ./...
                exit $LASTEXITCODE
            }
            "full" {
                go vet ./...
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                $prevOS = $env:GOOS; $prevArch = $env:GOARCH
                try {
                    $env:GOOS = "windows"; $env:GOARCH = "amd64"
                    go vet ./...
                    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                } finally {
                    $env:GOOS = $prevOS; $env:GOARCH = $prevArch
                }
                go test -count=1 ./...
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                $tmpExe = Join-Path ([IO.Path]::GetTempPath()) ("muse-build-check-" + $PID + ".exe")
                try {
                    $env:GOOS = "windows"; $env:GOARCH = "amd64"
                    go build -ldflags "-X main.buildVersion=verify-check" -o $tmpExe ./cmd/muse
                    exit $LASTEXITCODE
                } finally {
                    $env:GOOS = $prevOS; $env:GOARCH = $prevArch
                    Remove-Item $tmpExe -ErrorAction SilentlyContinue
                }
            }
            "smoke" {
                $tmpExe = Join-Path ([IO.Path]::GetTempPath()) ("muse-smoke-" + $PID + ".exe")
                try {
                    go build -ldflags "-X main.buildVersion=smoke-test" -o $tmpExe ./cmd/muse
                    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                    $ver = & $tmpExe version
                    if ($LASTEXITCODE -ne 0 -or $ver -notmatch "muse smoke-test") {
                        Write-Error "Unexpected version output: $ver"
                        exit 1
                    }
                    & $tmpExe --help | Out-Null
                    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                    & $tmpExe skills list | Out-Null
                    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                    Write-Host "smoke ok: $ver"
                } finally {
                    Remove-Item $tmpExe -ErrorAction SilentlyContinue
                }
            }
        }
    } finally {
        Pop-Location
    }
}

function Resolve-DockerRunner {
    # Prefer WSL docker-debian when present: running via wsl.exe keeps the WSL
    # VM awake for the duration of the command instead of racing idle shutdown
    # over tcp://localhost:2375.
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

function Invoke-DockerGo {
    $runner = Resolve-DockerRunner
    if (-not $runner) {
        Write-Error "Neither native 'go' nor a reachable 'docker' daemon (native or WSL docker-debian) is available."
        exit 1
    }
    if ($Mode -eq "scope" -and [string]::IsNullOrWhiteSpace($Target)) {
        Write-Error "verify:scope requires a test regex (e.g. task verify:scope -- TestParseDelta)"
        exit 2
    }
    $mountSrc = Convert-ToWslPath $RepoRoot
    $dockerArgs = @(
        "run", "--rm",
        "-v", "${mountSrc}:/src",
        "-v", "muse-gomodcache:/go/pkg/mod",
        "-v", "muse-gobuildcache:/root/.cache/go-build",
        "-w", "/src",
        $GoImage, "sh", "scripts/verify.sh", $Mode
    )
    if ($Target -ne "") {
        $dockerArgs += $Target
    }
    $exitCode = 0
    for ($attempt = 1; $attempt -le 2; $attempt++) {
        if ($runner.Mode -eq "wsl") {
            & wsl.exe -d $runner.Distro -- docker @dockerArgs
        } else {
            & docker @dockerArgs
        }
        $exitCode = $LASTEXITCODE
        # Exit 125 is Docker CLI/daemon transport failure (e.g., WSL idle reconnect),
        # never a Go test/vet failure inside the container. Retry once on 125.
        if ($exitCode -ne 125) {
            break
        }
        Start-Sleep -Milliseconds 500
    }
    exit $exitCode
}

if (Get-Command go -ErrorAction SilentlyContinue) {
    Invoke-NativeGo
} else {
    Invoke-DockerGo
}
