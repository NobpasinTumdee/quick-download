/**
 * Detected view: the hover preview and the lightbox (DOM side of preview.ts).
 *
 * Video: only a direct MP4/WebM plays (see playableVideo). Hover playback is
 * muted, starts only on hover (preload="none"), and stops and releases the
 * file when the pointer leaves; there is one hover <video>, so at most one
 * plays, and opening the lightbox stops it. Everything else shows its poster
 * with a ▶ badge.
 */

import {
  LightboxNav,
  fitBox,
  isMotion,
  lightboxKey,
  loadWithFallback,
  placeNear,
  playableVideo,
  previewSources,
} from './preview.js';
import type { MediaItem } from './types.js';

export const HOVER_DELAY_MS = 300;

type Translate = (key: string, ...subs: (string | number)[]) => string;

function hostOf(url: string | undefined): string {
  try {
    const u = new URL(url ?? '');
    return /^https?:$/.test(u.protocol) ? u.hostname : '';
  } catch {
    return '';
  }
}

/** Stops a <video> and lets go of the file (and its connection). */
function release(video: HTMLVideoElement): void {
  video.pause();
  video.removeAttribute('src');
  video.removeAttribute('poster');
  video.load();
  video.hidden = true;
}

// -------------------------------------------------------------- hover preview

export interface HoverPreview {
  attach(el: HTMLElement, item: MediaItem): void;
  hide(): void;
  suspend(on: boolean): void;
}

export function createHoverPreview(root: HTMLElement, deps: { clock: (s?: number) => string }): HoverPreview {
  const img = root.querySelector('img') as HTMLImageElement;
  const video = root.querySelector('video') as HTMLVideoElement;
  const play = root.querySelector('[data-play]') as HTMLElement;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let item: MediaItem | undefined;
  let x = 0;
  let y = 0;
  let natural: { w: number; h: number } | undefined;
  let cancelLoad = (): void => undefined;
  let generation = 0;
  let suspended = false;

  function layout(): void {
    if (!item) return;
    const vw = document.documentElement.clientWidth || innerWidth;
    const vh = innerHeight;
    const box = fitBox(natural?.w ?? item.width, natural?.h ?? item.height, Math.min(vw - 16, 560), Math.min(vh - 16, 560));
    root.style.width = `${box.width}px`;
    root.style.height = `${box.height}px`;
    const at = placeNear(x, y, box.width, box.height, vw, vh);
    root.style.left = `${at.left}px`;
    root.style.top = `${at.top}px`;
  }

  function show(target: MediaItem): void {
    const gen = ++generation;
    item = target;
    natural = undefined;
    const plays = playableVideo(target);
    const sources = previewSources(target);
    if (!plays && !sources.length) return; // nothing bigger to show
    play.hidden = !isMotion(target) || plays;
    play.textContent = `▶ ${deps.clock(target.duration)}`.trim();
    img.hidden = false;
    cancelLoad = loadWithFallback(img, sources, (src) => {
      if (gen !== generation) return;
      if (src && img.naturalWidth && !natural) {
        natural = { w: img.naturalWidth, h: img.naturalHeight };
        layout();
      }
      // No picture and no video: nothing to show.
      if (!src && !plays) hide();
    });
    if (plays) {
      video.muted = true;
      video.loop = true;
      video.addEventListener(
        'playing',
        () => {
          if (gen !== generation) return;
          natural = { w: video.videoWidth || natural?.w || 0, h: video.videoHeight || natural?.h || 0 };
          video.hidden = false;
          img.hidden = true;
          layout();
        },
        { once: true },
      );
      video.addEventListener(
        'error',
        () => {
          if (gen !== generation) return;
          release(video);
          img.hidden = false;
          play.hidden = false; // could not play here: poster + ▶
          if (!img.getAttribute('src')) hide();
        },
        { once: true },
      );
      video.src = target.url;
      void video.play().catch(() => undefined);
    }
    root.hidden = false;
    layout();
  }

  function hide(): void {
    clearTimeout(timer);
    timer = undefined;
    generation += 1;
    cancelLoad();
    cancelLoad = () => undefined;
    item = undefined;
    root.hidden = true;
    release(video);
    img.removeAttribute('src');
  }

  return {
    attach(el, target) {
      el.addEventListener('pointerenter', (e) => {
        if (e.pointerType !== 'mouse' || suspended) return;
        x = e.clientX;
        y = e.clientY;
        clearTimeout(timer);
        timer = setTimeout(() => show(target), HOVER_DELAY_MS);
      });
      el.addEventListener('pointermove', (e) => {
        x = e.clientX;
        y = e.clientY;
        if (item === target && !root.hidden) layout();
      });
      el.addEventListener('pointerleave', hide);
      el.addEventListener('pointerdown', hide);
    },
    hide,
    suspend(on) {
      suspended = on;
      if (on) hide();
    },
  };
}

// ------------------------------------------------------------------- lightbox

export interface LightboxDeps {
  t: Translate;
  bytes: (n: number) => string;
  clock: (s?: number) => string;
  download: (item: MediaItem) => Promise<{ ok: boolean; error?: string }>;
  openPage: (url: string) => void;
  onToggle?: (open: boolean) => void;
}

export interface Lightbox {
  open(list: readonly MediaItem[], id: string): void;
  close(): void;
  readonly isOpen: boolean;
}

export function createLightbox(dialog: HTMLDialogElement, deps: LightboxDeps): Lightbox {
  const q = <T extends HTMLElement>(sel: string): T => dialog.querySelector(sel) as T;
  const img = q<HTMLImageElement>('[data-lb-img]');
  const video = q<HTMLVideoElement>('[data-lb-video]');
  const fallback = q<HTMLElement>('[data-lb-fallback]');
  const play = q<HTMLElement>('[data-lb-play]');
  const name = q<HTMLElement>('[data-lb-name]');
  const meta = q<HTMLElement>('[data-lb-meta]');
  const note = q<HTMLElement>('[data-lb-note]');
  const counter = q<HTMLElement>('[data-lb-count]');
  const prev = q<HTMLButtonElement>('[data-lb-prev]');
  const next = q<HTMLButtonElement>('[data-lb-next]');
  const openBtn = q<HTMLButtonElement>('[data-lb-open]');
  const dlBtn = q<HTMLButtonElement>('[data-lb-download]');
  const nav = new LightboxNav<MediaItem>();
  let cancelLoad = (): void => undefined;
  let generation = 0;
  let natural: { w: number; h: number } | undefined;

  function setNote(key: string | undefined): void {
    note.hidden = !key;
    note.textContent = key ? deps.t(key) : '';
  }

  function paintMeta(item: MediaItem): void {
    const w = natural?.w ?? item.width;
    const h = natural?.h ?? item.height;
    const parts = [w && h ? `${w}×${h}` : '', deps.bytes(item.size), deps.clock(item.duration), hostOf(item.pageUrl) || hostOf(item.url)];
    meta.textContent = parts.filter(Boolean).join(' · ');
  }

  function stop(): void {
    generation += 1;
    cancelLoad();
    cancelLoad = () => undefined;
    release(video);
    img.removeAttribute('src');
  }

  function showPicture(item: MediaItem, gen: number, motionNote: string | undefined): void {
    img.hidden = false;
    fallback.hidden = true;
    play.hidden = !isMotion(item);
    play.textContent = `▶ ${deps.clock(item.duration)}`.trim();
    setNote(motionNote);
    cancelLoad = loadWithFallback(img, previewSources(item), (src) => {
      if (gen !== generation) return;
      if (src) {
        // Only the file itself tells its size; a thumbnail or poster does not.
        if (src === item.url && img.naturalWidth) natural = { w: img.naturalWidth, h: img.naturalHeight };
        paintMeta(item);
        return;
      }
      img.hidden = true;
      play.hidden = true;
      fallback.hidden = false;
      setNote('previewUnavailable');
    });
  }

  function render(): void {
    const item = nav.current;
    if (!item) return;
    stop();
    const gen = generation;
    natural = undefined;
    name.textContent = item.filename;
    name.title = item.url;
    counter.textContent = nav.count > 1 ? deps.t('lbCount', nav.index + 1, nav.count) : '';
    prev.hidden = next.hidden = nav.count <= 1;
    fallback.textContent = item.kind === 'image' ? '🖼️' : item.kind === 'audio' ? '🎵' : '🎬';
    paintMeta(item);

    if (playableVideo(item)) {
      img.hidden = true;
      fallback.hidden = true;
      play.hidden = true;
      setNote(undefined);
      const poster = previewSources(item)[0];
      if (poster) video.poster = poster;
      video.muted = false;
      video.loop = false;
      video.hidden = false;
      video.addEventListener(
        'loadedmetadata',
        () => {
          if (gen !== generation) return;
          natural = { w: video.videoWidth, h: video.videoHeight };
          paintMeta(item);
        },
        { once: true },
      );
      video.addEventListener(
        'error',
        () => {
          if (gen !== generation) return;
          release(video);
          showPicture(item, gen, 'lbCannotPlay');
        },
        { once: true },
      );
      video.src = item.url;
    } else {
      showPicture(item, gen, isMotion(item) ? 'lbNoPlayback' : undefined);
    }

    const page = hostOf(item.pageUrl) ? item.pageUrl : '';
    openBtn.hidden = !page;
    openBtn.onclick = page ? () => deps.openPage(page) : null;

    dlBtn.disabled = !!item.drm;
    dlBtn.textContent = item.drm ? deps.t('btnDrm') : deps.t('download');
    dlBtn.title = item.drm ? deps.t('errDrm') : '';
    dlBtn.onclick = async () => {
      dlBtn.disabled = true;
      dlBtn.textContent = '…';
      const res = await deps.download(item);
      if (nav.current !== item) return;
      dlBtn.textContent = res.ok ? deps.t('btnQueued') : deps.t('btnFailed');
      dlBtn.title = res.ok ? '' : (res.error ?? '');
      dlBtn.disabled = res.ok;
    };
  }

  function step(delta: number): void {
    if (nav.count <= 1) return;
    nav.step(delta);
    render();
  }

  function close(): void {
    if (dialog.open) dialog.close();
  }

  prev.addEventListener('click', () => step(-1));
  next.addEventListener('click', () => step(1));
  q<HTMLButtonElement>('[data-lb-close]').addEventListener('click', close);
  // A click on the dialog itself (not its frame) is a click outside.
  dialog.addEventListener('click', (e) => {
    if (e.target === dialog) close();
  });
  dialog.addEventListener('keydown', (e) => {
    const cmd = lightboxKey(e.key);
    if (cmd === 'close') return; // the dialog's own cancel handles Esc
    // Arrow keys on a focused video seek it; elsewhere they move.
    if (!cmd || (e.target as HTMLElement)?.tagName === 'VIDEO') return;
    e.preventDefault();
    step(cmd === 'prev' ? -1 : 1);
  });
  dialog.addEventListener('close', () => {
    stop();
    nav.close();
    deps.onToggle?.(false);
  });

  return {
    open(list, id) {
      if (!nav.open(list, id)) return;
      deps.onToggle?.(true);
      render();
      if (!dialog.open) dialog.showModal();
      q<HTMLButtonElement>('[data-lb-close]').focus();
    },
    close,
    get isOpen() {
      return dialog.open;
    },
  };
}
