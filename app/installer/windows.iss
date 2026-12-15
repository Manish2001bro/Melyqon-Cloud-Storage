; Builds Melyqon-Cloud-Storage.exe (the installer). Input dirs are passed by CI.
#define AppName "Melyqon Cloud Storage"
#define AppExe  "cloudstorage.exe"
#ifndef AppVersion
  #define AppVersion "1.0.0"
#endif

[Setup]
AppId={{B7C0A2E1-4D0F-4E57-9B6B-4E6D1B2F7A11}
AppName={#AppName}
AppVersion={#AppVersion}
AppPublisher=Melyqon
DefaultDirName={autopf}\{#AppName}
DefaultGroupName={#AppName}
OutputDir=..\..\dist
OutputBaseFilename=Melyqon-Cloud-Storage
SetupIconFile=..\windows\runner\resources\app_icon.ico
UninstallDisplayIcon={app}\{#AppExe}
Compression=lzma2/max
SolidCompression=yes
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
PrivilegesRequired=admin
WizardStyle=modern

[Files]
Source: "..\build\windows\x64\runner\Release\*"; DestDir: "{app}"; Flags: recursesubdirs ignoreversion
Source: "..\..\dist\melyqon-core.exe"; DestDir: "{app}"; Flags: ignoreversion
Source: "..\..\dist\winfsp.msi"; DestDir: "{tmp}"; Flags: deleteafterinstall; Check: NeedsWinFsp

[Icons]
Name: "{group}\{#AppName}"; Filename: "{app}\{#AppExe}"
Name: "{autodesktop}\{#AppName}"; Filename: "{app}\{#AppExe}"

[Run]
; WinFsp provides the virtual-drive driver (the same one rclone uses).
Filename: "msiexec.exe"; Parameters: "/i ""{tmp}\winfsp.msi"" /qn /norestart INSTALLLEVEL=1000"; \
  StatusMsg: "Installing virtual drive support..."; Flags: waituntilterminated; Check: NeedsWinFsp
Filename: "{app}\{#AppExe}"; Description: "Launch {#AppName}"; Flags: nowait postinstall skipifsilent

[Code]
function NeedsWinFsp: Boolean;
begin
  Result := not RegKeyExists(HKLM, 'SOFTWARE\WOW6432Node\WinFsp') and not RegKeyExists(HKLM, 'SOFTWARE\WinFsp');
end;
