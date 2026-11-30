/**
 * English and Thai UI strings.
 *
 * The strings live in _locales/<lang>/messages.json, the format chrome.i18n
 * reads, so the manifest and "auto" mode use the browser's own machinery.
 * chrome.i18n cannot be told to use another language at runtime, though, and
 * Settings has a manual switch - so for an explicit choice the same JSON is
 * fetched and looked up here.
 */

import type { LanguagePreference } from './types.js';

export type Lang = 'en' | 'th';
export const LANGUAGES: readonly Lang[] = ['en', 'th'];

type Table = Record<string, { message: string }>;

let table: Table | null = null;
let fallback: Table | null = null;
let active: Lang = 'en';

/** Which language a preference means, given the browser's UI language. */
export function resolveLang(preference: LanguagePreference | undefined, browserLang: string): Lang {
  if (preference === 'en' || preference === 'th') return preference;
  return browserLang.toLowerCase().startsWith('th') ? 'th' : 'en';
}

/** Replaces $1..$9 with the given values, as chrome.i18n does. */
export function format(message: string, subs: readonly (string | number)[] = []): string {
  return message.replace(/\$(\d)/g, (_whole, n: string) => {
    const value = subs[Number(n) - 1];
    return value === undefined ? '' : String(value);
  });
}

function browserLanguage(): string {
  try {
    return chrome.i18n.getUILanguage();
  } catch {
    return 'en';
  }
}

async function load(lang: Lang): Promise<Table | null> {
  try {
    const res = await fetch(chrome.runtime.getURL(`_locales/${lang}/messages.json`));
    return (await res.json()) as Table;
  } catch {
    return null;
  }
}

/**
 * Loads the strings for a preference. Always loads English as well, so a key
 * missing from the Thai file shows English rather than nothing.
 */
export async function initI18n(preference: LanguagePreference | undefined): Promise<Lang> {
  active = resolveLang(preference, browserLanguage());
  fallback ??= await load('en');
  table = active === 'en' ? fallback : await load(active);
  if (typeof document !== 'undefined') document.documentElement.lang = active;
  return active;
}

export function currentLang(): Lang {
  return active;
}

/** The message for key, with $1.. replaced. Never empty: falls back to the key. */
export function t(key: string, ...subs: (string | number)[]): string {
  const message = table?.[key]?.message ?? fallback?.[key]?.message;
  if (message !== undefined) return format(message, subs);
  try {
    const native = chrome.i18n.getMessage(key, subs.map(String));
    if (native) return native;
  } catch {
    /* not in an extension context */
  }
  return key;
}

/**
 * Translates a document: data-i18n sets the text, data-i18n-title,
 * data-i18n-placeholder and data-i18n-aria set those attributes.
 */
export function applyI18n(root: ParentNode = document): void {
  root.querySelectorAll<HTMLElement>('[data-i18n]').forEach((el) => {
    el.textContent = t(el.dataset.i18n!);
  });
  root.querySelectorAll<HTMLElement>('[data-i18n-title]').forEach((el) => {
    el.title = t(el.dataset.i18nTitle!);
  });
  root.querySelectorAll<HTMLInputElement>('[data-i18n-placeholder]').forEach((el) => {
    el.placeholder = t(el.dataset.i18nPlaceholder!);
  });
  root.querySelectorAll<HTMLElement>('[data-i18n-aria]').forEach((el) => {
    el.setAttribute('aria-label', t(el.dataset.i18nAria!));
  });
}
