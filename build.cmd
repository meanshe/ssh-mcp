@echo off
setlocal EnableDelayedExpansion
rem ssh-mcp build entry (Windows). Output: dist\ at repo root.
rem   build.cmd           -> all
rem   build.cmd all       -> vet + test + dev + deploy
rem   build.cmd dev       -> current platform binary only
rem   build.cmd deploy    -> cross build + packages + SHA256 + auto-install current platform
rem   build.cmd clean     -> remove dist\
rem Install: auto-install current-platform package after deploy.
rem   INSTALL_ROOT  default D:\workbench\apps\ssh-mcp
rem   INSTALL=0     skip auto install
rem Stage: STAGE=alpha|beta|rc|final (default final, no suffix), STAGE_NUM=1..n
rem Package name: <product>-<version><stage>-<os>-<arch>[-<locale>].<ext>
rem Locale: omitted by default (= default Chinese); set LOCALE=en_US for non-Chinese builds.
rem CLDR underscore form (zh_CN, zh_Hans_CN, en_US); LOCALE=none also omits it.

set "ROOT=%~dp0"
set "DIST=%ROOT%dist"
set "PKG=%DIST%\packages"
set "CODE=%ROOT%code"
set "PRODUCT=ssh-mcp"
for /f "tokens=4 delims= " %%v in ('findstr /b /c:"var Version =" "%CODE%\internal\version\version.go"') do set "VERSION=%%v"
set "VERSION=%VERSION:"=%"
set "LDFLAGS=-s -w -X github.com/meanshe/ssh-mcp/internal/version.Version=%VERSION%"

set "STAGE=%STAGE%"
if "%STAGE%"=="" set "STAGE=final"
set "STAGE_NUM=%STAGE_NUM%"
set "TAG="
if /i "%STAGE%"=="alpha" set "TAG=-alpha%STAGE_NUM%"
if /i "%STAGE%"=="beta"  set "TAG=-beta%STAGE_NUM%"
if /i "%STAGE%"=="rc"    set "TAG=-rc%STAGE_NUM%"
if /i "%STAGE%"=="final" set "TAG="
if /i "%STAGE%"=="release" set "TAG="

set "LOCALE=%LOCALE%"
set "LOCALE_TAG="
if "%LOCALE%"=="" goto :locale_ok
if /i "%LOCALE%"=="none" goto :locale_ok
set "LOCALE_TAG=-%LOCALE%"
rem '-' is the top-level field separator and must not appear in the locale field.
echo(%LOCALE%| findstr /c:"-" >nul
if not errorlevel 1 (
  echo illegal LOCALE: %LOCALE% ^(use CLDR underscore form, e.g. zh_CN^)
  exit /b 1
)
:locale_ok

set "INSTALL=%INSTALL%"
if "%INSTALL%"=="" set "INSTALL=1"
set "INSTALL_ROOT=%INSTALL_ROOT%"
if "%INSTALL_ROOT%"=="" set "INSTALL_ROOT=D:\workbench\apps\ssh-mcp"

set "ACTION=%~1"
if "%ACTION%"=="" set "ACTION=all"
if /i "%ACTION%"=="dev"    goto :dev
if /i "%ACTION%"=="deploy" goto :deploy
if /i "%ACTION%"=="clean"  goto :clean
if /i "%ACTION%"=="all"    goto :all
echo usage: %~nx0 {all^|dev^|deploy^|clean}
exit /b 1

:all
pushd "%CODE%"
go vet ./...
if errorlevel 1 goto :failall
go test ./... -count=1
if errorlevel 1 goto :failall
popd
call :dev
if errorlevel 1 goto :fail
call :deploy
if errorlevel 1 goto :fail
exit /b 0
:failall
popd
goto :fail

:dev
if not exist "%DIST%" mkdir "%DIST%"
pushd "%CODE%"
echo ==^> dev windows/amd64
set "CGO_ENABLED=0"
go build -trimpath -ldflags "%LDFLAGS%" -o "%DIST%\ssh-mcp.exe" .\cmd\ssh-mcp
if errorlevel 1 (popd & goto :fail)
popd
echo     -^> %DIST%\ssh-mcp.exe
exit /b 0

:deploy
if not exist "%PKG%" mkdir "%PKG%"
del /q "%PKG%\*.tar.gz" "%PKG%\*.zip" "%PKG%\*.sha256" "%PKG%\SHA256SUMS" 2>nul
del /q "%DIST%\ssh-mcp-*-*" 2>nul
call :pack windows amd64 "" windows-amd64 zip
if errorlevel 1 goto :fail
call :pack linux amd64 "" linux-amd64 tgz
if errorlevel 1 goto :fail
call :pack linux arm64 "" linux-arm64 tgz
if errorlevel 1 goto :fail
call :pack linux arm 5 linux-armv5 tgz
if errorlevel 1 goto :fail
call :pack linux arm 7 linux-armv7 tgz
if errorlevel 1 goto :fail
call :install
if errorlevel 1 goto :fail
exit /b 0

rem Auto-install: pick current-platform archive, cd to install root, extract.
rem Only managed dirs are replaced; data under var\ is preserved.
:install
if "%INSTALL%"=="0" (
  echo ==^> install skipped ^(INSTALL=0^)
  exit /b 0
)
set "IARC="
for %%f in ("%PKG%\%PRODUCT%-%VERSION%%TAG%-windows-amd64%LOCALE_TAG%.zip") do if exist "%%f" set "IARC=%%~f"
if not defined IARC (
  echo ==^> install skipped ^(no windows-amd64 archive^)
  exit /b 0
)
echo ==^> install windows/amd64 -^> %INSTALL_ROOT%
if not exist "%INSTALL_ROOT%" mkdir "%INSTALL_ROOT%"
rem Check target exe is not locked by a running MCP service before replacing it.
set "LOCKED="
if exist "%INSTALL_ROOT%\bin\%PRODUCT%.exe" (
  2>nul (>>"%INSTALL_ROOT%\bin\%PRODUCT%.exe" echo.) || set "LOCKED=1"
)
if defined LOCKED (
  echo     -^> target exe is locked by a running process; skip install, archive is ready
  exit /b 0
)
for %%d in (bin etc man lib includes) do if exist "%INSTALL_ROOT%\%%d" rmdir /s /q "%INSTALL_ROOT%\%%d"
pushd "%INSTALL_ROOT%"
tar -xf "%IARC%"
if errorlevel 1 (popd ^& exit /b 1)
popd
echo     -^> %INSTALL_ROOT%\bin\%PRODUCT%.exe
exit /b 0

rem %1=os %2=arch %3=goarm %4=suffix %5=kind(zip|tgz)
:pack
set "POS=%~1"
set "PARCH=%~2"
set "PGOARM=%~3"
set "PSUFFIX=%~4"
set "PKIND=%~5"
set "STAGE_DIR=%TEMP%\ssh-mcp-stage-%PSUFFIX%"
if exist "%STAGE_DIR%" rmdir /s /q "%STAGE_DIR%"
for %%d in (bin etc\ssh_mcp man lib includes var\logs) do mkdir "%STAGE_DIR%\%%d"
copy /y "%CODE%\.mcp.json.example" "%STAGE_DIR%\etc\ssh_mcp\" >nul
copy /y "%CODE%\.mcp.json.http.example" "%STAGE_DIR%\etc\ssh_mcp\" >nul
copy /y "%CODE%\README.md" "%STAGE_DIR%\" >nul
copy /y "%ROOT%LICENSE" "%STAGE_DIR%\" >nul
type nul > "%STAGE_DIR%\lib\.gitkeep"
type nul > "%STAGE_DIR%\includes\.gitkeep"
type nul > "%STAGE_DIR%\var\logs\.gitkeep"
> "%STAGE_DIR%\man\ssh-mcp.1" echo .TH SSH-MCP 1 "2026-12-16" "ssh-mcp %VERSION%" "User Commands"
>> "%STAGE_DIR%\man\ssh-mcp.1" echo .SH NAME
>> "%STAGE_DIR%\man\ssh-mcp.1" echo ssh-mcp - SSH session manager for Model Context Protocol
>> "%STAGE_DIR%\man\ssh-mcp.1" echo .SH SYNOPSIS
>> "%STAGE_DIR%\man\ssh-mcp.1" echo ssh-mcp [stdio^|http] [version]
>> "%STAGE_DIR%\man\ssh-mcp.1" echo .SH DESCRIPTION
>> "%STAGE_DIR%\man\ssh-mcp.1" echo Serves MCP tools over stdio or HTTP.
>> "%STAGE_DIR%\man\ssh-mcp.1" echo .SH FILES
>> "%STAGE_DIR%\man\ssh-mcp.1" echo bin/ssh-mcp, etc/ssh_mcp/, man/ssh-mcp.1, lib/, includes/, var/logs/
>> "%STAGE_DIR%\man\ssh-mcp.1" echo .SH VERSION
>> "%STAGE_DIR%\man\ssh-mcp.1" echo %VERSION%%TAG%

set "BIN=%STAGE_DIR%\bin\ssh-mcp"
if "%PKIND%"=="zip" set "BIN=%BIN%.exe"
set "EXT=.tar.gz"
if "%PKIND%"=="zip" set "EXT=.zip"
set "ARCHIVE=%PKG%\ssh-mcp-%VERSION%%TAG%-%PSUFFIX%%LOCALE_TAG%%EXT%"
for %%f in ("%ARCHIVE%") do set "ARCHIVE_FILE=%%~nxf"

echo ==^> %POS%/%PARCH% GOARM=%PGOARM%
pushd "%CODE%"
set "CGO_ENABLED=0"
set "GOOS=%POS%"
set "GOARCH=%PARCH%"
set "GOARM=%PGOARM%"
go build -trimpath -ldflags "%LDFLAGS%" -o "%BIN%" .\cmd\ssh-mcp
if errorlevel 1 (popd & goto :failpack)
popd

pushd "%STAGE_DIR%"
tar -a -cf "%ARCHIVE%" .
if errorlevel 1 (popd & goto :failpack)
popd

set "SHA="
for /f "skip=1 tokens=1" %%h in ('certutil -hashfile "%ARCHIVE%" SHA256') do if not defined SHA set "SHA=%%h"
> "%ARCHIVE%.sha256" echo %SHA%  %ARCHIVE_FILE%
rmdir /s /q "%STAGE_DIR%"
echo     -^> %ARCHIVE%
echo     -^> %ARCHIVE%.sha256
exit /b 0
:failpack
if exist "%STAGE_DIR%" rmdir /s /q "%STAGE_DIR%"
exit /b 1

:clean
if exist "%DIST%" rmdir /s /q "%DIST%"
echo ==^> cleaned %DIST%
exit /b 0

:fail
echo build failed.
exit /b 1
