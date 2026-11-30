@echo off
setlocal EnableExtensions
pushd "%~dp0"
title Building Quick Download Release...
echo =======================================
echo     Creating Release Package for Users
echo =======================================

echo.
echo [1/4] Compiling Extension (TypeScript)...
pushd extension
call npm install >nul 2>&1
call npm run build
if errorlevel 1 goto :tsc_failed
popd

echo.
echo [2/4] Compiling Go Backend...
pushd backend
go build -trimpath -ldflags "-s -w" -o "..\bin\quick-download.exe" .
if errorlevel 1 goto :go_failed
popd

echo.
echo [3/4] Assembling Release Folder...
if exist ReleaseTemp rmdir /s /q ReleaseTemp
mkdir ReleaseTemp
mkdir ReleaseTemp\extension
mkdir ReleaseTemp\bin
mkdir ReleaseTemp\extension\src

:: Only the files the extension actually loads at runtime.
xcopy /E /I /Y extension\dist ReleaseTemp\extension\dist >nul
xcopy /E /I /Y extension\icons ReleaseTemp\extension\icons >nul
copy extension\manifest.json ReleaseTemp\extension\ >nul
copy extension\popup.html ReleaseTemp\extension\ >nul
copy extension\popup.css ReleaseTemp\extension\ >nul
copy extension\rules.json ReleaseTemp\extension\ >nul
copy extension\src\content.css ReleaseTemp\extension\src\ >nul

:: The engine and its helper binaries. go build leaves "quick-download.exe~"
:: behind when it replaces a locked binary; that stale copy must not ship.
xcopy /Y bin\*.exe ReleaseTemp\bin\ >nul
if exist ReleaseTemp\bin\*.exe~ del /f /q ReleaseTemp\bin\*.exe~ >nul
copy LICENSE ReleaseTemp\ >nul

:: install_host.bat for end users (registers the prebuilt engine, no Go needed)
echo @echo off > ReleaseTemp\install_host.bat
echo title Quick Download - Host Setup >> ReleaseTemp\install_host.bat
echo set /p EXT_ID="Paste your Chrome Extension ID here and press Enter: " >> ReleaseTemp\install_host.bat
echo powershell.exe -ExecutionPolicy Bypass -File "host\install-windows.ps1" -ExtensionId %%EXT_ID%% -SkipBuild >> ReleaseTemp\install_host.bat
echo echo Setup Complete! You can close this window. >> ReleaseTemp\install_host.bat
echo pause >> ReleaseTemp\install_host.bat

mkdir ReleaseTemp\host
copy host\install-windows.ps1 ReleaseTemp\host\ >nul

echo.
echo [4/4] Zipping into QuickDownload-Release.zip...
if exist QuickDownload-Release.zip del QuickDownload-Release.zip
powershell -NoProfile -Command "Compress-Archive -Path ReleaseTemp\* -DestinationPath QuickDownload-Release.zip -Force"
if errorlevel 1 goto :zip_failed
rmdir /s /q ReleaseTemp

echo.
echo =======================================
echo SUCCESS! 'QuickDownload-Release.zip' is ready.
echo Upload it to GitHub Releases - do not commit it.
echo =======================================
goto :done

:tsc_failed
popd
echo.
echo [ERROR] The TypeScript build failed. No release was produced.
goto :failed

:go_failed
popd
echo.
echo [ERROR] go build failed. If the file is in use, close Chrome and retry.
goto :failed

:zip_failed
echo.
echo [ERROR] Creating the zip failed. ReleaseTemp\ was left for inspection.
goto :failed

:failed
popd
pause
exit /b 1

:done
popd
pause
exit /b 0
