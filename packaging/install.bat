@echo off
setlocal EnableExtensions

net session >nul 2>&1
if errorlevel 1 (
  echo Please run this script as Administrator.
  exit /b 1
)

set "SRC=%~dp0"
set "DEST=%ProgramFiles%\hbdh"
set "DATA=%ProgramData%\hbdh"

if not exist "%DEST%" mkdir "%DEST%"
if not exist "%DATA%" mkdir "%DATA%"

copy /Y "%SRC%hbdh.exe" "%DEST%\hbdh.exe" >nul
if errorlevel 1 (
  echo Failed to copy hbdh.exe.
  exit /b 1
)
if exist "%SRC%hbdh-sim.exe" copy /Y "%SRC%hbdh-sim.exe" "%DEST%\hbdh-sim.exe" >nul

sc.exe query hbdh >nul 2>&1
if not errorlevel 1 (
  sc.exe stop hbdh >nul 2>&1
  sc.exe delete hbdh >nul 2>&1
)

sc.exe create hbdh binPath= "\"%DEST%\hbdh.exe\" --home \"%DATA%\" --log-level info" start= auto DisplayName= "HBDH Modbus Gateway"
if errorlevel 1 (
  echo Failed to create the Windows service.
  exit /b 1
)
sc.exe description hbdh "HBDH Modbus gateway for cabinet temperature, humidity and smoke data." >nul 2>&1
sc.exe start hbdh >nul 2>&1

echo.
echo HBDH installed as a Windows service.
echo Admin UI: http://localhost:8600/
echo Default user: admin    Default password: dtct+123
echo Data directory: %DATA%
echo Please change the password after the first login.
endlocal
