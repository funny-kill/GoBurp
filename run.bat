@echo off
REM build from source, output to dist\GoBurp.exe
cd /d "%~dp0"
go build -trimpath -ldflags "-s -w" -o dist\GoBurp.exe . || goto fail
start "" dist\GoBurp.exe
exit /b 0

:fail
echo.
echo Build failed, see errors above.
pause
exit /b 1
