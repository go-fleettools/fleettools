@echo off
rem osvm first-logon launcher, on the provisioning media next to the scripts it
rem starts (written there with CRLF line ends). Runs 50608423628 and 51979237833
rem went silent between "firstlogon pass" and the first line of the PowerShell
rem wrapper, one with no window at all, one with an empty PowerShell window. So
rem every step before PowerShell says on COM1 that it is done, the scripts run
rem from C:\ (excluded from Defender, unlike this media), and a watcher lists the
rem processes when the wrapper does not start. The wrapper deletes
rem C:\osvm-firstlogon.ps1 as its first action: while the file is there, the
rem wrapper has not started. COM1 takes one writer at a time: the watcher only
rem writes while the wrapper has not started.
if "%~1"=="watch" goto watch
>\\.\COM1 echo OSVM: firstlogon launcher found at %~f0
powercfg /change standby-timeout-ac 0
powercfg /change monitor-timeout-ac 0
>\\.\COM1 echo OSVM: firstlogon standby and display timeouts off
copy /y "%~dp0osvm-provision.ps1" C:\osvm-provision.ps1
if errorlevel 1 goto nocopy
copy /y "%~dp0osvm-firstlogon.ps1" C:\osvm-firstlogon.ps1
if errorlevel 1 goto nocopy
>\\.\COM1 echo OSVM: firstlogon scripts copied, launching PowerShell
start "" /b cmd.exe /c "%~f0" watch
powershell.exe -NoProfile -ExecutionPolicy Bypass -WindowStyle Normal -File C:\osvm-firstlogon.ps1
set rc=%errorlevel%
if exist C:\osvm-firstlogon.ps1 goto nostart
>\\.\COM1 echo OSVM: firstlogon PowerShell ended with code %rc%
exit /b 0

:nocopy
>\\.\COM1 echo OSVM: FAILED: the first-logon scripts could not be copied from %~dp0 to C:\
exit /b 1

:nostart
>\\.\COM1 echo OSVM: FAILED: PowerShell ended with code %rc% without running the first-logon wrapper
exit /b 1

:watch
call :waitstart 18
call :processes 3
call :waitstart 42
call :processes 10
rem no FAILED here: an emulated guest (--no-kvm) can be this slow and healthy;
rem the host ends the build when the console then stays silent
if exist C:\osvm-firstlogon.ps1 (>\\.\COM1 echo OSVM: firstlogon wrapper still not started, end of the process lists)
exit

rem waits %1 times 10 s and ends the watcher as soon as the wrapper has started
:waitstart
for /l %%i in (1,1,%1) do (
  if not exist C:\osvm-firstlogon.ps1 exit
  ping -n 11 127.0.0.1 >nul
)
if not exist C:\osvm-firstlogon.ps1 exit
exit /b 0

rem the CPU times of the two lists tell a busy process from a blocked one
:processes
if exist C:\osvm-firstlogon.ps1 (>\\.\COM1 echo OSVM: firstlogon wrapper not started after %1 minutes, processes follow)
for /f "delims=" %%l in ('tasklist /v /nh') do (
  if exist C:\osvm-firstlogon.ps1 (>\\.\COM1 echo OSVM: process at %1 min: %%l)
)
exit /b 0
