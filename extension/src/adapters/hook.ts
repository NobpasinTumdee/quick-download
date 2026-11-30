/**
 * MAIN-world page hook, injected only on adapter hosts (see manifest
 * "world": "MAIN"). The build wraps this file in an IIFE and prepends
 * HOOK_RULES (a slice of adapters/*.json), so it has no imports or exports.
 *
 * It watches the page's own fetch/XHR responses and hands a COPY of the
 * text of the matching ones to the isolated content script via postMessage.
 * It never changes a request or a response, never reads cookies or storage,
 * and never forwards anything from a denied path (DMs, settings, login...).
 *
 * The content script extracts media and drops the text at once: no response
 * body is stored anywhere.
 */

interface HookRule {
  site: string;
  hosts: string[];
  denyPagePaths: string[];
  requestPatterns: string[];
  denyRequestPatterns: string[];
  friendlyNameDeny: string;
  markers: string[];
  maxBodyBytes: number;
}

declare const HOOK_RULES: HookRule[];

const QD_TAG = '__qd_adapter_v1';

const hookHost = location.hostname.toLowerCase();
const hookRule = HOOK_RULES.find((r) => r.hosts.some((h) => hookHost === h || hookHost.endsWith(`.${h}`)));

const compile = (list: string[]): RegExp[] =>
  list.flatMap((s) => {
    try {
      return [new RegExp(s)];
    } catch {
      return [];
    }
  });

if (hookRule && !(window as unknown as Record<string, unknown>)[QD_TAG]) {
  (window as unknown as Record<string, unknown>)[QD_TAG] = true;
  const rule = hookRule;
  const want = compile(rule.requestPatterns);
  const deny = compile(rule.denyRequestPatterns);
  const denyPage = compile(rule.denyPagePaths);
  const denyName = rule.friendlyNameDeny ? new RegExp(rule.friendlyNameDeny, 'i') : null;

  const pageAllowed = (): boolean => !denyPage.some((r) => r.test(location.pathname));

  /** Decide from the URL (and the GraphQL operation name, when it is visible). */
  const requestAllowed = (rawUrl: string, body: unknown): boolean => {
    let u: URL;
    try {
      u = new URL(rawUrl, location.href);
    } catch {
      return false;
    }
    if (!rule.hosts.some((h) => u.hostname === h || u.hostname.endsWith(`.${h}`))) return false;
    const p = u.pathname;
    if (!want.some((r) => r.test(p))) return false;
    if (deny.some((r) => r.test(p) || r.test(u.search))) return false;
    if (denyName) {
      const name =
        u.searchParams.get('fb_api_req_friendly_name') ??
        (typeof body === 'string' ? new URLSearchParams(body).get('fb_api_req_friendly_name') : null) ??
        (body instanceof URLSearchParams ? body.get('fb_api_req_friendly_name') : null);
      if (name && denyName.test(name)) return false;
    }
    return true;
  };

  const forward = (url: string, text: string): void => {
    if (!text || text.length > rule.maxBodyBytes) return;
    if (!rule.markers.some((m) => text.includes(m))) return;
    if (!pageAllowed()) return;
    let path = '';
    try {
      path = new URL(url, location.href).pathname;
    } catch {
      /* keep empty */
    }
    window.postMessage({ [QD_TAG]: 'body', site: rule.site, path, text }, location.origin);
  };

  // fetch
  const origFetch = window.fetch;
  window.fetch = function (this: unknown, ...args: Parameters<typeof fetch>): Promise<Response> {
    const p = origFetch.apply(this, args);
    try {
      const input = args[0];
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : (input as Request).url;
      const body = args[1]?.body;
      if (pageAllowed() && requestAllowed(url, body)) {
        p.then((res) => {
          if (!res.ok) return;
          res
            .clone()
            .text()
            .then((t) => forward(url, t))
            .catch(() => undefined);
        }).catch(() => undefined);
      }
    } catch {
      /* never break the page */
    }
    return p;
  } as typeof fetch;

  // XMLHttpRequest
  const XHR = XMLHttpRequest.prototype;
  const origOpen = XHR.open;
  const origSend = XHR.send;
  const urls = new WeakMap<XMLHttpRequest, string>();
  XHR.open = function (this: XMLHttpRequest, method: string, url: string | URL, ...rest: unknown[]) {
    urls.set(this, String(url));
    return (origOpen as (...a: unknown[]) => void).call(this, method, url, ...rest);
  } as typeof XHR.open;
  XHR.send = function (this: XMLHttpRequest, body?: Document | XMLHttpRequestBodyInit | null) {
    try {
      const url = urls.get(this);
      if (url && pageAllowed() && requestAllowed(url, body)) {
        this.addEventListener('load', () => {
          try {
            if (this.status < 200 || this.status >= 300) return;
            if (this.responseType !== '' && this.responseType !== 'text') return;
            forward(url, this.responseText);
          } catch {
            /* ignore */
          }
        });
      }
    } catch {
      /* never break the page */
    }
    return origSend.call(this, body);
  };
}
