@echo off
REM Request Administrator privileges if not already granted
NET SESSION >nul 2>&1
IF %ERRORLEVEL% NEQ 0 (
    echo Requesting Administrator privileges...
    set "SELF_PATH=%~f0"
    powershell -NoProfile -Command "Start-Process -FilePath $env:SELF_PATH -Verb RunAs"
    exit /b
)

REM Run the PowerShell Controller
powershell.exe -ExecutionPolicy Bypass -WindowStyle Hidden -File "%~dp0UblockDNS-Controller.ps1"
