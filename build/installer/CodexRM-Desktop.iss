#ifndef DesktopDir
  #error Specify DesktopDir using package-desktop-setup.ps1.
#endif
#ifndef AppVersion
  #error Specify AppVersion using package-desktop-setup.ps1.
#endif
#define RunKey "Software\Microsoft\Windows\CurrentVersion\Run"
#define InstallationsKey "Software\CodexRM.Desktop.Installations"
#ifndef AppIdOverride
  #define AppIdOverride "CodexRM.Desktop"
  #define InstallSuffix ""
  #define PrimaryDesktop
#else
  ; The override is also a file name component and a Run value name.
  #define LowerId LowerCase(AppIdOverride)
  #if Len(LowerId) < 1 || Len(LowerId) > 80 || LowerId == "codexrm" || LowerId == "codexrm.agent" || LowerId == "codexrm.desktop" || Copy(LowerId, Len(LowerId)) == "."
    #error Specify a unique Desktop AppIdOverride (1-80 characters).
  #endif
  #define IdIndex
  #sub ValidateIdCharacter
    #if Pos(Copy(AppIdOverride, IdIndex, 1), "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == 0
      #error AppIdOverride may contain only ASCII letters, digits, dots, hyphens and underscores.
    #endif
  #endsub
  #for {IdIndex = 1; IdIndex <= Len(LowerId); IdIndex++} ValidateIdCharacter
  #define InstallSuffix " (" + AppIdOverride + ")"
#endif
#define UninstallKey "Software\Microsoft\Windows\CurrentVersion\Uninstall\" + AppIdOverride + "_is1"
#ifndef StartMenuName
  #define StartMenuName "CodexRM"
#endif
#ifndef DesktopName
  #define DesktopName "CodexRM Desktop"
#endif

[Setup]
AppId={#AppIdOverride}
AppName=CodexRM Desktop{#InstallSuffix}
AppPublisher=CodexRM
AppVersion={#AppVersion}
DefaultDirName={localappdata}\CodexRM Desktop{#InstallSuffix}
DisableDirPage=no
DisableProgramGroupPage=yes
DefaultGroupName=CodexRM Desktop{#InstallSuffix}
PrivilegesRequired=lowest
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
MinVersion=10.0
SetupMutex=CodexRM.Desktop.Setup.{#LowerCase(AppIdOverride)}
SetupIconFile=..\..\internal\tray\icon.ico
UninstallDisplayIcon={app}\bin\CodexRM.exe
UninstallFilesDir={app}\.desktop-uninstall
; Do not replay legacy uninstall entries targeting the Agent's shared .state.
UninstallLogMode=overwrite
VersionInfoVersion={#AppVersion}
VersionInfoProductName=CodexRM Desktop
VersionInfoDescription=CodexRM Desktop Setup
OutputBaseFilename=CodexRM-Desktop-Setup
Compression=lzma2/ultra64
SolidCompression=yes
WizardStyle=modern dynamic
CloseApplications=yes
RestartApplications=no

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"
Name: "chinesesimplified"; MessagesFile: "compiler:Languages\ChineseSimplified.isl"

[Tasks]
Name: "desktopicon"; Description: "{cm:CreateDesktopIcon}"; Flags: unchecked
Name: "autostart"; Description: "{cm:AutoStartDesktop}"; Flags: unchecked

[CustomMessages]
AutoStartDesktop=Start CodexRM Desktop in the notification area when I sign in
LaunchDesktop=Launch CodexRM Desktop
MissingRuntime=Microsoft Edge WebView2 Runtime was not detected. Install the runtime before launching CodexRM Desktop.%nhttps://developer.microsoft.com/microsoft-edge/webview2/
AgentConflict=This directory already contains CodexRM Agent. Choose a different directory for CodexRM Desktop.
DesktopConflict=This directory or app ID is already in use by another installation.
CloseDesktop=Please quit CodexRM Desktop and try again.
chinesesimplified.AutoStartDesktop=登录 Windows 时将 CodexRM Desktop 启动到系统托盘
chinesesimplified.LaunchDesktop=启动 CodexRM Desktop
chinesesimplified.MissingRuntime=未检测到 Microsoft Edge WebView2 运行时。请在启动 CodexRM Desktop 前安装运行时。%nhttps://developer.microsoft.com/microsoft-edge/webview2/
chinesesimplified.AgentConflict=该目录已安装 CodexRM Agent。请为 CodexRM Desktop 选择其他目录。
chinesesimplified.DesktopConflict=该目录或应用标识已由其他安装占用。
chinesesimplified.CloseDesktop=请先退出 CodexRM Desktop，然后重试。

[InstallDelete]
Type: filesandordirs; Name: "{app}\bin\webview"

[Files]
Source: "{#DesktopDir}\CodexRM.exe"; DestDir: "{app}\bin"; Flags: ignoreversion
Source: "{#DesktopDir}\codexrm-agent.exe"; DestDir: "{app}\bin"; Flags: ignoreversion
Source: "{#DesktopDir}\WebView2Loader.dll"; DestDir: "{app}\bin"; Flags: ignoreversion
Source: "{#DesktopDir}\webview\*"; DestDir: "{app}\bin\webview"; Flags: ignoreversion recursesubdirs createallsubdirs

[Icons]
Name: "{userprograms}\{#StartMenuName}{#InstallSuffix}"; Filename: "{app}\bin\CodexRM.exe"; WorkingDir: "{app}"
Name: "{userdesktop}\{#DesktopName}{#InstallSuffix}"; Filename: "{app}\bin\CodexRM.exe"; WorkingDir: "{app}"; Tasks: desktopicon

[Registry]
; Direct launches, shortcuts and Run all resolve the same installation identity.
Root: HKCU; Subkey: "{#InstallationsKey}"; ValueType: string; ValueName: "{app}\bin"; ValueData: "{#AppIdOverride}"; Flags: uninsdeletevalue uninsdeletekeyifempty
Root: HKCU; Subkey: "{#RunKey}"; ValueType: string; ValueName: "{#AppIdOverride}"; ValueData: """{app}\bin\CodexRM.exe"" --hidden-start"; Flags: uninsdeletevalue; Tasks: autostart
Root: HKCU; Subkey: "{#RunKey}"; ValueName: "{#AppIdOverride}"; Flags: deletevalue; Tasks: not autostart
#ifdef PrimaryDesktop
; codexrm:// is a single per-user association. Secondary installs never claim it.
Root: HKCU; Subkey: "Software\Classes\codexrm"; ValueType: string; ValueName: ""; ValueData: "URL:CodexRM Protocol"; Flags: uninsdeletevalue uninsdeletekeyifempty
Root: HKCU; Subkey: "Software\Classes\codexrm"; ValueType: string; ValueName: "URL Protocol"; ValueData: ""; Flags: uninsdeletevalue uninsdeletekeyifempty
Root: HKCU; Subkey: "Software\Classes\codexrm\DefaultIcon"; ValueType: string; ValueName: ""; ValueData: "{app}\bin\CodexRM.exe,0"; Flags: uninsdeletevalue uninsdeletekeyifempty
Root: HKCU; Subkey: "Software\Classes\codexrm\shell"; Flags: uninsdeletekeyifempty
Root: HKCU; Subkey: "Software\Classes\codexrm\shell\open"; Flags: uninsdeletekeyifempty
Root: HKCU; Subkey: "Software\Classes\codexrm\shell\open\command"; ValueType: string; ValueName: ""; ValueData: """{app}\bin\CodexRM.exe"" ""%1"""; Flags: uninsdeletevalue uninsdeletekeyifempty
#endif

[InstallDelete]
Type: files; Name: "{userdesktop}\{#DesktopName}{#InstallSuffix}.lnk"; Tasks: not desktopicon; Check: IsDesktopUpgrade

[Run]
Filename: "{app}\bin\CodexRM.exe"; WorkingDir: "{app}"; Description: "{cm:LaunchDesktop}"; Flags: postinstall nowait skipifsilent

[Code]
const
  RuntimeKey = 'Software\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}';
  ShutdownHost = $8003;  { WM_APP + 3 in desktop/winhost/main.cpp }

function HasRuntime(Root: Integer): Boolean;
var
  Version: String;
begin
  Result := RegQueryStringValue(Root, RuntimeKey, 'pv', Version) and
    (Trim(Version) <> '') and (Trim(Version) <> '0.0.0.0');
end;

function InitializeSetup: Boolean;
begin
  Result := True;
  if not (HasRuntime(HKLM32) or HasRuntime(HKCU)) then begin
    Log('Warning: Microsoft Edge WebView2 Runtime not detected.');
    if not WizardSilent then
      MsgBox(CustomMessage('MissingRuntime'), mbInformation, MB_OK);
  end;
end;

function HasAgentConflict(const Directory: String): Boolean;
var
  Bin: String;
begin
  Bin := AddBackslash(Directory) + 'bin\';
  Result := FileExists(AddBackslash(Directory) + '.state\installation.json') or
    (FileExists(Bin + 'codexrm-agent.exe') and not FileExists(Bin + 'CodexRM.exe'));
end;

function IsDesktopUpgrade: Boolean;
var
  Location: String;
begin
  Result := RegQueryStringValue(HKCU, '{#UninstallKey}', 'InstallLocation', Location) and
    (CompareText(AddBackslash(Location), ExpandConstant('{app}\')) = 0);
end;

function HasDesktopConflict: Boolean;
var
  Owner: String;
begin
  Result := RegQueryStringValue(HKCU, '{#InstallationsKey}', ExpandConstant('{app}\bin'), Owner) and
            (CompareText(Owner, '{#AppIdOverride}') <> 0);
  if Result or IsDesktopUpgrade then Exit;
  { Never overwrite a different app's registration or delete its Run value
    when autostart is unchecked. A second directory needs its own AppId. }
  Result := RegKeyExists(HKCU, '{#UninstallKey}') or RegValueExists(HKCU, '{#RunKey}', '{#AppIdOverride}') or
            FileExists(ExpandConstant('{app}\bin\CodexRM.exe')) or
            DirExists(ExpandConstant('{app}\.desktop-uninstall'));
end;

function GetWindowThreadProcessId(Wnd: HWND; var ProcessId: Cardinal): Cardinal;
  external 'GetWindowThreadProcessId@user32.dll stdcall';
function OpenProcess(Access: Cardinal; Inherit: Boolean; Id: Cardinal): THandle;
  external 'OpenProcess@kernel32.dll stdcall';
function QueryFullProcessImageName(Process: THandle; Flags: Cardinal; Name: String; var Size: Cardinal): Boolean;
  external 'QueryFullProcessImageNameW@kernel32.dll stdcall';
function WaitForSingleObject(Process: THandle; Timeout: Cardinal): Cardinal;
  external 'WaitForSingleObject@kernel32.dll stdcall';
function CloseHandle(Handle: THandle): Boolean;
  external 'CloseHandle@kernel32.dll stdcall';
function FindWindowEx(Parent, After: HWND; ClassName: String; WindowName: NativeInt): HWND;
  external 'FindWindowExW@user32.dll stdcall';

function StopDesktop: Boolean;
var
  Wnd, PrevWnd: HWND;
  Id, Size: Cardinal;
  I, Count: Integer;
  Process: THandle;
  Name: String;
  Handles: array[0..15] of THandle;
begin
  Result := True;
  PrevWnd := 0;
  Count := 0;
  while Count < 16 do begin
    Wnd := FindWindowEx(0, PrevWnd, 'CodexRM.Desktop.Window', 0);
    if Wnd = 0 then Break;
    PrevWnd := Wnd;
    GetWindowThreadProcessId(Wnd, Id);
    if Id = 0 then Continue;
    Process := OpenProcess($101000, False, Id); { SYNCHRONIZE | PROCESS_QUERY_LIMITED_INFORMATION }
    if Process = 0 then Continue;
    Size := 32768;
    SetLength(Name, Size);
    if not QueryFullProcessImageName(Process, 0, Name, Size) then begin
      CloseHandle(Process);
      Continue;
    end;
    SetLength(Name, Size);
    if CompareText(Name, ExpandConstant('{app}\bin\CodexRM.exe')) <> 0 then begin
      CloseHandle(Process);
      Continue;
    end;
    PostMessage(Wnd, ShutdownHost, 0, 0);
    Handles[Count] := Process;
    Count := Count + 1;
  end;
  for I := 0 to Count - 1 do begin
    if WaitForSingleObject(Handles[I], 8000) <> 0 then
      Result := False;
    CloseHandle(Handles[I]);
  end;
end;

function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  if HasAgentConflict(ExpandConstant('{app}')) then
    Result := CustomMessage('AgentConflict')
  else if HasDesktopConflict then
    Result := CustomMessage('DesktopConflict')
  else if not StopDesktop then
    Result := CustomMessage('CloseDesktop')
  else
    Result := '';
end;

function InitializeUninstall: Boolean;
begin
  Result := StopDesktop;
  if not Result then
    SuppressibleMsgBox(CustomMessage('CloseDesktop'), mbError, MB_OK, IDOK);
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  { [Files] records individual files, including nested webview assets.
    RemoveDir succeeds only for empty directories. Client data is never owned. }
  if CurUninstallStep = usPostUninstall then begin
    RemoveDir(ExpandConstant('{app}\bin\webview'));
    RemoveDir(ExpandConstant('{app}\bin'));
    RemoveDir(ExpandConstant('{app}\.desktop-uninstall'));
    RemoveDir(ExpandConstant('{app}'));
  end;
end;
