@echo off
setlocal EnableExtensions

net session >nul 2>&1
if errorlevel 1 (
  echo Please run this script as Administrator.
  exit /b 1
)

sc.exe stop hbdh >nul 2>&1
sc.exe delete hbdh >nul 2>&1
timeout /t 2 /nobreak >nul 2>&1
rmdir /s /q "%ProgramFiles%\hbdh" >nul 2>&1

if /I "%~1"=="--purge" (
  rmdir /s /q "%ProgramData%\hbdh" >nul 2>&1
  echo HBDH removed including configuration and data.
) else (
  echo HBDH removed. Configuration and data kept in %ProgramData%\hbdh (use --purge to delete).
)
endlocal
