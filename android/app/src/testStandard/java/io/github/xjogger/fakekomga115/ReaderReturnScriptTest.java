package io.github.xjogger.fakekomga115;

import android.content.Context;

import io.github.xjogger.fakekomga115.shell.ServerHttp;

import org.json.JSONObject;
import org.junit.Assume;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.RuntimeEnvironment;
import org.robolectric.annotation.Config;

import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.charset.StandardCharsets;
import java.util.concurrent.TimeUnit;
import java.util.regex.Pattern;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertTrue;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34)
public class ReaderReturnScriptTest {
    @Test
    public void mainActivitySkipsLegacyInjectionInLocalModeReaderAndEinkPages() {
        assertFalse(MainActivity.shouldInjectLegacyReaderReturn(true, "http://127.0.0.1:8080/"));
        assertFalse(MainActivity.shouldInjectLegacyReaderReturn(false, "https://manga.example.com/reader/series/s1/book/b1"));
        assertFalse(MainActivity.shouldInjectLegacyReaderReturn(false, "https://manga.example.com/eink"));
        assertFalse(MainActivity.shouldInjectLegacyReaderReturn(false, "https://manga.example.com/eink/"));
        assertFalse(MainActivity.shouldInjectLegacyReaderReturn(false, "https://manga.example.com/eink/series/s1"));
        assertFalse(MainActivity.shouldInjectLegacyReaderReturn(false, "https://manga.example.com/eink?tab=books"));
        assertFalse(MainActivity.shouldInjectLegacyReaderReturn(false, true, "https://manga.example.com/"));
        assertTrue(MainActivity.shouldInjectLegacyReaderReturn(false, "https://manga.example.com/"));
        assertTrue(MainActivity.shouldInjectLegacyReaderReturn(false, "https://manga.example.com/series/s1"));
    }

    @Test
    public void scriptUsesPureEs5WithoutModernSyntaxOrReplaceChildren() throws Exception {
        Context app = RuntimeEnvironment.getApplication();
        String script = ServerHttp.readText(app.getAssets().open("reader-return.js"), 64 * 1024);

        assertFalse("reader-return.js must not use optional chaining (?.)", script.contains("?."));
        assertFalse("reader-return.js must not use nullish coalescing (??)", script.contains("??"));
        assertFalse("reader-return.js must not use Element.replaceChildren()", script.contains("replaceChildren"));
        assertFalse("reader-return.js must not use arrow functions (=>)", script.contains("=>"));
        assertFalse("reader-return.js must not use const declarations", Pattern.compile("\\bconst\\s").matcher(script).find());
        assertFalse("reader-return.js must not use let declarations", Pattern.compile("\\blet\\s").matcher(script).find());
        assertFalse("reader-return.js must not use template literals", script.contains("`"));
        assertFalse("reader-return.js must not use spread syntax (...)", script.contains("..."));
        assertFalse("reader-return.js must not use async/await", Pattern.compile("\\b(?:async|await)\\b").matcher(script).find());
        assertFalse("reader-return.js must not use for..of loops", Pattern.compile("\\s+of\\s+").matcher(script).find());
        assertFalse("reader-return.js must not use ParentNode.append()", Pattern.compile("\\.append\\s*\\(").matcher(script).find());
        assertFalse("reader-return.js must not use ChildNode.replaceWith()", script.contains(".replaceWith("));

        assertTrue("reader-return.js must clear children with firstChild/removeChild loop",
                script.contains("firstChild") && script.contains("removeChild"));
        assertTrue("reader-return.js must retain hasNativeReaderReturnHandler() contract",
                script.contains("hasNativeReaderReturnHandler") && script.contains("window.__mangaalphaOnReaderReturn"));
    }

    @Test
    public void scriptSilentlyYieldsToModernSpaAndPreservesLegacyFallback() throws Exception {
        Context app = RuntimeEnvironment.getApplication();
        String script = ServerHttp.readText(app.getAssets().open("reader-return.js"), 64 * 1024);
        assertTrue(script.contains("window.__mangaalphaOnReaderReturn"));

        Assume.assumeTrue("node runtime is required to execute reader-return.js", isNodeAvailable());

        JSONObject modernPreloaded = runScenario(script, "modern-preloaded");
        assertEquals(0, modernPreloaded.getInt("listenerCount"));
        assertEquals(0, modernPreloaded.getInt("fetchCount"));
        assertEquals("SPA_RENDERED", modernPreloaded.getString("homeContinueMarker"));
        assertEquals("第 1 / 10 页", modernPreloaded.getString("badgeText"));

        JSONObject modernLateLoaded = runScenario(script, "modern-late-loaded");
        assertEquals(1, modernLateLoaded.getInt("listenerCount"));
        assertEquals(0, modernLateLoaded.getInt("fetchCount"));
        assertEquals("SPA_RENDERED", modernLateLoaded.getString("homeContinueMarker"));
        assertEquals("第 1 / 10 页", modernLateLoaded.getString("badgeText"));

        JSONObject modernRootMarker = runScenario(script, "modern-root-marker");
        assertEquals(0, modernRootMarker.getInt("listenerCount"));
        assertEquals(0, modernRootMarker.getInt("fetchCount"));
        assertEquals("SPA_RENDERED", modernRootMarker.getString("homeContinueMarker"));

        JSONObject legacyServer = runScenario(script, "legacy-server");
        assertEquals(1, legacyServer.getInt("listenerCount"));
        assertEquals(1, legacyServer.getInt("fetchCount"));
        assertEquals("LEGACY_REPLACED", legacyServer.getString("homeContinueMarker"));
        assertEquals("section-block", legacyServer.getString("homeContinueFirstChildClass"));
        assertEquals("第 7 / 10 页", legacyServer.getString("badgeText"));
        assertEquals(
                "/api/v1/series/s1/thumbnail?u=u1&defer=1&placeholder=1",
                legacyServer.getString("coverSrc"));
    }

    @Test
    public void legacyFallbackSupportsNoSearchParamsUrlAndCoverVersionKey() throws Exception {
        Context app = RuntimeEnvironment.getApplication();
        String script = ServerHttp.readText(app.getAssets().open("reader-return.js"), 64 * 1024);
        Assume.assumeTrue("node runtime is required to execute reader-return.js", isNodeAvailable());

        JSONObject noSearchParams = runScenario(script, "legacy-no-search-params");
        assertEquals(1, noSearchParams.getInt("listenerCount"));
        assertEquals(1, noSearchParams.getInt("fetchCount"));
        assertEquals("第 7 / 10 页", noSearchParams.getString("badgeText"));
        assertEquals(
                "/reader/series/s1/book/b1?foo=bar&page=7#sec",
                noSearchParams.getString("bookLinkHref"));
        assertEquals("第 1 / 10 页", noSearchParams.getString("incognitoBadgeText"));
        assertEquals(
                "https://manga.example.com/reader/series/s1/book/b1?incognito&page=1",
                noSearchParams.getString("incognitoLinkHref"));
        assertEquals(
                "/reader/series/s1/book/b2?mode=webtoon&page=1",
                noSearchParams.getString("doneLinkHref"));
        assertEquals(
                "/api/v1/series/s1/thumbnail?u=u1&v=1734400001&defer=1&placeholder=1",
                noSearchParams.getString("coverSrc"));

        JSONObject storageThrows = runScenario(script, "legacy-cover-storage-throws");
        assertEquals(
                "/api/v1/series/s1/thumbnail?u=u1&defer=1&placeholder=1",
                storageThrows.getString("coverSrc"));
    }

    private static boolean isNodeAvailable() {
        try {
            Process p = new ProcessBuilder("node", "--version").start();
            return p.waitFor(5, TimeUnit.SECONDS) && p.exitValue() == 0;
        } catch (IOException | InterruptedException ignored) {
            return false;
        }
    }

    private static JSONObject runScenario(String scriptSource, String mode) throws Exception {
        String harness = """
            const vm = require('vm');
            const scriptSource = fs_read_stdin();
            const mode = process.argv[1];

            // Intentionally omit ES6+ DOM methods (replaceChildren, append, replaceWith)
            // and omit Map from the sandbox to prove Chromium 49+ ES5 compatibility.
            function makeEl(tag) {
              const el = {
                tagName: tag.toUpperCase(),
                className: '',
                textContent: '',
                href: '',
                src: '',
                alt: '',
                title: '',
                loading: '',
                attrs: {},
                children: [],
                parentNode: null,
                isConnected: true,
                style: {},
                get firstChild() { return this.children.length ? this.children[0] : null; },
                setAttribute(k, v) { this.attrs[k] = String(v); },
                getAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null; },
                hasAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k); },
                removeAttribute(k) { delete this.attrs[k]; },
                appendChild(item) {
                  item.parentNode = this;
                  this.children.push(item);
                  return item;
                },
                removeChild(item) {
                  const idx = this.children.indexOf(item);
                  if (idx >= 0) {
                    this.children.splice(idx, 1);
                    item.parentNode = null;
                  }
                  return item;
                },
                replaceChild(next, prev) {
                  const idx = this.children.indexOf(prev);
                  if (idx >= 0) {
                    next.parentNode = this;
                    prev.parentNode = null;
                    this.children[idx] = next;
                  }
                  return prev;
                },
                querySelector() { return null; },
                querySelectorAll() { return []; },
                closest() { return null; },
                matches() { return false; },
                cloneNode() { return makeEl(tag); },
                addEventListener() {},
              };
              return el;
            }

            const badge = makeEl('span');
            badge.className = 'badge badge-accent';
            badge.textContent = '第 1 / 10 页';
            const row = makeEl('div');
            row.matches = (sel) => sel === '[data-book-row]';
            row.querySelector = (sel) => (sel === '.volume-meta .badge' ? badge : null);
            const bookLink = makeEl('a');
            bookLink.href = mode === 'legacy-no-search-params'
              ? 'https://manga.example.com/reader/series/s1/book/b1?foo=bar&page=1#sec'
              : 'https://manga.example.com/reader/series/s1/book/b1?page=1';
            bookLink.closest = () => row;

            const incBadge = makeEl('span');
            incBadge.className = 'badge badge-accent';
            incBadge.textContent = '第 1 / 10 页';
            const incRow = makeEl('div');
            incRow.matches = (sel) => sel === '[data-book-row]';
            incRow.querySelector = (sel) => (sel === '.volume-meta .badge' ? incBadge : null);
            const incognitoLink = makeEl('a');
            incognitoLink.href = 'https://manga.example.com/reader/series/s1/book/b1?incognito&page=1';
            incognitoLink.closest = () => incRow;

            const doneLink = makeEl('a');
            doneLink.href = 'https://manga.example.com/reader/series/s1/book/b2?mode=webtoon';
            doneLink.closest = () => null;

            const allBookLinks = mode === 'legacy-no-search-params'
              ? [bookLink, incognitoLink, doneLink]
              : [bookLink];

            function LegacyUrlNoSearchParams(raw) {
              const parsed = new URL(raw);
              this.pathname = parsed.pathname;
              this.search = parsed.search;
              this.hash = parsed.hash;
              this.searchParams = undefined;
            }

            const homeContinue = makeEl('section');
            const spaInitial = makeEl('div');
            spaInitial.className = 'spa-initial';
            homeContinue.appendChild(spaInitial);
            const docRoot = makeEl('html');
            if (mode === 'modern-root-marker') {
              docRoot.setAttribute('data-reader-return-native', '1');
            }

            const listeners = [];
            let fetchCount = 0;
            const win = {
              addEventListener(type, fn) {
                if (type === 'mangaalpha:reader-return') listeners.push(fn);
              },
              dispatchEvent(ev) {
                for (const fn of listeners) fn(ev);
              },
            };
            if (mode === 'modern-preloaded') {
              win.__mangaalphaOnReaderReturn = () => {};
            }

            const sandbox = {
              window: win,
              location: { pathname: '/' },
              URL: mode === 'legacy-no-search-params' ? LegacyUrlNoSearchParams : URL,
              Array,
              Number,
              Math,
              Boolean,
              String,
              Object,
              JSON,
              encodeURIComponent,
              decodeURIComponent,
              localStorage: {
                getItem: (key) => {
                  if (key === 'fk115_cover_ver_u1') {
                    if (mode === 'legacy-no-search-params') return '1734400001';
                    if (mode === 'legacy-cover-storage-throws') throw new Error('SecurityError');
                  }
                  return null;
                },
              },
              document: {
                documentElement: docRoot,
                createElement: makeEl,
                getElementById: (id) => (id === 'home-continue' ? homeContinue : null),
                querySelectorAll: (sel) => (sel === 'a[href^="/reader/series/"]' ? allBookLinks : []),
              },
              fetch: () => {
                fetchCount++;
                return Promise.resolve({
                  ok: true,
                  json: () => Promise.resolve({
                    content: [{
                      primary: {
                        id: 'b1',
                        seriesId: 's1',
                        seriesTitle: 'Series One',
                        name: 'Vol 1',
                        readProgress: { page: 7 },
                        media: { pagesCount: 10 },
                      },
                    }],
                  }),
                });
              },
              PopStateEvent: function () {},
            };
            vm.runInNewContext(scriptSource, sandbox);
            if (mode === 'modern-late-loaded') {
              win.__mangaalphaOnReaderReturn = () => {};
            }
            win.dispatchEvent({
              detail: {
                userId: 'u1',
                progress: [
                  { bookId: 'b1', seriesId: 's1', page: 7, total: 10, completed: false },
                  { bookId: 'b2', seriesId: 's1', page: 10, total: 10, completed: true },
                ],
              },
            });
            function findFirstImg(el) {
              if (!el) return null;
              if (el.tagName === 'IMG') return el;
              for (const child of el.children || []) {
                const hit = findFirstImg(child);
                if (hit) return hit;
              }
              return null;
            }
            setTimeout(() => {
              const first = homeContinue.children[0] || null;
              const marker = first === spaInitial ? 'SPA_RENDERED' : 'LEGACY_REPLACED';
              const coverImg = findFirstImg(first);
              process.stdout.write(JSON.stringify({
                listenerCount: listeners.length,
                fetchCount,
                homeContinueMarker: marker,
                homeContinueFirstChildClass: first ? first.className : '',
                badgeText: badge.textContent,
                bookLinkHref: bookLink.href,
                incognitoBadgeText: incBadge.textContent,
                incognitoLinkHref: incognitoLink.href,
                doneLinkHref: doneLink.href,
                coverSrc: coverImg ? coverImg.src : '',
              }));
            }, 30);

            function fs_read_stdin() {
              return require('fs').readFileSync(0, 'utf8');
            }
            """;

        ProcessBuilder pb = new ProcessBuilder("node", "-e", harness, mode);
        pb.redirectErrorStream(true);
        Process proc = pb.start();
        try (OutputStream os = proc.getOutputStream()) {
            os.write(scriptSource.getBytes(StandardCharsets.UTF_8));
        }
        String output;
        try (InputStream is = proc.getInputStream(); ByteArrayOutputStream baos = new ByteArrayOutputStream()) {
            byte[] buf = new byte[4096];
            int n;
            while ((n = is.read(buf)) != -1) baos.write(buf, 0, n);
            output = baos.toString(StandardCharsets.UTF_8).trim();
        }
        assertTrue("node exited cleanly: " + output, proc.waitFor(10, TimeUnit.SECONDS) && proc.exitValue() == 0);
        return new JSONObject(output);
    }
}
