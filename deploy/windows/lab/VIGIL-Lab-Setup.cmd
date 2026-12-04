@echo off
rem Double-click to install or repair the VIGIL online lab on this PC.
rem Windows will ask for administrator permission: click Yes.
net session >nul 2>&1
if %errorlevel% neq 0 (
  powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
  exit /b
)
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0setup-lab.ps1"
echo.
echo Done. Press any key to close this window.
pause >nul
