'use strict';

// Performance budget, priority-queue concurrency, cancel/supersede, LRU caches, Worker OOM/circuit breaker, and prewarm TTL.

const assert = require('node:assert/strict');
const fs = require('node:fs');
const moduleApi = require('node:module');
const path = require('node:path');
const test = require('node:test');
const {
  wasmPromise,
  servicePromise,
  stickerPromise,
  readWasmBytes,
  readMabmBytes,
  getWasm,
  getWasmWithModel,
  wasmDetectBubbles,
  installMockHardwareGlobals,
  createImage,
  fillRect,
  bubbleImage,
} = require('./helpers/bubble-detector-test-harness.cjs');

const REPO_ROOT = path.resolve(__dirname, '..');

test('very long strips stay bounded to 64 bands that cover the full height', async () => {
  const { planBubbleBands } = await servicePromise;
  const bands = planBubbleBands(480, 120000);
  assert.ok(bands.length <= 64, `expected <= 64 bands, got ${bands.length}`);
  const last = bands[bands.length - 1];
  assert.ok(last.sy + last.sh >= 120000, `last band ends at ${last.sy + last.sh}`);
});

test('concurrent multi-image detectForImage serializes via priority queue and never falls back on cancel/supersede', async () => {
  const wasm = await getWasm();
  const {
    cancelBubbleDetection,
    clearBubbleDetectionCache,
    detectForImage,
    getCachedBubbles,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;

  const originalDocument = globalThis.document;
  const restoreHardware = installMockHardwareGlobals();

  const sample = bubbleImage();
  const readCounts = new Map();
  let currentDrawnImg = null;
  const postedTasks = [];
  let workerCreatedCount = 0;
  let workerTerminatedCount = 0;
  let activeWorkerInstance = null;

  class MockWorker {
    constructor() {
      workerCreatedCount += 1;
      this.onmessage = null;
      this.onerror = null;
      this.terminated = false;
      activeWorkerInstance = this;
    }
    postMessage(message) {
      assert.equal(this.terminated, false, 'must not post to a terminated worker');
      if (message && (message.type === 'initWasm' || message.type === 'initModel' || message.type === 'releaseArena')) {
        return;
      }
      const entry = {
        worker: this,
        message,
        img: message.rgbaBuffer ? currentDrawnImg : null,
        resolve: (bubbles) => {
          if (this.terminated) return;
          this.onmessage?.({ data: { id: message.id, bubbles } });
        },
        fail: (errMsg) => {
          if (this.terminated) return;
          this.onerror?.({ message: errMsg });
        },
      };
      postedTasks.push(entry);
    }
    terminate() {
      this.terminated = true;
      workerTerminatedCount += 1;
    }
  }

  globalThis.Worker = MockWorker;
  setMainThreadWasmForTests(wasm);
  resetBubbleSessionCircuitBreakerForTests();
  globalThis.document = {
    createElement(tag) {
      assert.equal(tag, 'canvas');
      return {
        width: 0,
        height: 0,
        getContext() {
          return {
            fillStyle: '',
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            fillRect() {},
            drawImage(img) {
              currentDrawnImg = img;
            },
            getImageData(_x, _y, w, h) {
              readCounts.set(currentDrawnImg, (readCounts.get(currentDrawnImg) ?? 0) + 1);
              // Return a fresh copy of the synthetic bubble page so if main-thread
              // fallback ever ran it would detect a real bubble (and bump readCounts).
              const data = new Uint8ClampedArray(w * h * 4);
              if (w === sample.width && h === sample.height) {
                data.set(sample.rgba);
              }
              return { data };
            },
          };
        },
      };
    },
  };

  function makeImg(label) {
    return {
      label,
      complete: true,
      naturalWidth: sample.width,
      naturalHeight: sample.height,
      src: `blob:${label}`,
      currentSrc: `blob:${label}`,
      getAttribute: (attr) => (attr === 'src' ? `blob:${label}` : null),
      dataset: { readerPageSrc: `/pages/${label}` },
    };
  }

  function makeBubble(x) {
    return { rect: { x, y: 20, w: 80, h: 60 }, kind: 'white', score: 0.9, textDensity: 0.1 };
  }

  try {
    clearBubbleDetectionCache();

    // 1. Multi-image concurrent low-priority scans must NOT cancel each other or fall back.
    const img1 = makeImg('p1');
    const img2 = makeImg('p2');
    const img3 = makeImg('p3');

    const p1 = detectForImage(img1, { priority: 'low', longSide: 1000 });
    const p2 = detectForImage(img2, { priority: 'low', longSide: 1000 });
    const p3 = detectForImage(img3, { priority: 'high', longSide: 1000 });

    // Serial queue: only img1 is active in the worker; img2 (low) and img3 (high) are queued.
    assert.equal(postedTasks.length, 1);
    assert.equal(workerTerminatedCount, 0);

    // Finish img1 -> high-priority img3 must jump ahead of queued low-priority img2.
    postedTasks[0].resolve([makeBubble(10)]);
    assert.equal(postedTasks.length, 2);
    // Distinguish by cache-free ordering: resolve task 2 with marker x=30, task 3 with x=20.
    postedTasks[1].resolve([makeBubble(30)]);
    assert.equal(postedTasks.length, 3);
    postedTasks[2].resolve([makeBubble(20)]);

    const [r1, r2, r3] = await Promise.all([p1, p2, p3]);
    assert.equal(r1.length, 1);
    assert.equal(r1[0].rect.x, 10);
    assert.equal(r3.length, 1);
    assert.equal(r3[0].rect.x, 30, 'high priority task must preempt queued low priority tasks');
    assert.equal(r2.length, 1);
    assert.equal(r2[0].rect.x, 20);
    assert.equal(workerTerminatedCount, 0, 'concurrent scans across different images must not terminate worker');
    assert.equal(readCounts.get(img1), 1, 'img1 must not fall back to main thread');
    assert.equal(readCounts.get(img2), 1, 'img2 must not fall back to main thread');
    assert.equal(readCounts.get(img3), 1, 'img3 must not fall back to main thread');

    // 2a. Same-image + same-token consecutive calls reuse the exact in-flight detection with zero worker restarts.
    const imgHover = makeImg('hover-reuse');
    const postedBeforeHover = postedTasks.length;
    const terminatedBeforeHover = workerTerminatedCount;
    const hoverP1 = detectForImage(imgHover, { priority: 'low', longSide: 1000 });
    const hoverP2 = detectForImage(imgHover, { priority: 'low', longSide: 1000 });
    const hoverP3 = detectForImage(imgHover, { priority: 'high', longSide: 1000 });
    assert.equal(hoverP2, hoverP1, 'consecutive same-token hover calls must reuse the same in-flight promise');
    assert.equal(hoverP3, hoverP1, 'upgrading active same-token call to high must reuse in-flight promise without killing worker');
    assert.equal(postedTasks.length, postedBeforeHover + 1, 'same-token calls must only post a single worker task');
    assert.equal(workerTerminatedCount, terminatedBeforeHover, 'same-token calls must never terminate the active worker');
    assert.equal(readCounts.get(imgHover), 1, 'same-token calls must only read image pixels once');
    postedTasks[postedTasks.length - 1].resolve([makeBubble(55)]);
    const [hoverR1, hoverR2, hoverR3] = await Promise.all([hoverP1, hoverP2, hoverP3]);
    assert.equal(hoverR1.length, 1);
    assert.equal(hoverR1[0].rect.x, 55);
    assert.deepEqual(hoverR2, hoverR1);
    assert.deepEqual(hoverR3, hoverR1);

    // 2b. Queued low-priority same-token task promoted to high in-place jumps ahead of other queued low tasks without killing worker.
    const imgBusy = makeImg('promote-busy');
    const imgWaitLow = makeImg('promote-wait-low');
    const imgPromote = makeImg('promote-target');
    const terminatedBeforePromote = workerTerminatedCount;
    const busyP = detectForImage(imgBusy, { priority: 'low', longSide: 1000 });
    const waitLowP = detectForImage(imgWaitLow, { priority: 'low', longSide: 1000 });
    const promoteLowP = detectForImage(imgPromote, { priority: 'low', longSide: 1000 });
    const promoteHighP = detectForImage(imgPromote, { priority: 'high', longSide: 1000 });
    assert.equal(promoteHighP, promoteLowP, 'queued same-token promotion must reuse the same in-flight promise');
    assert.equal(workerTerminatedCount, terminatedBeforePromote, 'in-place priority promotion must not terminate worker');
    assert.equal(readCounts.get(imgPromote), 1, 'in-place priority promotion must not re-read pixels');

    const promoteBase = postedTasks.length - 1;
    postedTasks[promoteBase].resolve([makeBubble(11)]);
    assert.equal(postedTasks.length, promoteBase + 2);
    postedTasks[promoteBase + 1].resolve([makeBubble(99)]);
    assert.equal(postedTasks.length, promoteBase + 3);
    postedTasks[promoteBase + 2].resolve([makeBubble(22)]);
    const [busyR, waitLowR, promoteR] = await Promise.all([busyP, waitLowP, promoteHighP]);
    assert.equal(busyR[0].rect.x, 11);
    assert.equal(promoteR[0].rect.x, 99, 'promoted same-token task must jump ahead of queued low-priority tasks');
    assert.equal(waitLowR[0].rect.x, 22);
    assert.equal(workerTerminatedCount, terminatedBeforePromote, 'no worker termination during in-place promotion');

    // 2c. Changing src/token on the same image supersedes the stale call silently with zero main-thread fallback.
    const imgSame = makeImg('same');
    const stalePromise = detectForImage(imgSame, { priority: 'low', longSide: 1000 });
    const terminatedBeforeTokenChange = workerTerminatedCount;
    imgSame.src = 'blob:same-filtered';
    imgSame.currentSrc = 'blob:same-filtered';
    imgSame.getAttribute = (attr) => (attr === 'src' ? 'blob:same-filtered' : null);
    const freshPromise = detectForImage(imgSame, { priority: 'high', longSide: 1000 });
    const staleResult = await stalePromise;
    assert.deepEqual(staleResult, [], 'superseded call after token change must return [] silently');
    assert.ok(workerTerminatedCount > terminatedBeforeTokenChange, 'changing src/token must preempt the stale active worker');
    assert.equal(readCounts.get(imgSame), 2, 'superseded call must NOT re-read pixels for main-thread fallback');
    postedTasks[postedTasks.length - 1].resolve([makeBubble(77)]);
    const freshResult = await freshPromise;
    assert.equal(freshResult.length, 1);
    assert.equal(freshResult[0].rect.x, 77);

    // 3. cancelBubbleDetection cancels active + queued tasks silently with zero main-thread fallback.
    const imgActive = makeImg('cancel-active');
    const imgQueued = makeImg('cancel-queued');
    const cancelP1 = detectForImage(imgActive, { priority: 'low', longSide: 1000 });
    const cancelP2 = detectForImage(imgQueued, { priority: 'low', longSide: 1000 });
    const terminatedBefore = workerTerminatedCount;
    cancelBubbleDetection();

    const [cancelled1, cancelled2] = await Promise.all([cancelP1, cancelP2]);
    assert.deepEqual(cancelled1, [], 'cancelled active task must return []');
    assert.deepEqual(cancelled2, [], 'cancelled queued task must return []');
    assert.ok(workerTerminatedCount > terminatedBefore, 'cancelBubbleDetection must terminate worker');
    assert.equal(readCounts.get(imgActive), 1, 'cancelled active task must NOT fall back to main thread');
    assert.equal(readCounts.get(imgQueued), 1, 'cancelled queued task must NOT fall back to main thread');
    assert.equal(getCachedBubbles(imgActive), null, 'cancelled detection must not poison cache');
    assert.equal(getCachedBubbles(imgQueued), null, 'cancelled queued detection must not poison cache');

    // 4. AbortSignal cancels silently without main-thread fallback; aborting one waiter of a shared in-flight scan does not kill the remaining waiter.
    const imgAbort = makeImg('abort-signal');
    const controller = new AbortController();
    const abortPromise = detectForImage(imgAbort, { priority: 'low', longSide: 1000, signal: controller.signal });
    controller.abort();
    const abortedResult = await abortPromise;
    assert.deepEqual(abortedResult, []);
    assert.equal(readCounts.get(imgAbort), 1, 'aborted task must NOT fall back to main thread');

    const imgSharedAbort = makeImg('shared-abort-signal');
    const sharedCtrl = new AbortController();
    const terminatedBeforeSharedAbort = workerTerminatedCount;
    const sharedP1 = detectForImage(imgSharedAbort, { priority: 'low', longSide: 1000, signal: sharedCtrl.signal });
    const sharedP2 = detectForImage(imgSharedAbort, { priority: 'low', longSide: 1000 });
    sharedCtrl.abort();
    assert.deepEqual(await sharedP1, [], 'aborted waiter must resolve []');
    assert.equal(workerTerminatedCount, terminatedBeforeSharedAbort, 'aborting one waiter must not terminate worker while another waiter remains');
    postedTasks[postedTasks.length - 1].resolve([makeBubble(66)]);
    const sharedR2 = await sharedP2;
    assert.equal(sharedR2.length, 1);
    assert.equal(sharedR2[0].rect.x, 66);

    // 5. Genuine worker crash STILL falls back to synchronous detectInMainThread.
    const imgCrash = makeImg('worker-crash');
    const crashPromise = detectForImage(imgCrash, { priority: 'high', longSide: 1000 });
    postedTasks[postedTasks.length - 1].fail('simulated worker crash');
    const crashResult = await crashPromise;
    assert.equal(crashResult.length, 1, 'worker crash must fall back to detectInMainThread');
    assert.equal(readCounts.get(imgCrash), 2, 'genuine worker error should re-read for fallback');
    assert.ok(workerCreatedCount >= 2 && activeWorkerInstance !== null);
  } finally {
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    restoreHardware();
  }
});

test('Rev-P2-5: openLocalAt stale sequence and state changes reject ghost popups unconditionally', async () => {
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

  // Static structure verification: localReqSeqRef must exist and increment unconditionally
  // in close(), openFromClick(), and the navigation/filter/overlay effect BEFORE `if (!openRef.current)`.
  assert.match(magnifierSrc, /const\s+localReqSeqRef\s*=\s*useRef\(\s*0\s*\)/);
  assert.match(magnifierSrc, /const\s+close\s*=\s*useCallback\(\(\)\s*=>\s*\{\s*localReqSeqRef\.current\s*\+=\s*1;/);
  assert.match(
    magnifierSrc,
    /useEffect\(\(\)\s*=>\s*\{\s*localReqSeqRef\.current\s*\+=\s*1;[\s\S]{0,80}?if\s*\(!openRef\.current\)\s*return;\s*close\(\);/,
    'navigation/filter/overlay effect must increment localReqSeqRef unconditionally before openRef check',
  );
  assert.match(
    magnifierSrc,
    /const\s+reqId\s*=\s*\+\+localReqSeqRef\.current;\s*const\s+startToken\s*=\s*getBubbleDetectorSourceToken\(img\);/,
  );

  const fnStart = magnifierSrc.indexOf('export function shouldCommitLocalPopup');
  assert.ok(fnStart >= 0, 'ReaderBubbleMagnifier.tsx must export shouldCommitLocalPopup');
  const openBrace = magnifierSrc.indexOf('): boolean {', fnStart);
  assert.ok(openBrace >= 0);
  const braceStart = magnifierSrc.indexOf('{', openBrace);
  let depth = 0;
  let fnEnd = -1;
  for (let i = braceStart; i < magnifierSrc.length; i += 1) {
    if (magnifierSrc[i] === '{') depth += 1;
    else if (magnifierSrc[i] === '}') {
      depth -= 1;
      if (depth === 0) {
        fnEnd = i + 1;
        break;
      }
    }
  }
  const rawTsFn = magnifierSrc.slice(fnStart, fnEnd).replace(/^export\s+/, '');
  const jsFn =
    typeof moduleApi.stripTypeScriptTypes === 'function'
      ? moduleApi.stripTypeScriptTypes(rawTsFn)
      : `function shouldCommitLocalPopup(check) ${magnifierSrc.slice(braceStart, fnEnd)}`;
  const shouldCommitLocalPopup = new Function(`${jsFn}\nreturn shouldCommitLocalPopup;`)();

  const valid = {
    reqId: 3,
    currentReqSeq: 3,
    enabled: true,
    overlayVisible: false,
    blockingModal: false,
    imgConnected: true,
    startToken: 'classic-cv@1|p1|800x1200|/p1',
    currentToken: 'classic-cv@1|p1|800x1200|/p1',
  };
  assert.equal(shouldCommitLocalPopup(valid), true);
  assert.equal(shouldCommitLocalPopup({ ...valid, currentReqSeq: 4 }), false, 'stale reqId must be rejected');
  assert.equal(shouldCommitLocalPopup({ ...valid, enabled: false }), false, 'disabled magnifier must reject');
  assert.equal(shouldCommitLocalPopup({ ...valid, overlayVisible: true }), false, 'visible overlay must reject');
  assert.equal(shouldCommitLocalPopup({ ...valid, blockingModal: true }), false, 'blocking modal must reject');
  assert.equal(shouldCommitLocalPopup({ ...valid, imgConnected: false }), false, 'disconnected img must reject');
  assert.equal(
    shouldCommitLocalPopup({ ...valid, currentToken: 'classic-cv@1|p2|800x1200|/p2' }),
    false,
    'changed source token must reject',
  );
});

test('3B-P1-1: bubbleSettings.enabled gates SpinnerImage ImageBitmap capture, clears LRU decode cache on disable, and caps LRU at MAX_UNFILTERED_DECODE_CACHE', async () => {
  const {
    MAX_UNFILTERED_DECODE_CACHE,
    isBubbleMagnifierEnabled,
    setBubbleMagnifierEnabled,
    subscribeBubbleMagnifierEnabled,
    registerUnfilteredPageSource,
    getUnfilteredPageSource,
    clearUnfilteredPageSource,
    warmUnfilteredImage,
    getUnfilteredDecodeCacheSizeForTests,
    clearBubbleDetectionCache,
  } = await servicePromise;

  assert.equal(MAX_UNFILTERED_DECODE_CACHE, 8, 'MAX_UNFILTERED_DECODE_CACHE must be pinned to 8');
  assert.equal(isBubbleMagnifierEnabled(), false, 'bubble magnifier must default to disabled');

  const originalImage = globalThis.Image;
  const originalCreateImageBitmap = globalThis.createImageBitmap;
  const restoreHardware = installMockHardwareGlobals();
  const events = [];
  let createdBitmaps = 0;
  let closedBitmaps = 0;
  let pendingResolve = null;

  class MockOffscreenImage {
    constructor() {
      this.complete = false;
      this.naturalWidth = 0;
      this.naturalHeight = 0;
      this.onload = null;
      this.onerror = null;
    }
    set src(val) {
      this._src = val;
      this.complete = true;
      this.naturalWidth = 800;
      this.naturalHeight = 1200;
      if (typeof this.onload === 'function') this.onload();
    }
    get src() {
      return this._src;
    }
  }

  try {
    globalThis.Image = MockOffscreenImage;
    globalThis.createImageBitmap = () => {
      createdBitmaps += 1;
      const bmp = {
        width: 800,
        height: 1200,
        closed: false,
        close() {
          if (!this.closed) {
            this.closed = true;
            closedBitmaps += 1;
          }
        },
      };
      return new Promise((resolve) => {
        pendingResolve = () => resolve(bmp);
      });
    };

    // Simulate SpinnerImage's gated capture/release lifecycle driven by bubbleSettings.enabled.
    const imgNode = {
      src: 'blob:orig-page-1',
      currentSrc: 'blob:orig-page-1',
      complete: true,
      naturalWidth: 800,
      naturalHeight: 1200,
      getAttribute: (name) => (name === 'src' ? imgNode.src : null),
    };
    let heldBitmap = null;
    let enabledRef = isBubbleMagnifierEnabled();
    const release = () => {
      const current = heldBitmap;
      heldBitmap = null;
      if (current) current.close();
    };
    const capture = (hasAdvancedFilter, overrideSrc) => {
      if (!enabledRef || !hasAdvancedFilter || overrideSrc) return;
      void globalThis.createImageBitmap(imgNode).then((bmp) => {
        if (!enabledRef) {
          bmp.close();
          return;
        }
        release();
        heldBitmap = bmp;
        registerUnfilteredPageSource(imgNode, {
          unfilteredSrc: imgNode.src,
          unfilteredBitmap: bmp,
          naturalWidth: imgNode.naturalWidth,
          naturalHeight: imgNode.naturalHeight,
          hasBakedOverride: false,
          hasInvert: false,
        });
      });
    };

    const unsub = subscribeBubbleMagnifierEnabled((enabled) => {
      events.push(enabled);
      enabledRef = enabled;
      if (!enabled) {
        release();
        clearUnfilteredPageSource(imgNode);
      }
    });

    try {
      // 1. Default disabled state (even with advanced baked filter active): ZERO ImageBitmap capture!
      capture(true, undefined);
      assert.equal(createdBitmaps, 0, 'disabled state must never call createImageBitmap');
      assert.equal(getUnfilteredPageSource(imgNode), null, 'disabled state must not register unfiltered entry');

      // 2. Enable -> capture succeeds and registers ImageBitmap.
      setBubbleMagnifierEnabled(true);
      assert.equal(isBubbleMagnifierEnabled(), true);
      capture(true, undefined);
      assert.equal(createdBitmaps, 1);
      pendingResolve();
      await Promise.resolve();
      assert.ok(getUnfilteredPageSource(imgNode)?.unfilteredBitmap, 'enabled state should capture ImageBitmap');

      // 3. Populate > MAX_UNFILTERED_DECODE_CACHE blob URLs and verify LRU eviction cap (= 8).
      for (let i = 0; i < 12; i += 1) {
        const pageImg = {
          src: `blob:baked-${i}`,
          currentSrc: `blob:baked-${i}`,
          naturalWidth: 400,
          naturalHeight: 600,
          getAttribute: (name) => (name === 'src' ? `blob:baked-${i}` : null),
        };
        registerUnfilteredPageSource(pageImg, {
          unfilteredSrc: `blob:orig-${i}`,
          unfilteredBitmap: null,
          naturalWidth: 800,
          naturalHeight: 1200,
          hasBakedOverride: true,
          hasInvert: true,
        });
        warmUnfilteredImage(pageImg);
      }
      assert.equal(
        getUnfilteredDecodeCacheSizeForTests(),
        MAX_UNFILTERED_DECODE_CACHE,
        'offscreen unfiltered decode cache must enforce MAX_UNFILTERED_DECODE_CACHE = 8 LRU bound',
      );

      // 4. Disable -> immediately closes held ImageBitmap, clears WeakMap entry, and empties decode LRU.
      setBubbleMagnifierEnabled(false);
      assert.equal(isBubbleMagnifierEnabled(), false);
      assert.equal(closedBitmaps, 1, 'disabling bubble magnifier must immediately .close() captured ImageBitmap');
      assert.equal(getUnfilteredPageSource(imgNode), null, 'disabling must clear unfiltered WeakMap entry');
      assert.equal(getUnfilteredDecodeCacheSizeForTests(), 0, 'disabling must clear unfilteredDecodeCache');
      assert.deepEqual(events, [true, false]);

      // 5. In-flight createImageBitmap resolving AFTER disable must immediately .close() without registering.
      setBubbleMagnifierEnabled(true);
      capture(true, undefined);
      assert.equal(createdBitmaps, 2);
      setBubbleMagnifierEnabled(false);
      pendingResolve();
      await Promise.resolve();
      assert.equal(closedBitmaps, 2, 'late createImageBitmap resolving after disable must be immediately .close()d');
      assert.equal(getUnfilteredPageSource(imgNode), null);
    } finally {
      unsub();
    }
  } finally {
    setBubbleMagnifierEnabled(false);
    clearBubbleDetectionCache();
    globalThis.Image = originalImage;
    restoreHardware();
    globalThis.createImageBitmap = originalCreateImageBitmap;
  }
});

test('v4.4.1 webtoon 800x12000 referencePageArea cap protects small bubbles from min-area rejection', async () => {
  const wasm = await getWasm();
  const { computeReferencePageMetrics } = await servicePromise;

  const fullW = 800;
  const fullH = 12000;
  const roiW = 800;
  const roiH = 960;

  // Verify webtoon reference height caps at effFullW * 2 = 1600 (NOT 12000) in both 1:1 and scaled work coordinates.
  const ref1x = computeReferencePageMetrics(0, 4800, roiW, roiH, roiW, roiH, fullW, fullH);
  assert.equal(ref1x.referencePageArea, 800 * 1600, '800x12000 webtoon referencePageArea must cap at 800*(800*2)');
  assert.equal(ref1x.physicalEdgeMask, 3, 'middle webtoon band touches left+right physical edges only');

  const refScaled = computeReferencePageMetrics(0, 4800, roiW, roiH, 640, 768, fullW, fullH);
  assert.equal(refScaled.referencePageArea, 640 * 1280, 'scaled work canvas must scale referencePageArea by scaleWorkX*scaleWorkY');

  // Tall webtoon strip (800 x 3200, aspect = 4.0 > 2.0): C++ caps fullRefWorkArea at w * 2w so small 74x34 bubble survives!
  const stripH = 2400;
  const rgba = createImage(roiW, stripH, 180);
  fillRect(rgba, roiW, stripH, 360, 1180, 74, 34, 10);
  fillRect(rgba, roiW, stripH, 364, 1184, 66, 26, 250);
  fillRect(rgba, roiW, stripH, 374, 1190, 6, 14, 10);
  fillRect(rgba, roiW, stripH, 388, 1190, 6, 14, 10);
  fillRect(rgba, roiW, stripH, 402, 1190, 6, 14, 10);
  fillRect(rgba, roiW, stripH, 416, 1190, 6, 14, 10);

  const detected = wasmDetectBubbles(
    wasm,
    { width: roiW, height: stripH, rgba },
    { enableBanding: false, roiX: 0, roiY: 720, roiW, roiH, maxWorkingSide: 1200 },
  );
  assert.equal(detected.length, 1, `capped webtoon referencePageArea must keep small bubble alive, got ${JSON.stringify(detected)}`);
});

test('v4.4.1 toWorkerDetectorOptions explicitly forwards referencePageArea & physicalEdgeMask and Worker tasks receive them', async () => {
  const {
    toWorkerDetectorOptions,
    detectForImage,
    detectLocalForImage,
    clearBubbleDetectionCache,
  } = await servicePromise;

  const forwarded = toWorkerDetectorOptions({
    scoreThreshold: 0.35,
    allowSilent: false,
    maxCandidates: 24,
    minDim: 16,
    referencePageArea: 960000,
    physicalEdgeMask: 5,
    priority: 'high',
    longSide: 1280,
  });
  assert.equal(forwarded.referencePageArea, 960000);
  assert.equal(forwarded.physicalEdgeMask, 5);
  assert.equal(forwarded.allowSilent, false);
  assert.equal('priority' in forwarded, false, 'request-only fields must not leak into worker options');

  const overridden = toWorkerDetectorOptions(
    { referencePageArea: 100, physicalEdgeMask: 1 },
    { referencePageArea: 200, physicalEdgeMask: 15 },
  );
  assert.equal(overridden.referencePageArea, 200);
  assert.equal(overridden.physicalEdgeMask, 15);

  // Verify detectBand (via detectForImage) and detectLocalForImage post referencePageArea & physicalEdgeMask to Worker.
  const originalDocument = globalThis.document;
  const originalWindow = globalThis.window;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const restoreHardware = installMockHardwareGlobals();
  const postedMessages = [];

  class InspectWorker {
    constructor() {
      this.onmessage = null;
      this.onerror = null;
    }
    postMessage(msg) {
      if (msg && (msg.type === 'initWasm' || msg.type === 'initModel' || msg.type === 'releaseArena')) {
        return;
      }
      postedMessages.push(msg);
      queueMicrotask(() => {
        this.onmessage?.({ data: { id: msg.id, bubbles: [] } });
      });
    }
    terminate() {}
  }

  globalThis.Worker = InspectWorker;
  globalThis.document = {
    createElement() {
      return {
        width: 0,
        height: 0,
        getContext() {
          return {
            fillStyle: '',
            imageSmoothingEnabled: true,
            imageSmoothingQuality: 'high',
            fillRect() {},
            drawImage() {},
            getImageData(_x, _y, w, h) {
              return { data: new Uint8ClampedArray(w * h * 4) };
            },
          };
        },
      };
    },
  };
  globalThis.window = {
    innerWidth: 1200,
    innerHeight: 800,
    getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
  };
  globalThis.getComputedStyle = globalThis.window.getComputedStyle;

  try {
    clearBubbleDetectionCache();
    const tallImg = {
      complete: true,
      naturalWidth: 800,
      naturalHeight: 4000,
      src: 'blob:tall-webtoon',
      currentSrc: 'blob:tall-webtoon',
      dataset: { readerPageSrc: '/pages/tall' },
      getAttribute: (name) => (name === 'src' ? 'blob:tall-webtoon' : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 800, height: 4000 }),
    };

    await detectForImage(tallImg, { priority: 'high', longSide: 2048 });
    assert.ok(postedMessages.length >= 2, 'tall page must post multiple band tasks');
    assert.equal(postedMessages[0].options.physicalEdgeMask, 7, 'top webtoon band touches L+R+T (7)');
    assert.ok(
      Number.isFinite(postedMessages[0].options.referencePageArea) &&
        postedMessages[0].options.referencePageArea > 0,
      'band task must include referencePageArea',
    );
    const lastBandMsg = postedMessages[postedMessages.length - 1];
    assert.equal(lastBandMsg.options.physicalEdgeMask, 11, 'bottom webtoon band touches L+R+B (11)');

    const beforeLocal = postedMessages.length;
    await detectLocalForImage(tallImg, 400, 2000, { priority: 'high' });
    assert.equal(postedMessages.length, beforeLocal + 1);
    const localMsg = postedMessages[beforeLocal];
    assert.equal(localMsg.options.allowSilent, false, 'detectLocalForImage must default allowSilent to false');
    assert.equal(localMsg.options.physicalEdgeMask, 3, 'middle full-width local window touches L+R (3)');
    assert.ok(
      Number.isFinite(localMsg.options.referencePageArea) && localMsg.options.referencePageArea > 0,
      'detectLocalForImage must forward capped referencePageArea',
    );
  } finally {
    clearBubbleDetectionCache();
    globalThis.document = originalDocument;
    globalThis.window = originalWindow;
    globalThis.getComputedStyle = originalGetComputedStyle;
    restoreHardware();
  }
});

test('v4.4.3 Wave 2B session circuit breaker (WasmOomError & 2 consecutive timeouts) short-circuits with 0 Worker spawns', async () => {
  const { WasmOomError, isWasmOomError } = await wasmPromise;
  const {
    MAX_CONSECUTIVE_STICKER_TIMEOUTS,
    canUseBubbleMagnifier,
    isBubbleSessionCircuitBroken,
    getBubbleSessionCircuitReason,
    tripBubbleSessionCircuitBreaker,
    recordStickerRenderOutcome,
    resetBubbleSessionCircuitBreakerForTests,
    detectForImage,
    detectClickCandidateSync,
    renderNaturalStickerForImage,
  } = await servicePromise;

  const restoreHardware = installMockHardwareGlobals();
  let workerSpawns = 0;
  globalThis.Worker = class CountingWorker {
    constructor() {
      workerSpawns += 1;
    }
    postMessage() {}
    terminate() {}
  };

  try {
    assert.equal(MAX_CONSECUTIVE_STICKER_TIMEOUTS, 2);
    assert.equal(isWasmOomError(new WasmOomError('oom')), true);
    assert.equal(isWasmOomError(new Error('normal')), false);

    resetBubbleSessionCircuitBreakerForTests();
    assert.equal(canUseBubbleMagnifier(), true);
    assert.equal(isBubbleSessionCircuitBroken(), false);

    // 1 timeout followed by 1 success resets consecutive counter (must NOT trip!).
    recordStickerRenderOutcome(true);
    assert.equal(isBubbleSessionCircuitBroken(), false);
    recordStickerRenderOutcome(false);
    recordStickerRenderOutcome(true);
    assert.equal(isBubbleSessionCircuitBroken(), false);

    // 2nd consecutive timeout trips session circuit breaker!
    recordStickerRenderOutcome(true);
    assert.equal(isBubbleSessionCircuitBroken(), true);
    assert.equal(getBubbleSessionCircuitReason(), 'consecutive-sticker-timeout');
    assert.equal(canUseBubbleMagnifier(), false);

    // Once broken, all service calls short-circuit immediately with 0 Worker spawns!
    const fakeImg = { complete: true, naturalWidth: 400, naturalHeight: 600, src: 'blob:x' };
    assert.deepEqual(await detectForImage(fakeImg), []);
    assert.equal(detectClickCandidateSync(fakeImg, 100, 100, 'rtl'), null);
    assert.equal(
      await renderNaturalStickerForImage(fakeImg, { bubbleRect: { x: 10, y: 10, w: 80, h: 80 } }),
      null,
    );
    assert.equal(workerSpawns, 0, 'broken circuit breaker must spawn 0 Workers');

    // Explicit OOM trip sets wasm-oom reason.
    resetBubbleSessionCircuitBreakerForTests();
    tripBubbleSessionCircuitBreaker('wasm-oom');
    assert.equal(isBubbleSessionCircuitBroken(), true);
    assert.equal(getBubbleSessionCircuitReason(), 'wasm-oom');
  } finally {
    resetBubbleSessionCircuitBreakerForTests();
    restoreHardware();
  }
});

test('v4.4.3 Wave 2BF P2-3: tripBubbleSessionCircuitBreaker releases mainThreadWasm, broadcasts disable, clears caches, and overrides dataBubbleEnabled=true in SpinnerImage', async () => {
  const { instantiateBubbleCoreWasmFromBytes } = await wasmPromise;
  const {
    canUseBubbleMagnifier,
    getMainThreadWasmForTests,
    getUnfilteredDecodeCacheSizeForTests,
    isBubbleMagnifierEnabled,
    resetBubbleSessionCircuitBreakerForTests,
    setBubbleMagnifierEnabled,
    setMainThreadWasmForTests,
    subscribeBubbleMagnifierEnabled,
    tripBubbleSessionCircuitBreaker,
  } = await servicePromise;

  const restoreHardware = installMockHardwareGlobals();
  const wasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
  const realMabm = readMabmBytes();
  wasm.loadModel(new Uint8Array(realMabm.buffer, realMabm.byteOffset, realMabm.byteLength));
  assert.ok(wasm.heapUsedBytes() > 0, 'loaded model should occupy WASM heap before circuit-breaker teardown');

  let freeArenaCalls = 0;
  let freeModelCalls = 0;
  const origFreeArena = wasm.freeArena.bind(wasm);
  const origFreeModel = wasm.freeModel.bind(wasm);
  wasm.freeArena = () => {
    freeArenaCalls += 1;
    origFreeArena();
  };
  wasm.freeModel = () => {
    freeModelCalls += 1;
    origFreeModel();
  };

  const busEvents = [];
  let spinnerBusForcedOff = false;
  let spinnerBitmapClosed = 0;
  const unsubscribe = subscribeBubbleMagnifierEnabled((enabled) => {
    busEvents.push(enabled);
    spinnerBusForcedOff = !enabled;
    if (!enabled) spinnerBitmapClosed += 1;
  });

  try {
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(wasm);
    setBubbleMagnifierEnabled(true);
    assert.equal(isBubbleMagnifierEnabled(), true);
    assert.equal(getMainThreadWasmForTests(), wasm);
    assert.equal(canUseBubbleMagnifier() && !spinnerBusForcedOff && Boolean(true), true);

    // Trip session circuit breaker: must freeArena + freeModel, null mainThreadWasm, clear cache, and broadcast false!
    tripBubbleSessionCircuitBreaker('wasm-oom');

    assert.equal(freeArenaCalls, 1, 'tripBubbleSessionCircuitBreaker must call mainThreadWasm.freeArena()');
    assert.equal(freeModelCalls, 1, 'tripBubbleSessionCircuitBreaker must call mainThreadWasm.freeModel()');
    assert.equal(wasm.heapUsedBytes(), 0, 'WASM heap must be completely reclaimed after circuit breaker trip');
    assert.equal(getMainThreadWasmForTests(), null, 'mainThreadWasm reference must be nulled on circuit breaker trip');
    assert.equal(isBubbleMagnifierEnabled(), false, 'bubble magnifier bus state must become false');
    assert.equal(getUnfilteredDecodeCacheSizeForTests(), 0, 'unfilteredDecodeCache must be cleared');
    assert.equal(busEvents[busEvents.length - 1], false, 'mounted SpinnerImage listeners must receive disable broadcast');
    assert.ok(spinnerBitmapClosed >= 1, 'mounted SpinnerImage must release existing ImageBitmap on disable broadcast');

    // Even while user preference prop `dataBubbleEnabled` remains `true`, SpinnerImage effective switch MUST be false!
    const dataBubbleEnabled = true;
    const bubbleEnabledViaBus = isBubbleMagnifierEnabled();
    const spinnerEffective =
      canUseBubbleMagnifier() && !spinnerBusForcedOff && Boolean(dataBubbleEnabled ?? bubbleEnabledViaBus);
    assert.equal(spinnerEffective, false, 'circuit-broken bus disable must override dataBubbleEnabled=true');

    // Subsequent setBubbleMagnifierEnabled(true) cannot re-enable while circuit is broken.
    setBubbleMagnifierEnabled(true);
    assert.equal(isBubbleMagnifierEnabled(), false);
  } finally {
    unsubscribe();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    setBubbleMagnifierEnabled(false);
    restoreHardware();
  }
});

test('v4.5.2 4-P2-5: BubbleDetectorWorker decouples wasmInitPromise from model loading and attributes model OOM to oom:true', async () => {
  const vm = require('node:vm');
  const { WasmOomError, isWasmOomError } = await wasmPromise;
  const workerRawTs = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/BubbleDetectorWorker.ts'), 'utf8');
  const workerStripped =
    typeof moduleApi.stripTypeScriptTypes === 'function'
      ? moduleApi.stripTypeScriptTypes(workerRawTs)
      : workerRawTs;
  // Strip ES import/export statements so we can run BubbleDetectorWorker logic with injected mocks in a VM.
  const workerBody = workerStripped
    .replace(/^import\s+[\s\S]*?from\s+['"][^'"]+['"];\s*$/gm, '')
    .replace(/^export\s+/gm, '');

  function createWorkerHarness({ instantiateImpl, loadUrlImpl, renderStickerImpl }) {
    const posted = [];
    const scope = {
      onmessage: null,
      postMessage(msg) {
        posted.push(msg);
      },
    };
    const sandbox = {
      self: scope,
      ArrayBuffer,
      Uint8ClampedArray,
      Float32Array,
      Map,
      Error,
      Promise,
      Math,
      instantiateBubbleCoreWasmFromBytes: instantiateImpl,
      loadBubbleCoreWasmFromUrl: loadUrlImpl,
      isWasmOomError,
      renderNaturalBubbleSticker: renderStickerImpl,
    };
    vm.runInNewContext(workerBody, sandbox);
    assert.equal(typeof scope.onmessage, 'function');
    return {
      posted,
      async send(data) {
        scope.onmessage({ data });
        // Drain microtask queue for serialChain.
        for (let i = 0; i < 8; i += 1) {
          await Promise.resolve();
        }
      },
    };
  }

  // Scenario A: initWasm succeeds, then initModel hits WasmOomError -> deferred to next request with id as oom:true (NOT wasmLoadFailed).
  {
    let instantiateCalls = 0;
    const fakeWasm = {
      loadModel() {
        throw new WasmOomError('model weights OOM');
      },
      detectBubblesRgba() {
        return [];
      },
      freeArena() {},
    };
    const h = createWorkerHarness({
      instantiateImpl: async () => {
        instantiateCalls += 1;
        return fakeWasm;
      },
      loadUrlImpl: async () => fakeWasm,
      renderStickerImpl: () => null,
    });
    await h.send({ type: 'initWasm', wasmBuffer: new ArrayBuffer(16) });
    await h.send({ type: 'initModel', modelBuffer: new ArrayBuffer(64) });
    assert.equal(h.posted.length, 0, 'initWasm/initModel without id must not post unsolicited messages');
    await h.send({
      type: 'renderSticker',
      id: 11,
      modelRgbaBuffer: new ArrayBuffer(16),
      hdRgbaBuffer: new ArrayBuffer(16),
      hdPixelWidth: 2,
      hdPixelHeight: 2,
      roi: {},
    });
    assert.equal(h.posted.length, 1);
    assert.equal(h.posted[0].id, 11);
    assert.equal(h.posted[0].oom, true, 'initModel OOM must be reported as oom: true');
    assert.notEqual(h.posted[0].wasmLoadFailed, true, 'initModel OOM must NOT be misattributed as wasmLoadFailed');
    assert.equal(instantiateCalls, 1, 'wasmInstance must remain intact after model OOM');
  }

  // Scenario B: initModel arrives BEFORE WASM init, deferred loadPendingModelIntoWasm throws WasmOomError
  // during renderSticker -> oom:true AND wasmInitPromise is NOT clobbered for subsequent detect.
  {
    let instantiateCalls = 0;
    let modelLoadCalls = 0;
    const fakeWasm = {
      loadModel() {
        modelLoadCalls += 1;
        throw new WasmOomError('deferred model OOM');
      },
      detectBubblesRgba() {
        return [{ id: 'b1', kind: 'white', score: 0.9, rect: { x: 1, y: 1, w: 10, h: 10 } }];
      },
      freeArena() {},
    };
    const h = createWorkerHarness({
      instantiateImpl: async () => {
        instantiateCalls += 1;
        return fakeWasm;
      },
      loadUrlImpl: async () => {
        instantiateCalls += 1;
        return fakeWasm;
      },
      renderStickerImpl: () => null,
    });
    await h.send({ type: 'initModel', modelBuffer: new ArrayBuffer(64) });
    await h.send({
      type: 'renderSticker',
      id: 21,
      wasmUrl: 'https://reader.example/models/bubble_core.wasm',
      modelRgbaBuffer: new ArrayBuffer(16),
      hdRgbaBuffer: new ArrayBuffer(16),
      hdPixelWidth: 2,
      hdPixelHeight: 2,
      roi: {},
    });
    assert.equal(instantiateCalls, 1);
    assert.equal(modelLoadCalls, 1);
    assert.equal(h.posted[0].id, 21);
    assert.equal(h.posted[0].oom, true);
    assert.notEqual(h.posted[0].wasmLoadFailed, true);

    // Subsequent detect must reuse the already-initialized wasmInstance without re-instantiating.
    await h.send({
      type: 'detect',
      id: 22,
      width: 2,
      height: 2,
      rgbaBuffer: new ArrayBuffer(16),
      options: {},
    });
    assert.equal(instantiateCalls, 1, 'wasmInitPromise must remain decoupled from model load OOM');
    assert.equal(h.posted[1].id, 22);
    assert.equal(h.posted[1].bubbles.length, 1);
  }

  // Scenario C: Non-OOM WASM load failure reports wasmLoadFailed:true (not oom:true).
  {
    const h = createWorkerHarness({
      instantiateImpl: async () => {
        throw new Error('network failed');
      },
      loadUrlImpl: async () => {
        throw new Error('HTTP 503');
      },
      renderStickerImpl: () => null,
    });
    await h.send({
      type: 'detect',
      id: 31,
      width: 2,
      height: 2,
      rgbaBuffer: new ArrayBuffer(16),
      wasmUrl: 'https://reader.example/models/bubble_core.wasm',
      options: {},
    });
    assert.equal(h.posted[0].id, 31);
    assert.equal(h.posted[0].wasmLoadFailed, true);
    assert.notEqual(h.posted[0].oom, true);
  }

  // Scenario D (R2-P2): initWasm instantiation throws WasmOomError -> subsequent renderSticker / detect
  // (both without wasmUrl and with wasmUrl) must immediately report oom:true (NOT wasmLoadFailed)
  // and NEVER trigger a second .wasm fetch/instantiation (§6.14 wasmFetches <= 1).
  const r2p2Cases = [
    { name: 'url_init_then_renderSticker_no_url', initVia: 'url', op: 'renderSticker', withOpUrl: false },
    { name: 'url_init_then_renderSticker_with_url', initVia: 'url', op: 'renderSticker', withOpUrl: true },
    { name: 'url_init_then_detect_no_url', initVia: 'url', op: 'detect', withOpUrl: false },
    { name: 'url_init_then_detect_with_url', initVia: 'url', op: 'detect', withOpUrl: true },
    { name: 'bytes_init_then_renderSticker_with_url', initVia: 'bytes', op: 'renderSticker', withOpUrl: true },
    { name: 'bytes_init_then_detect_with_url', initVia: 'bytes', op: 'detect', withOpUrl: true },
  ];
  for (let idx = 0; idx < r2p2Cases.length; idx += 1) {
    const tc = r2p2Cases[idx];
    let instantiateCalls = 0;
    let loadUrlCalls = 0;
    const h = createWorkerHarness({
      instantiateImpl: async () => {
        instantiateCalls += 1;
        throw new WasmOomError(`wasm bytes OOM (${tc.name})`);
      },
      loadUrlImpl: async () => {
        loadUrlCalls += 1;
        throw new WasmOomError(`wasm url OOM (${tc.name})`);
      },
      renderStickerImpl: () => null,
    });

    if (tc.initVia === 'url') {
      await h.send({ type: 'initWasm', wasmUrl: 'https://reader.example/models/bubble_core.wasm' });
    } else {
      await h.send({ type: 'initWasm', wasmBuffer: new ArrayBuffer(16) });
    }
    assert.equal(h.posted.length, 0, `${tc.name}: initWasm OOM must defer until next request with id`);

    const reqId = 100 + idx;
    const urlField = tc.withOpUrl ? { wasmUrl: 'https://reader.example/models/bubble_core.wasm' } : {};
    if (tc.op === 'renderSticker') {
      await h.send({
        type: 'renderSticker',
        id: reqId,
        ...urlField,
        modelRgbaBuffer: new ArrayBuffer(16),
        hdRgbaBuffer: new ArrayBuffer(16),
        hdPixelWidth: 2,
        hdPixelHeight: 2,
        roi: {},
      });
    } else {
      await h.send({
        type: 'detect',
        id: reqId,
        ...urlField,
        width: 2,
        height: 2,
        rgbaBuffer: new ArrayBuffer(16),
        options: {},
      });
    }

    assert.equal(h.posted.length, 1, `${tc.name}: expected exactly one response`);
    assert.equal(h.posted[0].id, reqId, `${tc.name}: response id mismatch`);
    assert.equal(h.posted[0].oom, true, `${tc.name}: initWasm OOM must report oom: true`);
    assert.notEqual(
      h.posted[0].wasmLoadFailed,
      true,
      `${tc.name}: initWasm OOM must NOT be masked as wasmLoadFailed`,
    );
    if (tc.initVia === 'url') {
      assert.equal(loadUrlCalls, 1, `${tc.name}: must NOT trigger a second .wasm fetch`);
      assert.equal(instantiateCalls, 0, `${tc.name}: unexpected bytes instantiation`);
    } else {
      assert.equal(instantiateCalls, 1, `${tc.name}: must NOT trigger a second bytes instantiation`);
      assert.equal(loadUrlCalls, 0, `${tc.name}: must NOT trigger any .wasm URL fetch after bytes OOM`);
    }
  }
});

test('Wave A2 C6: 180ms prewarm verdict cache TTL/bucketing, AbortController cancel, Stage-3-only probe (no Stage-4 HD cutout), and zero activation outside bubble mode', async () => {
  const {
    STAGE3_PREWARM_DELAY_MS,
    STAGE3_PREWARM_MOVE_TOLERANCE_PX,
    STAGE3_PREWARM_VERDICT_TTL_MS,
    buildStage3PrewarmVerdictKey,
    setStage3PrewarmVerdict,
    getStage3PrewarmVerdict,
    clearStage3PrewarmVerdict,
    shouldStartStage3Prewarm,
    shouldAllowContextMenuPassThroughFromVerdict,
    prewarmStage3VerdictForImage,
    setBubbleMagnifierEnabled,
    clearBubbleDetectionCache,
    resetBubbleSessionCircuitBreakerForTests,
    setMainThreadWasmForTests,
  } = await servicePromise;
  const { computeNaturalStickerRoi, renderNaturalBubbleSticker } = await stickerPromise;
  const magnifierSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/ReaderBubbleMagnifier.tsx'), 'utf8');

  assert.equal(STAGE3_PREWARM_DELAY_MS, 180);
  assert.equal(STAGE3_PREWARM_MOVE_TOLERANCE_PX, 8);
  assert.equal(STAGE3_PREWARM_VERDICT_TTL_MS, 2500);

  // 1. Coordinate bucketing (Math.round(nat / 8)), single-entry eviction, and 2500ms TTL.
  clearStage3PrewarmVerdict();
  assert.equal(buildStage3PrewarmVerdictKey('pageA', 100, 200), 'pageA|13,25');
  setStage3PrewarmVerdict('pageA', 100, 200, 'vetoed', 5000);
  // Same 8px bucket (101/8 = 12.625 -> 13; 198/8 = 24.75 -> 25) hits within 2500ms TTL.
  assert.equal(getStage3PrewarmVerdict('pageA', 101, 198, 7500), 'vetoed');
  // Distant bucket or different page misses cleanly.
  assert.equal(getStage3PrewarmVerdict('pageA', 120, 200, 6000), null);
  assert.equal(getStage3PrewarmVerdict('pageB', 100, 200, 6000), null);
  // Expired (> 2500ms) evicts and returns null.
  assert.equal(getStage3PrewarmVerdict('pageA', 100, 200, 7501), null);
  // Single-entry replacement overwrites previous point.
  setStage3PrewarmVerdict('pageA', 100, 200, 'vetoed', 8000);
  setStage3PrewarmVerdict('pageA', 300, 400, 'valid', 8050);
  assert.equal(getStage3PrewarmVerdict('pageA', 100, 200, 8100), null);
  assert.equal(getStage3PrewarmVerdict('pageA', 300, 400, 8100), 'valid');

  // 2. Contextmenu pass-through predicate.
  assert.equal(shouldAllowContextMenuPassThroughFromVerdict('vetoed', false), true);
  assert.equal(shouldAllowContextMenuPassThroughFromVerdict('vetoed', true), false);
  assert.equal(shouldAllowContextMenuPassThroughFromVerdict('valid', false), false);
  assert.equal(shouldAllowContextMenuPassThroughFromVerdict(null, false), false);

  // 3. Prewarm eligibility gate: strictly 0 activation when magnifierMode !== 'bubble' ('off' / 'loupe').
  const baseState = {
    magnifierMode: 'bubble',
    enabled: true,
    overlayVisible: false,
    hasBlockingModal: false,
    hasOpenPopup: false,
    freeLoupeActive: false,
    visualViewportScale: 1,
    touchCount: 1,
  };
  assert.equal(shouldStartStage3Prewarm(baseState), true);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, magnifierMode: 'off', enabled: false }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, magnifierMode: 'loupe', enabled: false }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, magnifierMode: 'loupe', enabled: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, overlayVisible: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, hasBlockingModal: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, hasOpenPopup: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, freeLoupeActive: true }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, visualViewportScale: 1.25 }), false);
  assert.equal(shouldStartStage3Prewarm({ ...baseState, touchCount: 2 }), false);

  // 4. End-to-end prewarmStage3VerdictForImage behavior:
  //    (a) Disabled ('off' / 'loupe') -> 0 Worker spawns, returns null.
  //    (b) Enabled ('bubble') + Worker Stage-3 veto -> dispatches ONLY 'probeStage3' (0 HD buffer, 0 'renderSticker') and caches 'vetoed'.
  //    (c) Enabled ('bubble') + Worker Stage-3 valid -> dispatches ONLY 'probeStage3' and caches 'valid'.
  //    (d) Active AbortController abort cancels in-flight Worker prewarm cleanly without polluting cache with 'vetoed'.
  //    (e) Pre-aborted AbortSignal returns null immediately with 0 Worker messages.
  const restoreHardware = installMockHardwareGlobals();
  const originalDocument = globalThis.document;
  const originalWorker = globalThis.Worker;
  const originalWindow = globalThis.window;
  const originalGetComputedStyle = globalThis.getComputedStyle;
  const originalFetch = globalThis.fetch;
  let workerSpawnCount = 0;
  let workerTerminateCount = 0;
  let workerOutcome = 'rejected';
  const seenMessageTypes = [];
  const seenHdBuffers = [];
  let inFlightDispatchCount = 0;

  globalThis.window = {
    innerWidth: 640,
    innerHeight: 800,
    location: { origin: 'https://reader.example', href: 'https://reader.example/reader/' },
    getComputedStyle: () => ({ objectFit: 'contain', objectPosition: '50% 50%' }),
  };
  globalThis.getComputedStyle = globalThis.window.getComputedStyle;
  globalThis.fetch = async () => ({ ok: false, status: 404 });
  globalThis.document = {
    createElement() {
      const c = { width: 0, height: 0 };
      c.getContext = () => ({
        fillStyle: '#ffffff',
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        fillRect() {},
        drawImage() {},
        getImageData: (_x, _y, w, h) => ({ data: new Uint8ClampedArray(Math.max(1, w) * Math.max(1, h) * 4) }),
      });
      return c;
    },
  };
  globalThis.Worker = class MockPrewarmWorker {
    constructor() {
      workerSpawnCount += 1;
      this.onmessage = null;
      this.onerror = null;
    }
    postMessage(msg) {
      if (!msg) return;
      seenMessageTypes.push(msg.type);
      seenHdBuffers.push(msg.hdRgbaBuffer);
      if (msg.type !== 'probeStage3') return;
      inFlightDispatchCount += 1;
      if (workerOutcome === 'hang_until_abort') {
        return;
      }
      queueMicrotask(() => {
        if (!this.onmessage) return;
        if (workerOutcome === 'rejected') {
          this.onmessage({ data: { type: 'stage3ProbeResult', id: msg.id, stage3Valid: false, rejected: true } });
        } else {
          this.onmessage({
            data: {
              type: 'stage3ProbeResult',
              id: msg.id,
              stage3Valid: true,
              tightNaturalRect: { x: 260, y: 340, w: 120, h: 120 },
              usedNeuralModel: true,
              stage3EffArea: 14400,
              stage3Aspect: 1,
            },
          });
        }
      });
    }
    terminate() {
      workerTerminateCount += 1;
      this.onmessage = null;
    }
  };

  try {
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    const fakeWasm = {
      detectBubblesRgba: () => [{ rect: { x: 240, y: 320, w: 160, h: 160 }, kind: 'white', score: 0.72, textDensity: 0 }],
      detectLocalSeedRgba: () => null,
      freeArena() {},
      freeModel() {},
    };
    setMainThreadWasmForTests(fakeWasm);
    const fakeImg = {
      complete: true,
      isConnected: true,
      naturalWidth: 640,
      naturalHeight: 800,
      src: 'blob:c6-prewarm-test',
      currentSrc: 'blob:c6-prewarm-test',
      dataset: { readerPageSrc: '/pages/c6-prewarm-test' },
      getAttribute: (n) => (n === 'src' ? 'blob:c6-prewarm-test' : null),
      getBoundingClientRect: () => ({ left: 0, top: 0, width: 640, height: 800 }),
    };

    // (a) Disabled / loupe mode: ZERO Worker spawns.
    setBubbleMagnifierEnabled(false);
    const offVerdict = await prewarmStage3VerdictForImage(fakeImg, 320, 400);
    assert.equal(offVerdict, null);
    assert.equal(workerSpawnCount, 0, 'prewarm must spawn 0 Workers when bubble magnifier is disabled / loupe mode');

    // (b) Enabled bubble mode + Worker Stage-3 veto -> dispatches ONLY probeStage3 (zero renderSticker / zero HD buffer) & caches 'vetoed'.
    setBubbleMagnifierEnabled(true);
    workerOutcome = 'rejected';
    const vetoed = await prewarmStage3VerdictForImage(fakeImg, 320, 400);
    assert.equal(vetoed, 'vetoed');
    assert.equal(workerSpawnCount, 1);
    assert.ok(seenMessageTypes.includes('probeStage3'), 'prewarm must dispatch Stage-3-only probeStage3');
    assert.equal(seenMessageTypes.includes('renderSticker'), false, 'prewarm must NEVER invoke full Stage-4 renderSticker');
    assert.equal(seenHdBuffers.every((buf) => buf === undefined), true, 'prewarm must NEVER transfer hdRgbaBuffer');

    // (c) Enabled bubble mode + Worker Stage-3 valid -> caches 'valid' at new point without invoking renderSticker.
    workerOutcome = 'valid';
    const valid = await prewarmStage3VerdictForImage(fakeImg, 360, 440);
    assert.equal(valid, 'valid');
    assert.equal(seenMessageTypes.includes('renderSticker'), false, 'valid prewarm must NEVER invoke full Stage-4 renderSticker');
    assert.equal(seenHdBuffers.every((buf) => buf === undefined), true, 'valid prewarm must NEVER transfer hdRgbaBuffer');

    // (d) Mid-flight AbortController cancellation aborts the Worker task cleanly and does NOT cache 'vetoed'.
    clearStage3PrewarmVerdict();
    workerOutcome = 'hang_until_abort';
    const dispatchesBeforeAbort = inFlightDispatchCount;
    const terminatesBeforeAbort = workerTerminateCount;
    const abortController = new AbortController();
    const pendingPromise = prewarmStage3VerdictForImage(fakeImg, 280, 360, { signal: abortController.signal });
    for (let i = 0; i < 20 && inFlightDispatchCount === dispatchesBeforeAbort; i += 1) {
      await new Promise((resolve) => setTimeout(resolve, 1));
    }
    assert.ok(inFlightDispatchCount > dispatchesBeforeAbort, 'expected in-flight probeStage3 dispatch before abort');
    abortController.abort();
    const abortedVerdict = await pendingPromise;
    assert.equal(abortedVerdict, null, 'aborted prewarm must resolve null');
    assert.ok(workerTerminateCount > terminatesBeforeAbort, 'aborting in-flight prewarm must cancel/terminate the active Worker task');
    assert.equal(
      getStage3PrewarmVerdict('page:/pages/c6-prewarm-test|640x800', 280, 360),
      null,
      'aborted prewarm must NOT poison prewarm verdict cache with vetoed',
    );

    // (e) Pre-aborted AbortSignal short-circuits with 0 new Worker messages.
    const preAborted = new AbortController();
    preAborted.abort();
    const msgCountBeforePreAbort = seenMessageTypes.length;
    const preAbortedRes = await prewarmStage3VerdictForImage(fakeImg, 320, 400, { signal: preAborted.signal });
    assert.equal(preAbortedRes, null);
    assert.equal(seenMessageTypes.length, msgCountBeforePreAbort, 'pre-aborted signal must dispatch 0 Worker messages');
  } finally {
    setBubbleMagnifierEnabled(false);
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.Worker = originalWorker;
    globalThis.window = originalWindow;
    globalThis.getComputedStyle = originalGetComputedStyle;
    globalThis.fetch = originalFetch;
    restoreHardware();
  }

  // 5. Direct NaturalBubbleStickerEngine stage3Only=true proof against REAL bubble_core.wasm:
  //    executes real Stage-3 extractTightBoundsV4 + text-ink validity with NO hdRgba and ZERO Stage-4 HD Guided Filter calls.
  {
    const realWasm = await getWasmWithModel();
    const modelSize = realWasm.modelInputSize();
    const rgba = new Uint8ClampedArray(modelSize * modelSize * 4);
    const synthSticker = new Float32Array(modelSize * modelSize);
    const synthRim = new Float32Array(modelSize * modelSize);
    const synthNeck = new Float32Array(modelSize * modelSize);
    const cx = modelSize * 0.5;
    const cy = modelSize * 0.5;
    const rx = modelSize * 0.30;
    const ry = modelSize * 0.25;
    for (let y = 0; y < modelSize; y += 1) {
      for (let x = 0; x < modelSize; x += 1) {
        const d = Math.hypot((x - cx) / rx, (y - cy) / ry);
        const idx = y * modelSize + x;
        const p = idx * 4;
        let v = 90;
        if (d <= 0.96) {
          v = 250;
          synthSticker[idx] = 0.95;
          // Draw crisp dark vertical manga kanji columns inside the white speech bubble.
          const inCol = Math.abs(x - (cx - 24)) < 5 || Math.abs(x - (cx + 24)) < 5 || Math.abs(x - cx) < 5;
          if (d < 0.62 && inCol && ((y % 12) < 7)) {
            v = 18;
          }
        } else if (d <= 1.04) {
          v = 16;
          synthRim[idx] = 0.85;
        }
        rgba[p] = rgba[p + 1] = rgba[p + 2] = v;
        rgba[p + 3] = 255;
      }
    }
    let stage3ExtractCalls = 0;
    let stage4GuidedCalls = 0;
    const stage3SpyWasm = new Proxy(realWasm, {
      get(target, prop) {
        if (prop === 'forwardV4') {
          return () => ({
            sticker: synthSticker,
            ownRim: synthRim,
            neckWall: synthNeck,
            size: modelSize,
            inChannels: 5,
            outChannels: 3,
          });
        }
        if (prop === 'extractTightBoundsV4' || prop === 'extractTightBubbleBoundsClipped') {
          return (...args) => {
            stage3ExtractCalls += 1;
            return target[prop](...args);
          };
        }
        if (prop === 'applyGuidedStickerCutoutDualClipped') {
          return () => {
            stage4GuidedCalls += 1;
            throw new Error('Stage-4 HD Guided Filter must NEVER execute during stage3Only prewarm');
          };
        }
        const val = target[prop];
        return typeof val === 'function' ? val.bind(target) : val;
      },
    });
    const roi = computeNaturalStickerRoi(
      { x: 180, y: 240, w: 240, h: 200 },
      640,
      800,
      { x: 300, y: 340 },
      1.48,
      modelSize,
    );
    const stage3Out = renderNaturalBubbleSticker(
      {
        roi,
        modelRgba: rgba,
        stage3Only: true,
        allowManualFallback: false,
      },
      stage3SpyWasm,
    );
    assert.ok(stage3Out && stage3Out.tightNaturalRect.w > 0 && stage3Out.tightNaturalRect.h > 0, 'stage3Only must return valid Stage-3 bounds');
    assert.equal(stage3ExtractCalls, 1, 'stage3Only must execute real WASM Stage-3 extraction');
    assert.equal(stage3Out.rgbaBuffer.byteLength, 0, 'stage3Only must allocate 0 HD sticker cutout pixels');
    assert.equal(stage4GuidedCalls, 0, 'stage3Only must execute 0 Stage-4 HD Guided Filter calls');
  }

  // 6. ReaderBubbleMagnifier source wiring for C6 180ms prewarm, per-cycle AbortController cancel, pre-Stage-3 openLocalAt gate, & contextmenu pass-through.
  assert.match(magnifierSrc, /STAGE3_PREWARM_DELAY_MS/);
  assert.match(magnifierSrc, /STAGE3_PREWARM_MOVE_TOLERANCE_PX/);
  assert.match(magnifierSrc, /prewarmAbortController\s*:\s*AbortController\s*\|\s*null/);
  assert.match(magnifierSrc, /prewarmAbortController\.abort\(\)/);
  assert.match(magnifierSrc, /prewarmStage3VerdictForImage\s*\([\s\S]*?signal:\s*controller\s*\?\s*controller\.signal/);
  assert.match(magnifierSrc, /shouldAllowContextMenuPassThroughFromVerdict\s*\(/);
  assert.match(magnifierSrc, /event\.touches\.length\s*>\s*1/);
  assert.match(magnifierSrc, /addEventListener\(\s*'scroll'\s*,\s*handlePrewarmScroll/);
  assert.match(magnifierSrc, /probeStage3VerdictForImage\s*\(/);
  assert.match(magnifierSrc, /inFlightPrewarmRef/);
  assert.match(magnifierSrc, /isImageDrawableSync\s*\(/);
});

test('P1-1: dedicated Worker postMessage reports wasmMemoryBytes without BroadcastChannel and zeroes on terminateWorker', async () => {
  const {
    instantiateBubbleCoreWasmFromBytes,
    untrackBubbleCoreWasmForDiag,
  } = await wasmPromise;
  const {
    cancelBubbleDetection,
    clearBubbleDetectionCache,
    detectForImage,
    resetBubbleSessionCircuitBreakerForTests,
    setBubbleMagnifierEnabled,
    setMainThreadWasmForTests,
  } = await servicePromise;

  // 1. Source hygiene: zero BroadcastChannel across bubble WASM / Worker / Service modules.
  for (const fname of ['BubbleCoreWasm.ts', 'BubbleDetectorWorker.ts', 'BubbleDetectionService.ts']) {
    const src = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host', fname), 'utf8');
    assert.equal(
      /\bBroadcastChannel\b/.test(src),
      false,
      `${fname} must not use BroadcastChannel for WASM diagnostics`,
    );
  }
  const workerSrc = fs.readFileSync(path.join(REPO_ROOT, 'web/reader/host/BubbleDetectorWorker.ts'), 'utf8');
  assert.match(
    workerSrc,
    /wasmMemoryBytes:\s*currentWorkerWasmMemoryBytes\(\)/,
    'BubbleDetectorWorker.ts must attach wasmMemoryBytes to existing postMessage receipts',
  );

  // 2. Runtime behavior: worker receipt updates window.__MA_READER_DIAG__.wasmMemoryBytes
  //    without waiting for main-thread BubbleCoreWasm, and terminateWorker zeroes it immediately.
  const restoreHardware = installMockHardwareGlobals();
  const originalDocument = globalThis.document;
  const originalWorker = globalThis.Worker;
  const originalWindow = globalThis.window;
  const originalBroadcastChannel = globalThis.BroadcastChannel;

  // Poison BroadcastChannel so any accidental usage would throw immediately.
  globalThis.BroadcastChannel = class ForbiddenBroadcastChannel {
    constructor() {
      throw new Error('BroadcastChannel is forbidden for reader WASM diagnostics');
    }
  };
  globalThis.window = {
    innerWidth: 800,
    innerHeight: 1200,
    location: { origin: 'https://reader.example', href: 'https://reader.example/reader/' },
  };
  globalThis.document = {
    createElement() {
      const c = { width: 0, height: 0 };
      c.getContext = () => ({
        fillStyle: '#ffffff',
        imageSmoothingEnabled: true,
        imageSmoothingQuality: 'high',
        fillRect() {},
        drawImage() {},
        getImageData: (_x, _y, w, h) => ({ data: new Uint8ClampedArray(Math.max(1, w) * Math.max(1, h) * 4) }),
      });
      return c;
    },
  };

  let nextWorkerMemBytes = 12 * 1024 * 1024;
  let terminateCount = 0;
  let lastWorkerInstance = null;
  globalThis.Worker = class MockDiagWorker {
    constructor() {
      this.onmessage = null;
      this.onerror = null;
      this.terminated = false;
      lastWorkerInstance = this;
    }
    postMessage(msg) {
      if (!msg || typeof msg.id !== 'number') return;
      const reportedBytes = nextWorkerMemBytes;
      queueMicrotask(() => {
        if (this.terminated || !this.onmessage) return;
        this.onmessage({
          data: {
            id: msg.id,
            bubbles: [],
            wasmMemoryBytes: reportedBytes,
          },
        });
      });
    }
    terminate() {
      this.terminated = true;
      terminateCount += 1;
      this.onmessage = null;
    }
  };

  let mainWasm = null;
  try {
    clearBubbleDetectionCache();
    resetBubbleSessionCircuitBreakerForTests();
    setMainThreadWasmForTests(null);
    setBubbleMagnifierEnabled(true);

    const makeImg = (tag) => ({
      complete: true,
      isConnected: true,
      naturalWidth: 640,
      naturalHeight: 900,
      src: `blob:diag-${tag}`,
      currentSrc: `blob:diag-${tag}`,
      dataset: { readerPageSrc: `/pages/diag-${tag}` },
      getAttribute: (n) => (n === 'src' ? `blob:diag-${tag}` : null),
    });

    // First worker detection receipt populates wasmMemoryBytes with zero main-thread WASM instances.
    await detectForImage(makeImg('1'), { priority: 'high' });
    assert.equal(typeof globalThis.window.__MA_READER_DIAG__, 'function');
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      12 * 1024 * 1024,
      'worker postMessage receipt must populate window.__MA_READER_DIAG__.wasmMemoryBytes',
    );

    // Subsequent receipt updates tracked memory bytes cleanly.
    nextWorkerMemBytes = 16 * 1024 * 1024;
    await detectForImage(makeImg('2'), { priority: 'high' });
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      16 * 1024 * 1024,
      'subsequent worker receipt must update wasmMemoryBytes',
    );

    // Main-thread fallback BubbleCoreWasm adds cleanly to total and untracks on disposal.
    mainWasm = await instantiateBubbleCoreWasmFromBytes(readWasmBytes());
    const mainMem = mainWasm.memoryBytes();
    assert.ok(mainMem > 0, 'main-thread BubbleCoreWasm must report positive linear memory');
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      16 * 1024 * 1024 + mainMem,
      'diag must sum live main-thread WASM memory and dedicated worker WASM memory',
    );
    untrackBubbleCoreWasmForDiag(mainWasm);
    mainWasm = null;
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      16 * 1024 * 1024,
      'untracking main-thread WASM must leave only dedicated worker WASM memory',
    );

    // cancelBubbleDetection() invokes terminateWorker() and MUST immediately zero wasmMemoryBytes.
    const oldWorker = lastWorkerInstance;
    const prevTerminates = terminateCount;
    cancelBubbleDetection();
    assert.ok(terminateCount > prevTerminates, 'cancelBubbleDetection must invoke worker.terminate()');
    assert.equal(
      globalThis.window.__MA_READER_DIAG__().wasmMemoryBytes,
      0,
      'terminateWorker() must immediately reset wasmMemoryBytes to 0',
    );
    assert.equal(oldWorker.terminated, true);
  } finally {
    if (mainWasm) untrackBubbleCoreWasmForDiag(mainWasm);
    setBubbleMagnifierEnabled(false);
    clearBubbleDetectionCache();
    setMainThreadWasmForTests(null);
    resetBubbleSessionCircuitBreakerForTests();
    globalThis.document = originalDocument;
    globalThis.Worker = originalWorker;
    globalThis.window = originalWindow;
    globalThis.BroadcastChannel = originalBroadcastChannel;
    restoreHardware();
  }
});
