const assert = require('node:assert/strict');
const fs = require('node:fs');
const { stripTypeScriptTypes } = require('node:module');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const repo = path.join(__dirname, '..');
const swipeSource = fs.readFileSync(path.join(repo, 'web/reader/host/ReaderSwipeGesture.ts'), 'utf8')
  .replace(/^import .*;$/gm, '')
  .replace(/^export /gm, '');

const ReadingDirection = Object.freeze({ LTR: 0, RTL: 1 });
const ReadingMode = Object.freeze({
  SINGLE_PAGE: 0,
  DOUBLE_PAGE: 1,
  CONTINUOUS_VERTICAL: 2,
  CONTINUOUS_HORIZONTAL: 3,
  WEBTOON: 4,
});

function loadSwipeModule() {
  const script = new vm.Script(
    stripTypeScriptTypes(swipeSource)
    + '\nglobalThis.swipeApi = {'
    + ' READER_SWIPE_MIN_DISTANCE_PX, READER_SWIPE_AXIS_RATIO, READER_SWIPE_LONG_PRESS_MS,'
    + ' READER_SWIPE_CLICK_SUPPRESS_MS, READER_SWIPE_BUBBLE_SUPPRESS_MS, isSwipePagedReadingMode,'
    + ' isInteractiveSwipeTarget, suppressReaderSwipeFor, isReaderSwipeSuppressed,'
    + ' resetReaderSwipeSuppression,'
    + ' hasActiveReaderModal, isViewportZoomedOrHorizontallyScrollable, resolveSwipeDirection,'
    + ' attachReaderTouchSwipe };',
  );
  const context = vm.createContext({
    ReadingDirection,
    ReadingMode,
    Math,
    Number,
    Boolean,
    Date,
    setTimeout,
    clearTimeout,
  });
  script.runInContext(context);
  return context.swipeApi;
}

const swipe = loadSwipeModule();

function createEventTargetMock(extra = {}) {
  const listeners = new Map();
  return Object.assign(extra, {
    listeners,
    addEventListener(type, fn, options) {
      const capture = typeof options === 'boolean' ? options : Boolean(options && options.capture);
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push({ fn, capture, options });
    },
    removeEventListener(type, fn, options) {
      const capture = typeof options === 'boolean' ? options : Boolean(options && options.capture);
      const list = listeners.get(type);
      if (!list) return;
      listeners.set(type, list.filter((entry) => entry.fn !== fn || entry.capture !== capture));
    },
    dispatch(type, event, { captureOnly = false } = {}) {
      for (const entry of [...(listeners.get(type) || [])]) {
        if (!captureOnly || entry.capture) {
          entry.fn(event);
        }
      }
    },
  });
}

function makeTouch(identifier, clientX, clientY) {
  return { identifier, clientX, clientY };
}

function makeTouchEvent(touches, changedTouches = touches, target = { closest: () => null }) {
  return { target, touches, changedTouches };
}

test('isSwipePagedReadingMode enables only SINGLE_PAGE and DOUBLE_PAGE', () => {
  assert.equal(swipe.isSwipePagedReadingMode(ReadingMode.SINGLE_PAGE), true);
  assert.equal(swipe.isSwipePagedReadingMode(ReadingMode.DOUBLE_PAGE), true);
  assert.equal(swipe.isSwipePagedReadingMode(ReadingMode.CONTINUOUS_VERTICAL), false);
  assert.equal(swipe.isSwipePagedReadingMode(ReadingMode.CONTINUOUS_HORIZONTAL), false);
  assert.equal(swipe.isSwipePagedReadingMode(ReadingMode.WEBTOON), false);
});

test('resolveSwipeDirection maps RTL and LTR horizontal swipes and enforces distance/angle/long-press guards', () => {
  assert.equal(swipe.resolveSwipeDirection(120, 0, ReadingDirection.RTL, 120), 'next');
  assert.equal(swipe.resolveSwipeDirection(-120, 0, ReadingDirection.RTL, 120), 'previous');
  assert.equal(swipe.resolveSwipeDirection(-120, 0, ReadingDirection.LTR, 120), 'next');
  assert.equal(swipe.resolveSwipeDirection(120, 0, ReadingDirection.LTR, 120), 'previous');

  assert.equal(swipe.resolveSwipeDirection(47, 0, ReadingDirection.RTL, 100), null);
  assert.equal(swipe.resolveSwipeDirection(48, 0, ReadingDirection.RTL, 100), 'next');
  assert.equal(swipe.resolveSwipeDirection(60, 40, ReadingDirection.RTL, 100), 'next');
  assert.equal(swipe.resolveSwipeDirection(59, 40, ReadingDirection.RTL, 100), null);
  assert.equal(swipe.resolveSwipeDirection(10, 120, ReadingDirection.RTL, 100), null);
  assert.equal(swipe.resolveSwipeDirection(Number.NaN, 0, ReadingDirection.RTL, 100), null);

  assert.equal(swipe.resolveSwipeDirection(24, 8, ReadingDirection.RTL, 700), null);
  assert.equal(swipe.resolveSwipeDirection(120, 10, ReadingDirection.RTL, 700), 'next');
});

test('interactive target, modal, zoom, and horizontal overflow guards reject unsafe swipe gestures', () => {
  const buttonTarget = { closest: (sel) => (sel.includes('button') ? {} : null) };
  const textInsideButton = { parentElement: buttonTarget };
  const pageImageTarget = { closest: () => null };

  assert.equal(swipe.isInteractiveSwipeTarget(buttonTarget), true);
  assert.equal(swipe.isInteractiveSwipeTarget(textInsideButton), true);
  assert.equal(swipe.isInteractiveSwipeTarget(pageImageTarget), false);
  assert.equal(swipe.isInteractiveSwipeTarget(null), false);

  assert.equal(swipe.hasActiveReaderModal({ querySelector: () => ({}) }), true);
  assert.equal(swipe.hasActiveReaderModal({ querySelector: () => null }), false);

  assert.equal(swipe.isViewportZoomedOrHorizontallyScrollable({ scrollWidth: 390, clientWidth: 390 }, { scale: 1 }), false);
  assert.equal(swipe.isViewportZoomedOrHorizontallyScrollable({ scrollWidth: 391, clientWidth: 390 }, { scale: 1.01 }), false);
  assert.equal(swipe.isViewportZoomedOrHorizontallyScrollable({ scrollWidth: 392, clientWidth: 390 }, { scale: 1 }), true);
  assert.equal(swipe.isViewportZoomedOrHorizontallyScrollable({ scrollWidth: 390, clientWidth: 390 }, { scale: 1.02 }), true);
});

test('bubble long-press suppression window prevents swipes until it expires', () => {
  swipe.resetReaderSwipeSuppression();
  assert.equal(swipe.isReaderSwipeSuppressed(1000), false);

  swipe.suppressReaderSwipeFor(900, 5000);
  assert.equal(swipe.isReaderSwipeSuppressed(5001), true);
  assert.equal(swipe.isReaderSwipeSuppressed(5899), true);
  assert.equal(swipe.isReaderSwipeSuppressed(5900), false);

  // Repeated suppression requests extend the window but never shorten it.
  swipe.suppressReaderSwipeFor(100, 6000);
  assert.equal(swipe.isReaderSwipeSuppressed(6050), true);
  swipe.suppressReaderSwipeFor(100, 4000);
  assert.equal(swipe.isReaderSwipeSuppressed(6099), true);

  swipe.resetReaderSwipeSuppression();
  assert.equal(swipe.isReaderSwipeSuppressed(0), false);
});

test('long-press bubble suppression blocks the swipe and recovers after expiry', () => {
  swipe.resetReaderSwipeSuppression();
  const element = createEventTargetMock({ scrollWidth: 390, clientWidth: 390 });
  let nowMs = 10000;
  const swipes = [];

  const detach = swipe.attachReaderTouchSwipe(element, {
    getReadingMode: () => ReadingMode.SINGLE_PAGE,
    getReadingDirection: () => ReadingDirection.RTL,
    onSwipe: (direction) => swipes.push(direction),
    getVisualViewport: () => ({ scale: 1 }),
    getDocument: () => ({ querySelector: () => null }),
    now: () => nowMs,
  });

  swipe.suppressReaderSwipeFor(swipe.READER_SWIPE_BUBBLE_SUPPRESS_MS, nowMs);
  element.dispatch('touchstart', makeTouchEvent([makeTouch(1, 80, 300)]));
  nowMs += 40;
  element.dispatch('touchmove', makeTouchEvent([makeTouch(1, 200, 310)]));
  nowMs += 40;
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(1, 220, 310)]));
  assert.deepEqual(swipes, []);

  nowMs += swipe.READER_SWIPE_BUBBLE_SUPPRESS_MS;
  element.dispatch('touchstart', makeTouchEvent([makeTouch(2, 80, 300)]));
  nowMs += 40;
  element.dispatch('touchmove', makeTouchEvent([makeTouch(2, 200, 310)]));
  nowMs += 40;
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(2, 220, 310)]));
  assert.deepEqual(swipes, ['next']);

  detach();
  swipe.resetReaderSwipeSuppression();
});

test('attachReaderTouchSwipe only listens to touch events, suppresses trailing synthetic click, and respects all guards', () => {
  const element = createEventTargetMock({ scrollWidth: 390, clientWidth: 390 });
  const clickTarget = createEventTargetMock();
  let mode = ReadingMode.SINGLE_PAGE;
  let direction = ReadingDirection.RTL;
  let scale = 1;
  let modalOpen = false;
  let nowMs = 1000;
  let nextTimerId = 1;
  const timers = new Map();
  const swipes = [];

  const detach = swipe.attachReaderTouchSwipe(element, {
    getReadingMode: () => mode,
    getReadingDirection: () => direction,
    onSwipe: (dir) => swipes.push(dir),
    clickTarget,
    getVisualViewport: () => ({ scale }),
    getDocument: () => ({ querySelector: () => (modalOpen ? {} : null) }),
    now: () => nowMs,
    setTimer: (fn, ms) => {
      const id = nextTimerId++;
      timers.set(id, { fn, ms });
      return id;
    },
    clearTimer: (id) => timers.delete(id),
  });

  assert.deepEqual(Array.from(element.listeners.keys()).sort(), ['touchcancel', 'touchend', 'touchmove', 'touchstart']);
  for (const entries of element.listeners.values()) {
    assert.equal(entries[0].options.passive, true);
  }

  // Successful RTL swipe -> triggers 'next' and installs capture click suppressor.
  element.dispatch('touchstart', makeTouchEvent([makeTouch(1, 80, 300)]));
  nowMs += 40;
  element.dispatch('touchmove', makeTouchEvent([makeTouch(1, 200, 310)]));
  nowMs += 40;
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(1, 220, 310)]));
  assert.deepEqual(swipes, ['next']);

  let prevented = false;
  let stopped = false;
  let stoppedImmediate = false;
  clickTarget.dispatch('click', {
    preventDefault() { prevented = true; },
    stopPropagation() { stopped = true; },
    stopImmediatePropagation() { stoppedImmediate = true; },
  }, { captureOnly: true });
  assert.equal(prevented, true);
  assert.equal(stopped, true);
  assert.equal(stoppedImmediate, true);
  assert.equal(timers.size, 0);

  // Switch to LTR & DOUBLE_PAGE: swipe right-to-left => 'next', then verify timer expiry clears suppressor.
  mode = ReadingMode.DOUBLE_PAGE;
  direction = ReadingDirection.LTR;
  element.dispatch('touchstart', makeTouchEvent([makeTouch(2, 260, 300)]));
  nowMs += 50;
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(2, 120, 305)]));
  assert.deepEqual(swipes, ['next', 'next']);
  assert.equal(timers.size, 1);
  const [timer] = Array.from(timers.values());
  assert.equal(timer.ms, swipe.READER_SWIPE_CLICK_SUPPRESS_MS);
  timer.fn();

  let clickAfterExpiryBlocked = false;
  clickTarget.dispatch('click', {
    preventDefault() { clickAfterExpiryBlocked = true; },
    stopPropagation() {},
  }, { captureOnly: true });
  assert.equal(clickAfterExpiryBlocked, false);

  // Multi-touch cancels an active swipe.
  element.dispatch('touchstart', makeTouchEvent([makeTouch(3, 100, 300)]));
  element.dispatch('touchstart', makeTouchEvent([makeTouch(3, 100, 300), makeTouch(4, 200, 300)]));
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(3, 250, 300)]));
  assert.equal(swipes.length, 2);

  // touchcancel cancels an active swipe.
  element.dispatch('touchstart', makeTouchEvent([makeTouch(5, 100, 300)]));
  element.dispatch('touchcancel', makeTouchEvent([], [makeTouch(5, 180, 300)]));
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(5, 250, 300)]));
  assert.equal(swipes.length, 2);

  // Zoomed viewport blocks swipe.
  scale = 1.5;
  element.dispatch('touchstart', makeTouchEvent([makeTouch(6, 100, 300)]));
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(6, 260, 300)]));
  assert.equal(swipes.length, 2);
  scale = 1;

  // Horizontal overflow blocks swipe.
  element.scrollWidth = 500;
  element.dispatch('touchstart', makeTouchEvent([makeTouch(7, 100, 300)]));
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(7, 260, 300)]));
  assert.equal(swipes.length, 2);
  element.scrollWidth = 390;

  // Open modal blocks swipe.
  modalOpen = true;
  element.dispatch('touchstart', makeTouchEvent([makeTouch(8, 100, 300)]));
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(8, 260, 300)]));
  assert.equal(swipes.length, 2);
  modalOpen = false;

  // Interactive target blocks swipe.
  element.dispatch('touchstart', makeTouchEvent([makeTouch(9, 100, 300)], undefined, {
    closest: (sel) => (sel.includes('[role="slider"]') ? {} : null),
  }));
  element.dispatch('touchend', makeTouchEvent([], [makeTouch(9, 260, 300)]));
  assert.equal(swipes.length, 2);

  // Continuous reading modes block swipe.
  for (const blockedMode of [ReadingMode.CONTINUOUS_VERTICAL, ReadingMode.CONTINUOUS_HORIZONTAL, ReadingMode.WEBTOON]) {
    mode = blockedMode;
    element.dispatch('touchstart', makeTouchEvent([makeTouch(10, 100, 300)]));
    element.dispatch('touchend', makeTouchEvent([], [makeTouch(10, 260, 300)]));
    assert.equal(swipes.length, 2);
  }

  detach();
  for (const list of element.listeners.values()) {
    assert.equal(list.length, 0);
  }
});
