@echo off
rem Updates the VIGIL lab cloud (platform) and the VIGIL Edge on this PC from the lab kit,
rem WITHOUT changing the public link. Settings, devices and pairing are kept.
net session >nul 2>&1 || (powershell -NoProfile -Command "Start-Process -Verb RunAs -FilePath '%~f0'" & exit /b)
set KIT=%~dp0platform
set DST=C:\ProgramData\Pixora\Vigil\platform
echo Copying the new cloud files...
robocopy "%KIT%\src" "%DST%\src" /E /NFL /NDL /NJH /NJS >nul
robocopy "%KIT%\web" "%DST%\web" /E /NFL /NDL /NJH /NJS >nul
echo Restarting the cloud program (the lab runner starts it again within 5 seconds; the link stays the same)...
powershell -NoProfile -Command "Get-CimInstance Win32_Process -Filter \"Name='node.exe'\" | Where-Object { $_.CommandLine -like '*main.ts*serve*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }"
timeout /t 8 >nul
type C:\ProgramData\Pixora\Vigil\platform.out.log
if exist "C:\Program Files\Pixora\VIGIL Edge\vigil-edge.exe" (
  echo Updating VIGIL Edge on this PC - settings and devices are kept...
  "%~dp0vigil-edge-windows-amd64.exe" install -quiet
)
echo.
echo Done. Dashboard link (unchanged):
type C:\ProgramData\Pixora\Vigil\PUBLIC-URL.txt
pause
