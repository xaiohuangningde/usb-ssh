param(
    [string]$NodeExecutable,
    [string]$PiDirectory,
    [string]$NodeLicense,
    [string]$PiLicense
)

$ErrorActionPreference = 'Stop'
$usbRuntimeOptions = @($NodeExecutable, $PiDirectory, $NodeLicense, $PiLicense).Where({ $_ })
if ($usbRuntimeOptions.Count -notin 0, 4) {
    throw 'Provide NodeExecutable, PiDirectory, NodeLicense and PiLicense together.'
}
$usbIncludePi = $usbRuntimeOptions.Count -eq 4

Push-Location -LiteralPath $PSScriptRoot
$usbStage = $null
$usbArchiveStage = $null
try {
    if ((go env GOOS) -ne 'windows' -or (go env GOARCH) -ne 'amd64') {
        throw 'Use a Windows amd64 Go toolchain.'
    }

    $usbDist = (New-Item -ItemType Directory -Path 'dist' -Force).FullName
    $usbStage = (New-Item -ItemType Directory -Path (Join-Path $usbDist ('release-' + [guid]::NewGuid().ToString('N')))).FullName
    $usbField = (New-Item -ItemType Directory -Path (Join-Path $usbStage '程序')).FullName
    $usbManager = (New-Item -ItemType Directory -Path (Join-Path $usbStage '管理端')).FullName
    $usbLicenses = (New-Item -ItemType Directory -Path (Join-Path $usbStage 'licenses')).FullName

    $usbTargets = [ordered]@{
        '.' = (Join-Path $usbStage '启动SSH.exe')
        './cmd/usb-ssh-admin' = (Join-Path $usbField 'USB-SSH-Admin.exe')
        './cmd/usb-ssh-connect' = (Join-Path $usbManager 'USB-SSH-Connect.exe')
        './cmd/usb-ssh-board' = (Join-Path $usbManager 'USB-SSH-Board.exe')
    }
    foreach ($usbTarget in $usbTargets.Keys) {
        $usbFlags = if ($usbTarget -eq '.') { '-s -w -X main.fieldBrowserMode=bilibili' } else { '-s -w' }
        go build -trimpath -ldflags $usbFlags -o $usbTargets[$usbTarget] $usbTarget
        if ($LASTEXITCODE -ne 0) { throw "Build failed for $usbTarget." }
    }

    Copy-Item -LiteralPath (Join-Path (go env GOROOT) 'LICENSE') -Destination (Join-Path $usbLicenses 'go.txt')
    $usbModules = go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}|{{.Dir}}{{end}}{{end}}' @($usbTargets.Keys)
    if ($LASTEXITCODE -ne 0) { throw 'Cannot list Go dependencies.' }
    foreach ($usbEntry in ($usbModules | Where-Object { $_ -like '*|*' } | Sort-Object -Unique)) {
        $usbModule, $usbModuleDir = $usbEntry -split '\|', 2
        $usbNotices = @(Get-ChildItem -LiteralPath $usbModuleDir -File | Where-Object {
            $_.Extension -ne '.go' -and $_.Name -match '^(LICENSE|LICENCE|COPYING|NOTICE|PATENTS)([._-]|$)'
        })
        if ($usbNotices.Count -eq 0) { throw "Cannot locate license for $usbModule." }
        $usbNoticeDir = (New-Item -ItemType Directory -Path (Join-Path $usbLicenses ($usbModule -replace '/', '_')) -Force).FullName
        $usbNotices | Copy-Item -Destination $usbNoticeDir
    }

    if ($usbIncludePi) {
        $usbPiRoot = (Resolve-Path -LiteralPath $PiDirectory).Path
        $usbPiMeta = Get-Content -LiteralPath (Join-Path $usbPiRoot 'package.json') -Raw | ConvertFrom-Json
        if ($usbPiMeta.name -ne '@earendil-works/pi-coding-agent' -or
            -not (Test-Path -PathType Leaf -LiteralPath (Join-Path $usbPiRoot 'dist/bundle/cli.js'))) {
            throw 'Use an installed Pi coding agent with its standalone bundle.'
        }
        $usbRuntime = (New-Item -ItemType Directory -Path (Join-Path $usbField 'runtime')).FullName
        $usbPiDestination = (New-Item -ItemType Directory -Path (Join-Path $usbRuntime 'pi')).FullName
        Copy-Item -LiteralPath $NodeExecutable -Destination (Join-Path $usbRuntime 'node.exe')
        foreach ($usbPiSubdir in @('dist', 'node_modules')) {
            $usbPiSource = Join-Path $usbPiRoot $usbPiSubdir
            if (-not (Test-Path -LiteralPath $usbPiSource -PathType Container)) { throw "Missing Pi $usbPiSubdir." }
            & robocopy.exe $usbPiSource (Join-Path $usbPiDestination $usbPiSubdir) /E /XJ /R:1 /W:1 /NJH /NJS /NFL /NDL /NP /XD .git /XF .npmrc .env .env.* auth.json glm-access.json public-board.json tailscale-auth.key *.pem *.key *.map | Out-Null
            if ($LASTEXITCODE -ge 8) { throw "Cannot copy Pi $usbPiSubdir." }
        }
        Copy-Item -LiteralPath (Join-Path $usbPiRoot 'package.json'), 'ui/usb-status.mjs' -Destination $usbPiDestination
        Copy-Item -LiteralPath $NodeLicense -Destination (Join-Path $usbLicenses 'node.txt')
        Copy-Item -LiteralPath $PiLicense -Destination (Join-Path $usbLicenses 'pi.txt')
    }

    Copy-Item -LiteralPath 'config/controller.pub.example','config/tailscale-auth.key.example','config/glm-access.example.json','config/public-board.example.json' -Destination $usbField
    Copy-Item -LiteralPath 'README.md' -Destination $usbStage
    Copy-Item -LiteralPath 'skills' -Destination $usbStage -Recurse
    $usbArchive = Join-Path $usbDist 'USB-SSH-Windows-x64.zip'
    $usbArchiveStage = Join-Path $usbDist ('release-' + [guid]::NewGuid().ToString('N') + '.zip.tmp')
    [IO.Compression.ZipFile]::CreateFromDirectory(
        $usbStage, $usbArchiveStage, [IO.Compression.CompressionLevel]::Optimal, $false, [Text.Encoding]::UTF8
    )
    [IO.File]::Move($usbArchiveStage, $usbArchive, $true)
    Write-Output $usbArchive
} finally {
    if ($usbArchiveStage -and (Test-Path -LiteralPath $usbArchiveStage -PathType Leaf)) {
        Remove-Item -LiteralPath $usbArchiveStage -Force
    }
    if ($usbStage) {
        $usbResolvedStage = (Resolve-Path -LiteralPath $usbStage).Path
        if ((Split-Path -Parent $usbResolvedStage) -eq $usbDist -and (Split-Path -Leaf $usbResolvedStage) -like 'release-*') {
            Remove-Item -LiteralPath $usbResolvedStage -Recurse -Force
        }
    }
    Pop-Location
}
