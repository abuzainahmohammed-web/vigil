@echo off
rem Builds VigilRmc4Lab.cpz for the RMC4. Output and errors go to build.log next to this file.
cd /d "%~dp0"
del /q VigilRmc4Lab.cpz >nul 2>&1
if exist bin rmdir /s /q bin
echo Building VIGIL RMC4 program...
( echo == %DATE% %TIME% & dotnet build VigilRmc4Lab.csproj -c Release -nologo -v:minimal & echo == cpz files & dir /s /b bin\*.cpz ) > build.log 2>&1
for /r bin %%f in (*.cpz) do copy /y "%%f" "%~dp0VigilRmc4Lab.cpz" >nul
if exist VigilRmc4Lab.cpz (echo DONE: new VigilRmc4Lab.cpz is ready.) else (echo BUILD FAILED - tell Claude, it will read build.log.)
pause
