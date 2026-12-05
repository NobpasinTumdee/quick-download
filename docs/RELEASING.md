# Releasing

## Keys (keep both backed up, never commit them)

| What | Where | Why it matters |
|---|---|---|
| minisign secret key | `%USERPROFILE%\.quickdownload-keys\minisign.key` (ID `739598E1FC8683C6`) | Signs `SHA256SUMS`. Installed hosts trust only this key; if it is lost, existing installs can't be updated without reinstalling. |
| minisign public key | `release/minisign.pub` and `backend/internal/updater/minisign.pub` | Committed. Must stay equal (a test checks). |
| extension key | `%USERPROFILE%\.quickdownload-keys\quick-download-extension.pem` | Its public half is the `"key"` in `manifest.json`, which fixes the extension ID `kkdneijeaicbncecdhfjolkodalniecl`. |

The secret key file is unencrypted; the folder is readable only by your account.
**Signing is local only: the key never goes to GitHub** (no repository secret).

## Why the signature matters

Installed hosts look only at the **latest published** release. They download
`SHA256SUMS` and `SHA256SUMS.minisig`, check the signature against the built-in
public key, require the trusted comment to be exactly `quick-download <version>`
(so an old signature cannot be replayed onto a new version), and then check each
file's SHA-256. A release without `SHA256SUMS.minisig` (such as the CI draft) is
never installed.

## Steps (local build, local signing: the normal way)

1. Bump the version in `extension/manifest.json`, `extension/package.json`
   (+ `package-lock.json`), `installer/QuickDownload.iss` (`AppVersion`) and
   `backend/internal/config/config.go`. Commit.
2. Run the tests (`go vet ./... && go test ./...` with `GOARCH=amd64`, `npm test`,
   `node --test "release/*.test.mjs"`).
3. Build and sign:

   ```
   set GOARCH=amd64
   node release\build.mjs --version <version>
   cd backend && go build -o ..\build\qd-sign.exe .\cmd\qd-sign && cd ..
   build\qd-sign.exe sign -s %USERPROFILE%\.quickdownload-keys\minisign.key -m build\out\SHA256SUMS -t "quick-download <version>"
   build\qd-sign.exe verify -p release\minisign.pub -m build\out\SHA256SUMS
   ```

4. Secret scan the full history and the release files (CI runs the same scan on
   every push, job `secrets`):

   ```
   gitleaks git --config .gitleaks.toml --redact --log-opts="--all" .
   gitleaks dir --config .gitleaks.toml --redact build\out
   ```

   No `.pem`, `minisign.key`, `cookies.txt`, `host.log` or token may appear; the
   keys stay in `%USERPROFILE%\.quickdownload-keys` (readable only by your Windows
   user) and nothing in the repository, CI, logs or releases refers to their
   contents.
5. Push the branch, then the tag (`git tag -a v<version> -m "Quick Download <version>"`,
   `git push origin v<version>`), and **right away** publish with the local files:

   ```
   gh release create v<version> --verify-tag --latest --title "Quick Download <version>" --notes-file notes.md ^
     build\out\QuickDownload-Setup-<version>.exe build\out\qd-host-<version>.exe build\out\extension-<version>.zip ^
     build\out\SHA256SUMS build\out\SHA256SUMS.minisig
   ```

   The tag also starts `release.yml`; it needs several minutes to test and build,
   finds the release already there, and leaves it alone (a notice, not a failure).
6. Download the assets back and verify:

   ```
   gh release download v<version> -D %TEMP%\verify
   build\qd-sign.exe verify -p release\minisign.pub -m %TEMP%\verify\SHA256SUMS
   (then compare each file's SHA-256 with SHA256SUMS)
   ```

## Alternative: sign a CI build

If the tag is pushed without publishing, `release.yml` creates a **draft** with
unsigned artifacts built on GitHub. To release that build:

1. `gh release download v<version> -D %TEMP%\ci` and check every file against its
   `SHA256SUMS` (`certutil -hashfile <file> SHA256`).
2. Sign that `SHA256SUMS` locally with the trusted comment `quick-download <version>`
   (step 3 above, with `-m %TEMP%\ci\SHA256SUMS`).
3. `gh release upload v<version> %TEMP%\ci\SHA256SUMS.minisig`, then publish the draft
   (`gh release edit v<version> --draft=false --latest`).

A dry run without a tag: Actions → release → *Run workflow* builds the current
commit and keeps the unsigned artifacts on the run for 14 days.

## Rolling back

Settings → *Go back to the previous version*, or
`%LOCALAPPDATA%\QuickDownload\bin\qd-host.exe --rollback`, then restart the browser.
