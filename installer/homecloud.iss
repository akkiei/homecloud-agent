; HomeCloud per-user installer. Built in CI:
;   iscc /DAppVersion=1.2.3 installer\homecloud.iss
; Expects dist\HomeCloud.exe and bin\cloudflared.exe, bin\ffmpeg.exe.

#ifndef AppVersion
  #define AppVersion "0.0.0"
#endif

[Setup]
AppId={{30EA9D17-EC38-43C6-B1A1-B77B3B6416DC}
AppName=HomeCloud
AppVersion={#AppVersion}
AppPublisher=akkiei
DefaultDirName={localappdata}\Programs\HomeCloud
DefaultGroupName=HomeCloud
DisableProgramGroupPage=yes
; Per-user install: no admin rights, no UAC prompt.
PrivilegesRequired=lowest
OutputDir=..\dist
OutputBaseFilename=HomeCloud-Setup-{#AppVersion}
SetupIconFile=..\winres\icon.ico
UninstallDisplayIcon={app}\HomeCloud.exe
Compression=lzma2
SolidCompression=yes
WizardStyle=modern
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
; Matches desktop.MutexName, so setup and uninstall ask to close a running agent.
AppMutex=HomeCloudAgent
CloseApplications=yes

[Tasks]
Name: "desktopicon"; Description: "Create a desktop shortcut"; GroupDescription: "Shortcuts:"
Name: "autostart"; Description: "Start HomeCloud when I sign in"; GroupDescription: "Startup:"

[Files]
Source: "..\dist\HomeCloud.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\bin\cloudflared.exe"; DestDir: "{app}\bin"; Flags: ignoreversion
Source: "..\bin\ffmpeg.exe"; DestDir: "{app}\bin"; Flags: ignoreversion
Source: "..\bin\FFMPEG-LICENSE.txt"; DestDir: "{app}\bin"; Flags: ignoreversion skipifsourcedoesntexist

[Icons]
Name: "{group}\HomeCloud"; Filename: "{app}\HomeCloud.exe"
Name: "{group}\Uninstall HomeCloud"; Filename: "{uninstallexe}"
Name: "{userdesktop}\HomeCloud"; Filename: "{app}\HomeCloud.exe"; Tasks: desktopicon

[Registry]
; Same value the tray's "Start with Windows" toggles (desktop.AppName).
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueType: string; ValueName: "HomeCloud"; ValueData: """{app}\HomeCloud.exe"""; Tasks: autostart; Flags: uninsdeletevalue
Root: HKCU; Subkey: "Software\Microsoft\Windows\CurrentVersion\Run"; ValueName: "HomeCloud"; Flags: uninsdeletevalue dontcreatekey

[Run]
Filename: "{app}\HomeCloud.exe"; Description: "Start HomeCloud now"; Flags: nowait postinstall

[UninstallDelete]
Type: filesandordirs; Name: "{app}\bin"

[Code]
// Shared files are never touched. Settings and keys are kept unless the
// user asks to remove them, so reinstalling keeps the laptop paired.
procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
begin
  if CurUninstallStep = usPostUninstall then
  begin
    if MsgBox('Also remove HomeCloud settings and keys?' + #13#10 +
              'Your shared folders and files are not affected.',
              mbConfirmation, MB_YESNO or MB_DEFBUTTON2) = IDYES then
    begin
      DelTree(ExpandConstant('{userappdata}\HomeCloud'), True, True, True);
      DelTree(ExpandConstant('{localappdata}\HomeCloud'), True, True, True);
    end;
  end;
end;
