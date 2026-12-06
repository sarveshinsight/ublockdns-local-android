$ErrorActionPreference = "Stop"

function Resolve-DockerExe {
    $cmd = Get-Command docker -ErrorAction SilentlyContinue
    if ($cmd) {
        return $cmd.Source
    }

    $candidates = @(
        "$env:LOCALAPPDATA\Programs\DockerDesktop\resources\bin\docker.exe",
        "$env:ProgramFiles\Docker\Docker\resources\bin\docker.exe"
    )
    foreach ($candidate in $candidates) {
        if (Test-Path $candidate) {
            return $candidate
        }
    }
    return $null
}

$dockerExe = Resolve-DockerExe
if (-not $dockerExe) {
    Write-Host "Docker executable not found on PATH or in Docker Desktop installation folders." -ForegroundColor Red
    exit 1
}

Write-Host "Using Docker: $dockerExe"
$dockerDir = Split-Path $dockerExe -Parent
if ($dockerDir -and ($env:PATH -split ';' -notcontains $dockerDir)) {
    $env:PATH = "$dockerDir;$env:PATH"
}
Write-Host "Building Android Docker Image..."
& $dockerExe build -t ublockdns-android-builder -f Dockerfile.android .

if ($LASTEXITCODE -ne 0) {
    Write-Host "Docker build failed!" -ForegroundColor Red
    exit $LASTEXITCODE
}

Write-Host "Running compilation inside Docker..."
# Copy workspace archive into the container to avoid Windows/OneDrive VirtioFS bind-mount stalls
# while retaining Docker volumes for Gradle, Go, and npm caches.
& $dockerExe rm -f ublockdns-android-compiler 2>$null | Out-Null

$tmpTar = Join-Path $env:TEMP ("ublockdns-android-src-" + [guid]::NewGuid().ToString("N") + ".tar")
try {
    & tar.exe `
        --exclude=".git" `
        --exclude=".hallmark" `
        --exclude="data" `
        --exclude="web/node_modules" `
        --exclude="android-app/app/build" `
        --exclude="android-app/.gradle" `
        --exclude="android-app/app/libs/mobile.aar" `
        --exclude="*.apk" `
        -cf $tmpTar .
    if ($LASTEXITCODE -ne 0) {
        Write-Host "Failed to archive workspace for Docker container!" -ForegroundColor Red
        exit $LASTEXITCODE
    }

    & $dockerExe create --name ublockdns-android-compiler `
        -v ublockdns-gradle-cache:/root/.gradle `
        -v ublockdns-go-cache:/root/go/pkg `
        -v ublockdns-go-build-cache:/root/.cache/go-build `
        -v ublockdns-npm-cache:/root/.npm `
        ublockdns-android-builder `
        /bin/bash -c "tar -xf /tmp/workspace-src.tar -C /workspace && rm -f /tmp/workspace-src.tar && /usr/local/bin/build-android.sh"
    if ($LASTEXITCODE -ne 0) {
        Write-Host "Failed to create Android build container!" -ForegroundColor Red
        exit $LASTEXITCODE
    }

    & $dockerExe cp $tmpTar "ublockdns-android-compiler:/tmp/workspace-src.tar"
    if ($LASTEXITCODE -ne 0) {
        Write-Host "Failed to copy workspace archive into container!" -ForegroundColor Red
        exit $LASTEXITCODE
    }

    & $dockerExe start -a ublockdns-android-compiler
    if ($LASTEXITCODE -ne 0) {
        Write-Host "Android APK build failed!" -ForegroundColor Red
        exit $LASTEXITCODE
    }

    & $dockerExe cp "ublockdns-android-compiler:/workspace/ublockdns-android.apk" (Join-Path $PWD "ublockdns-android.apk")
    if ($LASTEXITCODE -ne 0) {
        Write-Host "Failed to extract built APK from container!" -ForegroundColor Red
        exit $LASTEXITCODE
    }
    New-Item -ItemType Directory -Force -Path (Join-Path $PWD "android-app\app\libs") | Out-Null
    & $dockerExe cp "ublockdns-android-compiler:/workspace/android-app/app/libs/mobile.aar" (Join-Path $PWD "android-app\app\libs\mobile.aar") | Out-Null
} finally {
    & $dockerExe rm -f ublockdns-android-compiler 2>$null | Out-Null
    if (Test-Path $tmpTar) { Remove-Item -Force $tmpTar -ErrorAction SilentlyContinue }
}

Write-Host "Done! Your Android APK is located in the current directory as ublockdns-android.apk" -ForegroundColor Green
