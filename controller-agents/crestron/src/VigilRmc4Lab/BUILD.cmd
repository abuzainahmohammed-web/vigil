@echo off
rem Builds VigilRmc4Lab.cpz for the RMC4. Output and errors go to build.log next to this file.
cd /d "%~dp0"
echo Building VIGIL RMC4 program... (first build downloads the Crestron SDK, about 1-2 minutes)
( echo == %DATE% %TIME% & where dotnet & dotnet --list-sdks & dotnet build VigilRmc4Lab.csproj -c Release -nologo -v:minimal & echo == cpz files & dir /s /b *.cpz ) > build.log 2>&1
for /r %%f in (*.cpz) do copy /y "%%f" "%~dp0VigilRmc4Lab.cpz" >nul
if exist VigilRmc4Lab.cpz (echo DONE: VigilRmc4Lab.cpz is ready.) else (echo Build did not produce a .cpz - Claude will read build.log.)
pause
