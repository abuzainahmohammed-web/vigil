@echo off
rem VIGIL Edge setup: double-click. Windows asks for administrator permission: click Yes.
net session >nul 2>&1
if %errorlevel% neq 0 (
  powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
  exit /b
)
"%~dp0vigil-edge.exe" install
echo.
echo Press any key to close this window.
pause >nul
