# Releasing

## Keys (keep both backed up, never commit them)

| What | Where | Why it matters |
|---|---|---|
| minisign secret key | `%USERPROFILE%\.quickdownload-keys\minisign.key` (ID `739598E1FC8683C6`) | Signs `SHA256SUMS`. Installed hosts trust only this key; if it is lost, existing installs can't be updated without reinstalling. |
| minisign public key | `release/minisign.pub` and `backend/internal/updater/minisign.pub` | Committed. Must stay equal (a test checks). |
| extension key | `%USERPROFILE%\.quickdownload-keys\quick-download-extension.pem` | Its public half is the `"key"` in `manifest.json`, which fixes the extension ID `kkdneijeaicbncecdhfjolkodalniecl`. |

The secret key file is unencrypted; the folder is readable only by your account.
For GitHub Actions, store the **content** of `minisign.key` as the repository secret
`QD_MINISIGN_KEY`.

## Steps

1. Bump `"version"` in `extension/manifest.json` (the host version comes from it too).
2. Commit, then tag: `git tag v2.0.1`.
3. Push the tag. `release.yml` tests, builds, signs and creates a **draft** release.
4. Check the draft, then publish it. Installed hosts pick it up within a day, or with
   *Check now*.

Locally, the same thing:

```
node release/build.mjs --version 2.0.1
go build -o build/qd-sign.exe ./backend/cmd/qd-sign   (from backend/: -o ../build/qd-sign.exe ./cmd/qd-sign)
build\qd-sign.exe sign -s %USERPROFILE%\.quickdownload-keys\minisign.key -m build\out\SHA256SUMS -t "quick-download 2.0.1"
build\qd-sign.exe verify -p release\minisign.pub -m build\out\SHA256SUMS
```

The trusted comment **must** be `quick-download <version>`: hosts refuse a
`SHA256SUMS` signed for a different version.

## Rolling back

Settings → *Go back to the previous version*, or
`%LOCALAPPDATA%\QuickDownload\bin\qd-host.exe --rollback`, then restart the browser.
