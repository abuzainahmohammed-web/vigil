@echo off
rem Removes VIGIL Edge from this PC (settings and history are kept unless you add -purge).
net session >nul 2>&1
if %errorlevel% neq 0 (
  powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
  exit /b
)
"%ProgramFiles%\Pixora\VIGIL Edge\vigil-edge.exe" uninstall
pause
