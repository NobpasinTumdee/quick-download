/**
 * Isolated-world half of the site adapters, injected only on adapter hosts.
 * The build prepends BRIDGE_RULES (like HOOK_RULES in hook.js); no imports or exports.
 *
 *   - Relays the bodies the MAIN-world hook posts (same window, same origin,
 *     tagged) to the service worker, which extracts media and drops the text.
 *   - Reads the page's embedded JSON (the <script type="application/json">
 *     blocks these sites render the first screen from), once per document
 *     and again whenever the service worker asks.
 *
 * Nothing is stored here.
 */

interface BridgeRule {
  site: string;
  hosts: string[];
  denyPagePaths: string[];
  embeddedSelectors: string[];
  embeddedMarkers: string[];
  maxBodyBytes: number;
}

declare const BRIDGE_RULES: BridgeRule[];

const BRIDGE_TAG = '__qd_adapter_v1';
const bridgeHost = location.hostname.toLowerCase();
const bridgeRule = BRIDGE_RULES.find((r) => r.hosts.some((h) => bridgeHost === h || bridgeHost.endsWith(`.${h}`)));

if (bridgeRule && window === window.top) {
  const rule = bridgeRule;
  const denyPage = rule.denyPagePaths.flatMap((s) => {
    try {
      return [new RegExp(s)];
    } catch {
      return [];
    }
  });
  const pageAllowed = (): boolean => !denyPage.some((r) => r.test(location.pathname));

  let alive = true;
  const send = (path: string, text: string): void => {
    if (!alive || !text || text.length > rule.maxBodyBytes || !pageAllowed()) return;
    try {
      chrome.runtime.sendMessage({ kind: 'adapterBody', site: rule.site, path, text }).catch(() => undefined);
    } catch {
      // The extension was reloaded: this script is orphaned.
      alive = false;
    }
  };

  window.addEventListener('message', (event: MessageEvent) => {
    if (event.source !== window || event.origin !== location.origin) return;
    const data = event.data as Record<string, unknown> | null;
    if (!data || data[BRIDGE_TAG] !== 'body' || data.site !== rule.site) return;
    if (typeof data.text !== 'string') return;
    send(typeof data.path === 'string' ? data.path : '', data.text);
  });

  // Embedded JSON: the same block is not sent twice for one document.
  const sent = new Set<string>();
  const readEmbedded = (): number => {
    if (!pageAllowed()) return 0;
    let n = 0;
    for (const sel of rule.embeddedSelectors) {
      document.querySelectorAll<HTMLScriptElement>(sel).forEach((el) => {
        const text = el.textContent ?? '';
        if (!rule.embeddedMarkers.some((m) => text.includes(m))) return;
        const key = `${text.length}:${text.slice(0, 64)}:${text.slice(-64)}`;
        if (sent.has(key)) return;
        sent.add(key);
        send(`embedded:${location.pathname}`, text);
        n++;
      });
    }
    return n;
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', () => readEmbedded(), { once: true });
  } else {
    readEmbedded();
  }
  // Late hydration blocks.
  window.addEventListener('load', () => setTimeout(readEmbedded, 1500), { once: true });

  chrome.runtime.onMessage.addListener((message: { kind?: string }, _sender, sendResponse) => {
    if (message?.kind !== 'adapterRescan') return false;
    sendResponse({ ok: true, sent: readEmbedded() });
    return false;
  });
}
