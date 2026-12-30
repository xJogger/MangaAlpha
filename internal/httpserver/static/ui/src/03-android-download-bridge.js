// Same-origin Android WebView download bridge (downloadGet / downloadPost / 384 KiB chunked Blob).
// INVARIANT(§6.1, §6.4)

/** @param {MangaAlphaInternal} MA */
(function (MA) {
  'use strict';

  // 384 KiB raw slice (multiple of 3) encodes to exact 512 KiB Base64 without mid-stream padding.
  const BLOB_RAW_CHUNK_BYTES = 384 * 1024;
  const BASE64_CHAR_STEP = 0x8000;
  const ALLOWED_DOWNLOAD_POST_PATHS = new Set([
    '/admin/api/metadata/export-library-source',
    '/admin/api/metadata/mappings/export',
  ]);

  /** @returns {MangaAlphaAndroidBridge | null} */
  function getBridge() {
    return (typeof window !== 'undefined' && window && window.MangaAlphaAndroid) || null;
  }

  /** @returns {boolean} */
  function isAvailable() {
    const bridge = getBridge();
    return Boolean(bridge && typeof bridge.downloadGet === 'function');
  }

  /** @returns {boolean} */
  function hasBlobBridge() {
    const bridge = getBridge();
    return Boolean(
      bridge &&
      typeof bridge.beginBlobDownload === 'function' &&
      typeof bridge.appendBlobChunk === 'function' &&
      typeof bridge.finishBlobDownload === 'function'
    );
  }

  /**
   * Validates that rawUrl targets the current HTTP(S) origin and never allows
   * blob:, data:, javascript:, or cross-origin redirects into native downloads.
   * @param {any} rawUrl
   * @returns {string}
   */
  function normalizeSameOriginPathOrUrl(rawUrl) {
    const trimmed = String(rawUrl == null ? '' : rawUrl).trim();
    if (!trimmed || /^(?:blob|data|javascript|mailto|tel):/i.test(trimmed)) return '';
    if (typeof location === 'undefined' || !location || !location.origin) {
      return trimmed.startsWith('/') && !trimmed.startsWith('//') ? trimmed : '';
    }
    try {
      const base = location.href || `${location.origin}/`;
      const parsed = new URL(trimmed, base);
      if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return '';
      if (parsed.origin !== location.origin) return '';
      if (trimmed.startsWith('/') && !trimmed.startsWith('//')) return trimmed;
      return `${parsed.pathname}${parsed.search}`;
    } catch (_) {
      return '';
    }
  }

  /**
   * @param {string} pathOrUrl
   * @param {string} [fallbackFilename]
   * @returns {boolean}
   */
  function downloadGet(pathOrUrl, fallbackFilename) {
    const bridge = getBridge();
    if (!bridge || typeof bridge.downloadGet !== 'function') return false;
    const safeTarget = normalizeSameOriginPathOrUrl(pathOrUrl);
    if (!safeTarget) return false;
    try {
      return Boolean(bridge.downloadGet(safeTarget, String(fallbackFilename || '')));
    } catch (_) {
      return false;
    }
  }

  /**
   * @param {string} path
   * @param {any} payloadObj
   * @param {string} [fallbackFilename]
   * @param {string} [userId]
   * @returns {boolean}
   */
  function downloadPost(path, payloadObj, fallbackFilename, userId) {
    const bridge = getBridge();
    if (!bridge || typeof bridge.downloadPost !== 'function') return false;
    const safePath = normalizeSameOriginPathOrUrl(path);
    if (!safePath) return false;
    const pathname = safePath.split('?')[0].split('#')[0];
    if (!ALLOWED_DOWNLOAD_POST_PATHS.has(pathname)) return false;
    let jsonBody = '{}';
    try {
      jsonBody = typeof payloadObj === 'string'
        ? payloadObj
        : JSON.stringify(payloadObj == null ? {} : payloadObj);
    } catch (_) {
      return false;
    }
    const resolvedUid = String(
      userId ||
      (MA && MA.shelf && typeof MA.shelf.currentUserId === 'function' ? MA.shelf.currentUserId() : '') ||
      (MA && MA.state && MA.state.auth && MA.state.auth.userId) ||
      ''
    );
    try {
      return Boolean(bridge.downloadPost(safePath, jsonBody, String(fallbackFilename || ''), resolvedUid));
    } catch (_) {
      return false;
    }
  }

  /**
   * @param {Uint8Array} bytes
   * @returns {string}
   */
  function uint8ToBase64(bytes) {
    let binary = '';
    for (let i = 0; i < bytes.length; i += BASE64_CHAR_STEP) {
      const sub = bytes.subarray(i, Math.min(bytes.length, i + BASE64_CHAR_STEP));
      binary += String.fromCharCode.apply(null, /** @type {any} */ (sub));
    }
    return btoa(binary);
  }

  /**
   * @param {Blob} blob
   * @param {number} start
   * @param {number} end
   * @returns {Promise<Uint8Array>}
   */
  async function readBlobSliceBytes(blob, start, end) {
    const part = typeof blob.slice === 'function' ? blob.slice(start, end) : blob;
    if (part && typeof part.arrayBuffer === 'function') {
      return new Uint8Array(await part.arrayBuffer());
    }
    if (typeof FileReader === 'function') {
      return new Promise((resolve, reject) => {
        const reader = new FileReader();
        reader.onload = () => {
          const buf = /** @type {ArrayBuffer | null} */ (reader.result);
          resolve(new Uint8Array(buf || new ArrayBuffer(0)));
        };
        reader.onerror = () => reject(reader.error || new Error('FileReader failed'));
        reader.readAsArrayBuffer(part);
      });
    }
    throw new Error('Blob slice reader unavailable');
  }

  /**
   * @param {Blob | Uint8Array | string} content
   * @param {string} [mimeType]
   * @returns {{ kind: 'bytes', bytes: Uint8Array, size: number, type: string } | { kind: 'blob', blob: Blob, size: number, type: string } | null}
   */
  function normalizeBlobSource(content, mimeType) {
    const fallbackMime = String(mimeType || 'application/octet-stream');
    if (content instanceof Uint8Array) {
      return { kind: 'bytes', bytes: content, size: content.byteLength, type: fallbackMime };
    }
    if (typeof content === 'string') {
      if (typeof TextEncoder === 'function') {
        const bytes = new TextEncoder().encode(content);
        return { kind: 'bytes', bytes, size: bytes.byteLength, type: fallbackMime };
      }
      if (typeof Blob === 'function') {
        const b = new Blob([content], { type: fallbackMime });
        return { kind: 'blob', blob: b, size: Number(b.size) || 0, type: String(b.type || fallbackMime) };
      }
      return null;
    }
    if (content && typeof content === 'object' && typeof content.size === 'number') {
      const b = /** @type {Blob} */ (content);
      return {
        kind: 'blob',
        blob: b,
        size: Math.max(0, Number(b.size) || 0),
        type: String(mimeType || b.type || 'application/octet-stream'),
      };
    }
    return null;
  }

  /**
   * @param {MangaAlphaAndroidBridge | null} bridge
   * @param {string} token
   */
  function safeAbortBlob(bridge, token) {
    if (!token || !bridge || typeof bridge.abortBlobDownload !== 'function') return;
    try {
      bridge.abortBlobDownload(token);
    } catch (_) {}
  }

  /**
   * Streams a Blob/Uint8Array/string over the Android chunked Blob bridge.
   * Returns false immediately in non-Android browsers so callers keep URL.createObjectURL.
   * @param {Blob | Uint8Array | string} blobOrContent
   * @param {string} filename
   * @param {string} [mimeType]
   * @returns {Promise<boolean>}
   */
  async function downloadBlob(blobOrContent, filename, mimeType) {
    if (!hasBlobBridge()) return false;
    const bridge = getBridge();
    if (!bridge || !bridge.beginBlobDownload || !bridge.appendBlobChunk || !bridge.finishBlobDownload) {
      return false;
    }
    const src = normalizeBlobSource(blobOrContent, mimeType);
    if (!src) return false;

    let token = '';
    try {
      token = String(bridge.beginBlobDownload(String(filename || 'download.bin'), src.type) || '');
      if (!token) return false;
      for (let offset = 0; offset < src.size; offset += BLOB_RAW_CHUNK_BYTES) {
        const end = Math.min(src.size, offset + BLOB_RAW_CHUNK_BYTES);
        const bytes = src.kind === 'bytes'
          ? src.bytes.subarray(offset, end)
          : await readBlobSliceBytes(src.blob, offset, end);
        const b64 = uint8ToBase64(bytes);
        if (!bridge.appendBlobChunk(token, b64)) {
          safeAbortBlob(bridge, token);
          return false;
        }
      }
      if (!bridge.finishBlobDownload(token)) {
        safeAbortBlob(bridge, token);
        return false;
      }
      return true;
    } catch (_) {
      safeAbortBlob(bridge, token);
      return false;
    }
  }

  /** @param {Event} e */
  function onDocumentDownloadClick(e) {
    const me = /** @type {MouseEvent} */ (e);
    if (!me || me.defaultPrevented) return;
    if (me.metaKey || me.ctrlKey || me.shiftKey || me.altKey || (typeof me.button === 'number' && me.button !== 0)) return;
    if (!isAvailable()) return;
    const target = /** @type {any} */ (me.target);
    const anchor = target && typeof target.closest === 'function' ? target.closest('a') : null;
    if (!anchor) return;
    const hasAttr = typeof anchor.hasAttribute === 'function' && anchor.hasAttribute('download');
    const hasProp = typeof anchor.download === 'string' && anchor.download.length > 0;
    if (!hasAttr && !hasProp) return;
    const rawHref = (typeof anchor.getAttribute === 'function' ? anchor.getAttribute('href') : '') || anchor.href || '';
    const safeHref = normalizeSameOriginPathOrUrl(rawHref);
    if (!safeHref) return;
    const fallbackName = String(
      (typeof anchor.getAttribute === 'function' ? anchor.getAttribute('download') : '') ||
      anchor.download ||
      ''
    ).trim();
    if (downloadGet(safeHref, fallbackName)) {
      me.preventDefault();
    }
  }

  if (typeof document !== 'undefined' && document && typeof document.addEventListener === 'function') {
    document.addEventListener('click', onDocumentDownloadClick, false);
  }

  // <shard-exports>
  const androidDownload = Object.freeze({
    isAvailable,
    hasBlobBridge,
    downloadGet,
    downloadPost,
    downloadBlob,
  });
  if (MA && typeof MA === 'object') {
    MA.androidDownload = androidDownload;
  }
  // </shard-exports>
})(window.__MA_INTERNAL__);
