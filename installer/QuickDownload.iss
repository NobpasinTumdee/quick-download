; Quick Download - per-user installer (no admin rights).
;
; Built by release/build.mjs, which stages everything into build\stage first:
;   bin\qd-host.exe            the Native Messaging host
;   extension\                 the unpacked extension (Load unpacked this folder)
;   tools\yt-dlp\              yt-dlp onedir (yt-dlp.exe + _internal\)
;   tools\ffmpeg\              LGPL ffmpeg + ffprobe (shared DLLs)
;   licenses\                  every licence and notice
;   help\                      the Thai/English "load the extension" page
;
; Installs to %LOCALAPPDATA%\QuickDownload, which is also where the host keeps
; its state (roots.json, jobs.jsonl, logs\, private\). Registers the host for
; Chrome, Edge and Brave under HKCU only.

#define AppName "Quick Download"
#define HostName "com.quickdownload.host"
#define ExtensionId "kkdneijeaicbncecdhfjolkodalniecl"
#ifndef AppVersion
  #define AppVersion "2.1.1"
#endif
#ifndef StageDir
  #define StageDir "..\build\stage"
#endif
#ifndef OutDir
  #define OutDir "..\build\out"
#endif

[Setup]
AppId={{6E0B8F43-2C1D-4E47-9B7A-5A0D3C2F9E11}
AppName={#AppName}
AppVersion={#AppVersion}
AppVerName={#AppName} {#AppVersion}
AppPublisher=Quick Download contributors
AppPublisherURL=https://github.com/NobpasinTumdee/quick-download
DefaultDirName={localappdata}\QuickDownload
DisableDirPage=yes
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
OutputDir={#OutDir}
OutputBaseFilename=QuickDownload-Setup-{#AppVersion}
Compression=lzma2/ultra64
LZMAUseSeparateProcess=yes
LZMANumFastBytes=273
SolidCompression=yes
WizardStyle=modern
UninstallDisplayName={#AppName}
SetupIconFile=QuickDownload.ico
UninstallDisplayIcon={app}\QuickDownload.ico
CloseApplications=no
ShowLanguageDialog=auto
SetupLogging=yes

[Languages]
Name: "english"; MessagesFile: "compiler:Default.isl"
Name: "thai"; MessagesFile: "compiler:Languages\Thai.isl"

[CustomMessages]
english.OpenGuide=Open the guide: how to load the extension in your browser
thai.OpenGuide=เปิดคู่มือ: วิธีโหลดส่วนขยายในเบราว์เซอร์
english.RemoveData=Also remove your Quick Download history, approved folders and logs?%n%nFiles you downloaded are never removed.
thai.RemoveData=ลบประวัติการดาวน์โหลด โฟลเดอร์ที่อนุมัติ และบันทึกของ Quick Download ด้วยหรือไม่?%n%nไฟล์ที่คุณดาวน์โหลดไว้จะไม่ถูกลบ
english.RemoveExtension=Quick Download was removed. Also remove the extension from your browser: open chrome://extensions (or edge://extensions, brave://extensions) and click Remove on Quick Download.
thai.RemoveExtension=ถอนการติดตั้ง Quick Download แล้ว กรุณาลบส่วนขยายออกจากเบราว์เซอร์ด้วย: เปิด chrome://extensions (หรือ edge://extensions, brave://extensions) แล้วกด Remove ที่ Quick Download

[Files]
Source: "{#StageDir}\bin\*"; DestDir: "{app}\bin"; Flags: ignoreversion recursesubdirs createallsubdirs
Source: "{#StageDir}\tools\*"; DestDir: "{app}\tools"; Flags: ignoreversion recursesubdirs createallsubdirs
Source: "{#StageDir}\licenses\*"; DestDir: "{app}\licenses"; Flags: ignoreversion recursesubdirs createallsubdirs
Source: "{#StageDir}\help\*"; DestDir: "{app}\help"; Flags: ignoreversion recursesubdirs createallsubdirs
Source: "{#StageDir}\tools.lock.json"; DestDir: "{app}"; Flags: ignoreversion
Source: "{#StageDir}\VERSION"; DestDir: "{app}"; Flags: ignoreversion
Source: "QuickDownload.ico"; DestDir: "{app}"; Flags: ignoreversion

[InstallDelete]
; The extension folder is replaced as a whole, so a file removed in this
; version does not linger from the last one.
Type: filesandordirs; Name: "{app}\extension"
Type: filesandordirs; Name: "{app}\tools\yt-dlp\_internal"

[Files]
Source: "{#StageDir}\extension\*"; DestDir: "{app}\extension"; Flags: ignoreversion recursesubdirs createallsubdirs

[Registry]
Root: HKCU; Subkey: "Software\Google\Chrome\NativeMessagingHosts\{#HostName}"; ValueType: string; ValueName: ""; ValueData: "{app}\{#HostName}.json"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\Microsoft\Edge\NativeMessagingHosts\{#HostName}"; ValueType: string; ValueName: ""; ValueData: "{app}\{#HostName}.json"; Flags: uninsdeletekey
Root: HKCU; Subkey: "Software\BraveSoftware\Brave-Browser\NativeMessagingHosts\{#HostName}"; ValueType: string; ValueName: ""; ValueData: "{app}\{#HostName}.json"; Flags: uninsdeletekey

[Run]
Filename: "{app}\help\index.html"; Description: "{cm:OpenGuide}"; Flags: postinstall shellexec nowait skipifsilent

[UninstallRun]
Filename: "{sys}\taskkill.exe"; Parameters: "/F /T /IM qd-host.exe"; Flags: runhidden; RunOnceId: "StopHost"

[UninstallDelete]
; Everything the host created that is not user data.
Type: filesandordirs; Name: "{app}\private"
Type: filesandordirs; Name: "{app}\updates"
Type: filesandordirs; Name: "{app}\tools"
; Self-updates replace these folders and keep the previous host beside the new one.
Type: filesandordirs; Name: "{app}\extension"
Type: files; Name: "{app}\bin\qd-host.old.exe"
Type: files; Name: "{app}\bin\qd-host.exe.failed"
Type: files; Name: "{app}\host.lock"
Type: files; Name: "{app}\{#HostName}.json"

[Code]
function JsonEscape(const S: String): String;
begin
  Result := S;
  StringChangeEx(Result, '\', '\\', True);
  StringChangeEx(Result, '"', '\"', True);
end;

{ The host manifest needs the absolute path of qd-host.exe, known only now. }
procedure WriteHostManifest();
var
  Json: String;
begin
  Json :=
    '{' + #13#10 +
    '  "name": "{#HostName}",' + #13#10 +
    '  "description": "Quick Download engine",' + #13#10 +
    '  "path": "' + JsonEscape(ExpandConstant('{app}\bin\qd-host.exe')) + '",' + #13#10 +
    '  "type": "stdio",' + #13#10 +
    '  "allowed_origins": ["chrome-extension://{#ExtensionId}/"]' + #13#10 +
    '}' + #13#10;
  SaveStringToFile(ExpandConstant('{app}\{#HostName}.json'), Json, False);
end;

{ A running host holds qd-host.exe open. It is started by the browser and
  exits when idle; stop it so the files can be replaced. Unfinished jobs are
  in the journal and can be resumed afterwards. }
function PrepareToInstall(var NeedsRestart: Boolean): String;
var
  Code: Integer;
begin
  Exec(ExpandConstant('{sys}\taskkill.exe'), '/F /T /IM qd-host.exe', '', SW_HIDE, ewWaitUntilTerminated, Code);
  Result := '';
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
    WriteHostManifest();
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  App: String;
begin
  if CurUninstallStep = usPostUninstall then
  begin
    App := ExpandConstant('{app}');
    if not UninstallSilent() then
    begin
      if MsgBox(CustomMessage('RemoveData'), mbConfirmation, MB_YESNO or MB_DEFBUTTON2) = IDYES then
        DelTree(App, True, True, True);
      MsgBox(CustomMessage('RemoveExtension'), mbInformation, MB_OK);
    end;
  end;
end;
