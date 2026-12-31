@echo off
rem Builds and starts every site in Docker. Usage: sites [up^|down^|logs]
setlocal
cd /d "%~dp0"
if "%~1"=="" goto up
if /i "%~1"=="up" goto up
if /i "%~1"=="down" goto down
if /i "%~1"=="logs" goto logs
echo Usage: sites [up^|down^|logs]
exit /b 2

:up
docker info >nul 2>&1
if errorlevel 1 (
  echo Docker isn't running. Start Docker Desktop, then try again.
  exit /b 1
)
if not exist watercooler\data mkdir watercooler\data
docker compose up --build --detach --wait --remove-orphans
if errorlevel 1 exit /b 1
echo Watercooler: http://127.0.0.1:4747
echo Staff:       http://127.0.0.1:4747/staff.html
exit /b 0

:down
docker compose down
exit /b

:logs
docker compose logs --follow
exit /b
