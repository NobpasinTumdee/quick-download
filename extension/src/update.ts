/**
 * Extension self-update. The host replaces the files in the install folder
 * (see backend/internal/updater); the extension notices and reloads itself
 * with chrome.runtime.reload(), once per version, when no UI is open.
 */

/** Dotted-number compare: is a newer than b? ("2.0.1" > "2.0.0"). */
export function isNewerVersion(a: string | undefined, b: string | undefined): boolean {
  const parts = (v: string | undefined): number[] =>
    (v ?? '').replace(/^v/, '').split(/[+-]/)[0].split('.').map((n) => Number.parseInt(n, 10) || 0);
  if (!a) return false;
  const x = parts(a);
  const y = parts(b);
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    const d = (x[i] ?? 0) - (y[i] ?? 0);
    if (d !== 0) return d > 0;
  }
  return false;
}

/**
 * Whether to reload into newer installed files.
 *   installed  - the version of the files in the install folder (hello);
 *   running    - chrome.runtime.getManifest().version;
 *   reloadedFor - the version we last reloaded for. Guards against a reload
 *                 loop when this copy is loaded from somewhere else (a dev
 *                 checkout): reloading would not change the running version.
 */
export function shouldReload(installed: string | undefined, running: string, reloadedFor: string | undefined): boolean {
  return !!installed && isNewerVersion(installed, running) && installed !== reloadedFor;
}

export const RELOADED_FOR_KEY = 'reloadedForVersion';
