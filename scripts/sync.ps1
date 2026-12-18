# muse.exe source sync over Tailscale file MCP (no GitHub remote needed).
# Transport is a git bundle, base64-encoded so it can travel through the
# text-only file MCP channel.
#
# Usage (run inside the muse\ source folder):
#   .\scripts\sync.ps1 status
#   .\scripts\sync.ps1 export [file]   # local commits -> bundle.b64 for cloud
#   .\scripts\sync.ps1 import [file]   # cloud bundle.b64 -> fetch + merge
#
# Rules: commit before export; import refuses a dirty tree; merge only,
# never force, never reset the other side's work away.
param(
    [Parameter(Position = 0)][string]$Action = "status",
    [Parameter(Position = 1)][string]$File = ""
)
$ErrorActionPreference = "Stop"

function Assert-Clean {
    $dirty = git status --porcelain
    if ($dirty) {
        Write-Host "Working tree is dirty. Commit first (local snapshot), then sync:"
        Write-Host $dirty
        exit 1
    }
}

switch ($Action) {
    "status" {
        git status --short --branch
        Write-Host "HEAD: $(git rev-parse HEAD)"
        git branch -a
    }
    "export" {
        Assert-Clean
        if (-not $File) { $File = "sync-out.bundle.b64" }
        $bundle = [IO.Path]::ChangeExtension($File, $null).TrimEnd('.')
        if (-not $bundle.EndsWith(".bundle")) { $bundle = "$bundle.bundle" }
        git bundle create $bundle --all
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        $b64 = [Convert]::ToBase64String([IO.File]::ReadAllBytes((Join-Path (Get-Location).Path $bundle)), 'InsertLineBreaks')
        [IO.File]::WriteAllText((Join-Path (Get-Location).Path $File), $b64)
        Remove-Item $bundle
        Write-Host "Exported $(git rev-parse --short HEAD) -> $File ($((Get-Item $File).Length) bytes)"
        Write-Host "Cloud side: pull this file via file MCP, then scripts/pull-local.sh $File"
    }
    "import" {
        Assert-Clean
        if (-not $File) { $File = "sync-in.bundle.b64" }
        $bundle = [IO.Path]::ChangeExtension($File, $null).TrimEnd('.')
        if (-not $bundle.EndsWith(".bundle")) { $bundle = "$bundle.bundle" }
        $bytes = [Convert]::FromBase64String([IO.File]::ReadAllText((Join-Path (Get-Location).Path $File)))
        [IO.File]::WriteAllBytes((Join-Path (Get-Location).Path $bundle), $bytes)
        try {
            git bundle verify $bundle
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            git fetch $bundle "+refs/heads/*:refs/remotes/cloud/*"
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        } finally {
            Remove-Item $bundle -ErrorAction SilentlyContinue
        }
        # Fast-forward when possible, otherwise a real merge commit.
        # The merge commit must then be exported back so both HEADs match.
        git merge --no-edit refs/remotes/cloud/main
        if ($LASTEXITCODE -ne 0) {
            Write-Host "Merge conflict: stop, resolve deliberately, commit, then export back."
            exit $LASTEXITCODE
        }
        Write-Host "HEAD: $(git rev-parse HEAD)"
    }
    default {
        Write-Host "Usage: sync.ps1 [status|export|import] [file]"
        exit 2
    }
}
