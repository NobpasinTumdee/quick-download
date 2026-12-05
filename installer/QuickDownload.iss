; Quick Download - per-user installer (no admin rights).
;
; Built by release/build.mjs, which stages everything into build\stage first:
;   bin\qd-host.exe            the Native Messaging host
;   extension\                 the unpacked extension (Load unpacked this folder)
;   tools\yt-dlp\              yt-dlp onedir (yt-dlp.exe + _internal\)
;   tools\ffmpeg\              LGPL ffmpeg + ffprobe (minimal static build)
;   licenses\                  every licence and notice
;   help\                      the Thai/English "load the extension" page
;
; Uninstalling removes everything Quick Download put on the computer except
; the files the user downloaded: the whole program/data folder (logs, journal,
; settings, staged updates, previous host, tools, Deno and the tool caches),
; the Native Messaging registrations and the uninstall entry. Partial
; downloads of unfinished jobs are deleted by "qd-host --uninstall-cleanup"
; (journal-named, approved folders only), and our setup logs in %TEMP%.
; Nothing else is created: no Start menu entries, scheduled tasks or services.
;
; ISCC /DTestIdentity builds the same installer under another name, folder,
; AppId and host name, so the install/uninstall cycle can be tested on a
; machine that has Quick Download installed without touching it.
; Installs to %LOCALAPPDATA%\QuickDownload, which is also where the host keeps
; its state (roots.json, jobs.jsonl, logs\, private\). Registers the host for
; Chrome, Edge and Brave under HKCU only.

#ifdef TestIdentity
  #define AppName "Quick Download (uninstall test)"
  #define HostName "com.quickdownload.uninstalltest"
  #define AppGuid "{{6E0B8F43-2C1D-4E47-9B7A-5A0D3C2F9E99}"
  #define AppFolder "QuickDownloadUninstallTest"
  #define OutputName "QuickDownload-UninstallTest"
#else
  #define AppName "Quick Download"
  #define HostName "com.quickdownload.host"
  #define AppGuid "{{6E0B8F43-2C1D-4E47-9B7A-5A0D3C2F9E11}"
  #define AppFolder "QuickDownload"
  #define OutputName "QuickDownload-Setup"
#endif
#define ExtensionId "kkdneijeaicbncecdhfjolkodalniecl"
#ifndef AppVersion
  #define AppVersion "2.2.0"
#endif
#ifndef StageDir
  #define StageDir "..\build\stage"
#endif
#ifndef OutDir
  #define OutDir "..\build\out"
#endif

[Setup]
AppId={#AppGuid}
AppName={#AppName}
AppVersion={#AppVersion}
AppVerName={#AppName} {#AppVersion}
AppPublisher=Quick Download contributors
AppPublisherURL=https://github.com/NobpasinTumdee/quick-download
DefaultDirName={localappdata}\{#AppFolder}
DisableDirPage=yes
DisableProgramGroupPage=yes
PrivilegesRequired=lowest
ArchitecturesAllowed=x64compatible
ArchitecturesInstallIn64BitMode=x64compatible
OutputDir={#OutDir}
OutputBaseFilename={#OutputName}-{#AppVersion}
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
english.RemoveExtension=Quick Download was removed from this computer, with its settings, history, logs and tools. The files you downloaded were kept.%n%nOne step is left: the browser keeps the extension and its data until you remove it yourself. Open chrome://extensions (or edge://extensions, brave://extensions) and click Remove on Quick Download.
thai.RemoveExtension=ถอนการติดตั้ง Quick Download ออกจากเครื่องแล้ว รวมถึงการตั้งค่า ประวัติ บันทึก และเครื่องมือทั้งหมด ไฟล์ที่คุณดาวน์โหลดไว้ยังอยู่ครบ%n%nเหลืออีกหนึ่งขั้นตอน: เบราว์เซอร์จะเก็บส่วนขยายและข้อมูลของมันไว้จนกว่าคุณจะลบเอง เปิด chrome://extensions (หรือ edge://extensions, brave://extensions) แล้วกด Remove ที่ Quick Download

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

{ Stops every program running from this installation's folder (qd-host and
  the yt-dlp/ffmpeg/Deno it started), and nothing else: another installation
  or another program with the same file name is left alone. }
procedure StopProgramsIn(const Dir: String);
var
  Code: Integer;
  Pattern: String;
begin
  { A prefix test, not -like: [ ] in a user name would be wildcards. Only
    bin\ and tools\: the uninstaller itself runs from the app folder. }
  Pattern := AddBackslash(Dir);
  StringChangeEx(Pattern, '''', '''''', True);
  Exec(ExpandConstant('{sys}\WindowsPowerShell\v1.0\powershell.exe'),
    '-NoProfile -NonInteractive -ExecutionPolicy Bypass -Command "Get-Process | Where-Object { $_.Path -and (' +
    '$_.Path.StartsWith(''' + Pattern + 'bin\'', [StringComparison]::OrdinalIgnoreCase) -or ' +
    '$_.Path.StartsWith(''' + Pattern + 'tools\'', [StringComparison]::OrdinalIgnoreCase)) } | Stop-Process -Force; ' +
    'Start-Sleep -Milliseconds 500"',
    '', SW_HIDE, ewWaitUntilTerminated, Code);
end;

{ A running host holds qd-host.exe open. It is started by the browser and
  exits when idle; stop it so the files can be replaced. Unfinished jobs are
  in the journal and can be resumed afterwards. }
function PrepareToInstall(var NeedsRestart: Boolean): String;
begin
  if DirExists(ExpandConstant('{app}')) then
    StopProgramsIn(ExpandConstant('{app}'));
  Result := '';
end;

procedure CurStepChanged(CurStep: TSetupStep);
begin
  if CurStep = ssPostInstall then
    WriteHostManifest();
end;

procedure DeleteHostKey(const Browser: String);
begin
  RegDeleteKeyIncludingSubkeys(HKCU, 'Software\' + Browser + '\NativeMessagingHosts\{#HostName}');
end;

{ Deletes everything in Dir but the uninstaller's own unins*.exe/.dat, which
  Inno Setup removes itself, with Dir, right after (as it expects to). }
procedure DeleteAllButUninstaller(const Dir: String);
var
  F: TFindRec;
  Path: String;
begin
  if FindFirst(AddBackslash(Dir) + '*', F) then
  try
    repeat
      if (F.Name = '.') or (F.Name = '..') then
        Continue;
      Path := AddBackslash(Dir) + F.Name;
      if F.Attributes and FILE_ATTRIBUTE_DIRECTORY <> 0 then
        DelTree(Path, True, True, True)
      else if not WildcardMatch(LowerCase(F.Name), 'unins*.exe') and
              not WildcardMatch(LowerCase(F.Name), 'unins*.dat') then
        DeleteFile(Path);
    until not FindNext(F);
  finally
    FindClose(F);
  end;
end;

{ SetupLogging leaves "Setup Log <date> #<n>.txt" in %TEMP% at each install.
  The name is the same for every Inno Setup installer: delete only the logs
  whose setup program was ours. }
procedure DeleteOurSetupLogs();
var
  F: TFindRec;
  Dir, Path: String;
  Lines: TArrayOfString;
  I: Integer;
begin
  Dir := AddBackslash(GetEnv('TEMP'));
  if FindFirst(Dir + 'Setup Log *.txt', F) then
  try
    repeat
      Path := Dir + F.Name;
      if LoadStringsFromFile(Path, Lines) then
        for I := 0 to GetArrayLength(Lines) - 1 do
        begin
          if Pos('Original Setup EXE:', Lines[I]) > 0 then
          begin
            if Pos('\{#OutputName}-', Lines[I]) > 0 then
              DeleteFile(Path);
            Break;
          end;
          if I > 20 then
            Break;
        end;
    until not FindNext(F);
  finally
    FindClose(F);
  end;
end;

procedure CurUninstallStepChanged(CurUninstallStep: TUninstallStep);
var
  App, Host: String;
  Code, I: Integer;
begin
  App := ExpandConstant('{app}');
  if CurUninstallStep = usUninstall then
  begin
    { Before any file goes: stop this installation's programs and delete the
      partial files of unfinished jobs (the host knows them from its journal).
      An older host without the option fails; then only stop the programs. }
    Host := App + '\bin\qd-host.exe';
    if not (FileExists(Host) and
            Exec(Host, '--uninstall-cleanup', App, SW_HIDE, ewWaitUntilTerminated, Code) and
            (Code = 0)) then
      StopProgramsIn(App);
  end;
  if CurUninstallStep = usPostUninstall then
  begin
    { Everything left in our own folder is ours: logs, journal, settings,
      approved folders list, staged updates, the previous host, tools, Deno
      and the tool caches. Downloads are never in it. }
    DeleteAllButUninstaller(App);
    DeleteHostKey('Google\Chrome');
    DeleteHostKey('Microsoft\Edge');
    DeleteHostKey('BraveSoftware\Brave-Browser');
    DeleteOurSetupLogs();
    if not UninstallSilent() then
      MsgBox(CustomMessage('RemoveExtension'), mbInformation, MB_OK);
  end;
  if CurUninstallStep = usDone then
  begin
    { Inno Setup removes the folder only if it created it; it may have existed
      before (a reinstall, or a host that ran first). It is empty now, but the
      uninstaller's first phase may still be releasing unins000.exe. RemoveDir
      only ever removes an empty folder. }
    for I := 1 to 20 do
    begin
      if not DirExists(App) or RemoveDir(App) then
        Break;
      Sleep(250);
    end;
  end;
end;
