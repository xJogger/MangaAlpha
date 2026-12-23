(function () {
  'use strict';

  function byId(id) {
    return document.getElementById(id);
  }

  var einkThemeKey = 'fk115_eink_theme';
  var currentEinkTheme = 'day';
  try {
    if (window.localStorage && window.localStorage.getItem(einkThemeKey) === 'night') {
      currentEinkTheme = 'night';
    }
  } catch (err) {}

  function applyEinkTheme(mode) {
    var isNight = mode === 'night';
    currentEinkTheme = isNight ? 'night' : 'day';
    var root = document.documentElement;
    if (root) {
      var cls = String(root.className || '').replace(/(?:^|\s)eink-night(?=\s|$)/g, ' ').replace(/^\s+|\s+$/g, '');
      root.className = isNight ? (cls ? cls + ' eink-night' : 'eink-night') : cls;
      if (typeof root.setAttribute === 'function') {
        root.setAttribute('data-eink-theme', currentEinkTheme);
      }
    }
    var toggleBtn = byId('theme-toggle');
    if (toggleBtn) {
      toggleBtn.textContent = isNight ? '日间' : '夜间';
      if (typeof toggleBtn.setAttribute === 'function') {
        toggleBtn.setAttribute('aria-pressed', isNight ? 'true' : 'false');
        toggleBtn.setAttribute('aria-label', isNight ? '切换为日间模式' : '切换为夜间模式');
      }
    }
  }

  applyEinkTheme(currentEinkTheme);
  var einkThemeToggle = byId('theme-toggle');
  if (einkThemeToggle) {
    einkThemeToggle.onclick = function () {
      var nextTheme = currentEinkTheme === 'night' ? 'day' : 'night';
      try {
        if (window.localStorage) window.localStorage.setItem(einkThemeKey, nextTheme);
      } catch (err) {}
      applyEinkTheme(nextTheme);
    };
  }

  // Legacy e-ink browser ES5 syntax compatibility (var/XHR, no unpolyfilled modern APIs)
  // and per-user X-FK115-User-Id request scoping on all shell requests. INVARIANT(§3.7, §5.14, §6.1)
  function request(method, url, body, callback) {
    var xhr = new XMLHttpRequest();
    xhr.open(method, url, true);
    xhr.setRequestHeader('X-FK115-UI', '1');
    var user = document.body.getAttribute('data-user');
    if (user) xhr.setRequestHeader('X-FK115-User-Id', user);
    if (body) xhr.setRequestHeader('Content-Type', 'application/json');
    xhr.timeout = 30000;
    xhr.onload = function () {
      var data = null;
      try {
        data = JSON.parse(xhr.responseText);
      } catch (err) {}
      if (typeof syncEinkCatalogRevision === 'function') {
        var hdrRev = null;
        if (typeof xhr.getResponseHeader === 'function') {
          try {
            hdrRev = xhr.getResponseHeader('X-FK115-Catalog-Revision') || xhr.getResponseHeader('X-FK115-Shelf-Revision');
          } catch (err) {}
        }
        if (hdrRev !== null && hdrRev !== undefined && hdrRev !== '') syncEinkCatalogRevision(hdrRev);
        if (data && typeof data === 'object') syncEinkCatalogRevision(data);
      }
      callback(xhr.status, data);
    };
    xhr.onerror = xhr.ontimeout = function () {
      callback(0, null);
    };
    xhr.send(body ? JSON.stringify(body) : null);
    return xhr;
  }

  function login() {
    byId('login-form').onsubmit = function (event) {
      event.preventDefault();
      var submit = byId('login-submit');
      submit.disabled = true;
      byId('login-message').textContent = '';
      request('POST', '/admin/api/auth/login', {
        username: byId('username').value.trim(),
        password: byId('password').value
      }, function (status, data) {
        submit.disabled = false;
        if (status === 200) {
          window.location.replace(document.body.getAttribute('data-redirect'));
        } else {
          byId('login-message').textContent = (data && data.message) || '登录失败，请重试';
        }
      });
    };
  }

  if (document.body.getAttribute('data-mode') === 'login') {
    login();
    return;
  }

  function query(name) {
    var match = new RegExp('[?&]' + name + '=([^&]*)').exec(window.location.search);
    try {
      return match ? decodeURIComponent(match[1].replace(/\+/g, ' ')) : '';
    } catch (err) {
      return '';
    }
  }

  var path = window.location.pathname.replace(/\/$/, '');
  var userID = document.body.getAttribute('data-user');
  var parts = path.split('/');
  var section = parts[2] || 'home';
  var id = parts[3];
  var continuing = section === 'home' && query('view') === 'continue';
  var search = query('search');
  var sort = query('sort');
  var merge = query('merge');
  if (merge !== '1' && merge !== '0') merge = '';
  var page = Math.min(1000000, Math.max(0, (parseInt(query('page'), 10) || 1) - 1));
  var tabs = {
    libraries: '书库',
    collections: '收藏夹',
    readlists: '阅读列表',
    history: '历史',
    series: '作品'
  };
  var title = byId('view-title');
  var grid = byId('grid');
  var pageNumber = byId('page-number');
  var previous = byId('previous');
  var next = byId('next');
  var modal = byId('modal');
  var bookTrigger;
  var pageSize = 0;
  var total = 0;
  var tiles = [];
  var switchers = [];
  var tileLayout;
  var tileGap = 4;
  var textHeight = 18;
  var pending;
  var resizeTimer;
  var lastLayoutWidth = -1;
  var lastLayoutHeight = -1;
  var gridResizeObserver = null;
  var endpoint;
  var detail;
  var kind;
  var librarySelect = byId('library-select');
  var sortSelect = byId('sort');
  var mergeToggle = byId('merge');
  var defaultTitle = tabs[section] || '';
  var bookHistory = '/api/v1/books?sort=readDate,desc&read_status=IN_PROGRESS';

  switch (section) {
  case 'home':
    endpoint = continuing ? bookHistory : '/admin/api/bookshelf/series?sort=createdDate,desc';
    kind = continuing ? 'book' : 'series';
    byId('home-views').hidden = false;
    byId(continuing ? 'continuing' : 'recent').setAttribute('aria-current', 'true');
    break;
  case 'libraries':
    sortSelect.value = sort;
    sort = sortSelect.value || sortSelect.options[0].value;
    sortSelect.value = sort;
    if (!merge) {
      try {
        merge = window.localStorage.getItem('fk115_merge_bangumi') === '1' ? '1' : '0';
      } catch (err) {
        merge = '0';
      }
    }
    mergeToggle.checked = merge === '1';
    byId('library-controls').hidden = false;
    endpoint = '/admin/api/bookshelf/series?sort=' + encodeURIComponent(sort) +
      (id ? '&library_id=' + id : '') + (merge === '1' ? '&merge_bangumi=1' : '');
    kind = 'series';
    break;
  case 'collections':
    detail = id && '/api/v1/collections/' + id;
    endpoint = id ? detail + '/series' : '/api/v1/collections';
    kind = id ? 'series' : 'collection';
    break;
  case 'readlists':
    detail = id && '/api/v1/readlists/' + id;
    endpoint = id ? detail + '/books' : '/api/v1/readlists';
    kind = id ? 'book' : 'readlist';
    break;
  case 'history':
    endpoint = bookHistory + '&read_status=READ';
    kind = 'book';
    break;
  case 'series':
    detail = '/api/v1/series/' + id;
    endpoint = detail + '/books';
    kind = 'book';
    break;
  }

  var nav = byId('nav-' + section);
  if (nav) nav.setAttribute('aria-current', 'page');
  title.hidden = section === 'home';
  title.textContent = defaultTitle;
  byId('search-input').value = search;
  byId('search').action = path;
  byId('search-sort').disabled = !sort;
  byId('search-sort').value = sort;
  byId('search-merge').disabled = !merge;
  byId('search-merge').value = merge;
  if (continuing) {
    var view = document.createElement('input');
    view.type = 'hidden';
    view.name = 'view';
    view.value = 'continue';
    byId('search').insertBefore(view, byId('search-input'));
  }

  var isAndroidApp = (window.MangaAlphaAndroid && typeof window.MangaAlphaAndroid.isApp === 'function' &&
    window.MangaAlphaAndroid.isApp()) || /FK115Android\//.test(navigator.userAgent || '');
  var standard = byId('standard');
  if (isAndroidApp) {
    standard.href = '/__android/settings';
    standard.textContent = '模式设置';
  } else {
    var standardKey = 'fk115_standard:' + userID;
    standard.onclick = function () {
      try {
        sessionStorage.setItem(standardKey, '1');
      } catch (err) {}
    };
  }

  function handleSession(status) {
    if (status === 401) {
      window.location.replace('/login?redirect=' + encodeURIComponent(window.location.pathname + window.location.search));
      return true;
    }
    if (status === 409) {
      window.location.reload();
      return true;
    }
    return false;
  }

  function itemTitle(item) {
    return (item.metadata && item.metadata.title) || item.name || '';
  }

  function addSwitcher(links, select, entries, current) {
    for (var i = 0; i < entries.length; i++) {
      var entry = entries[i];
      var option = document.createElement('option');
      option.value = entry.url;
      option.textContent = entry.label;
      select.appendChild(option);
      if (entries.length <= 7) {
        var link = document.createElement('a');
        link.href = entry.url;
        link.textContent = entry.label;
        if (entry.url === current) link.setAttribute('aria-current', 'page');
        links.appendChild(link);
      }
    }
    select.value = current;
    select.onchange = function () { window.location.href = select.value; };
    select.hidden = false;
    switchers.push({ links: links, select: select });
  }

  function listOptions(params, order, merged) {
    if (order) params.push('sort=' + encodeURIComponent(order));
    if (merged) params.push('merge=' + merged);
    return params;
  }

  function libraryURL(libraryID, order, merged) {
    var params = listOptions([], order, merged);
    if (search) params.push('search=' + encodeURIComponent(search));
    return '/eink/libraries' + (libraryID ? '/' + libraryID : '') + '?' + params.join('&');
  }

  function seriesURL(seriesID) {
    var params = listOptions([], sort, merge);
    return '/eink/series/' + seriesID + (params.length ? '?' + params.join('&') : '');
  }

  var headerPending = 0;
  var initAborted = false;
  var coverVer = '';
  var coverRetryDelays = [1500, 2500, 3500, 4500, 5000, 5000];
  var coverWarmMaxConcurrency = 4;
  var coverWarmQueue = [];
  var coverWarmActive = 0;

  function parseCoverRetryAfterMs(raw, fallbackMs) {
    if (raw !== null && raw !== undefined) {
      var trimmed = String(raw).replace(/^\s+|\s+$/g, '');
      if (trimmed !== '') {
        var secs = Number(trimmed);
        if (isFinite(secs) && secs >= 0) {
          return Math.max(fallbackMs, Math.min(10000, Math.round(secs * 1000)));
        }
      }
    }
    return fallbackMs;
  }

  function cancelCoverProbe(cover) {
    if (cover.timer) {
      window.clearTimeout(cover.timer);
      cover.timer = null;
    }
    if (cover.queued) {
      var idx = coverWarmQueue.indexOf(cover);
      if (idx >= 0) coverWarmQueue.splice(idx, 1);
      cover.queued = false;
    }
    if (cover.xhr) {
      var activeXhr = cover.xhr;
      cover.xhr = null;
      coverWarmActive = Math.max(0, coverWarmActive - 1);
      activeXhr.onload = activeXhr.onerror = activeXhr.ontimeout = null;
      try { activeXhr.abort(); } catch (err) {}
    }
  }

  function scheduleCoverProbe(cover, delayMs) {
    if (cover.cancelled || !cover.defer) return;
    if (cover.timer) window.clearTimeout(cover.timer);
    cover.timer = window.setTimeout(function () {
      cover.timer = null;
      enqueueCoverWarm(cover);
    }, delayMs);
  }

  function enqueueCoverWarm(cover) {
    if (cover.cancelled || !cover.defer || cover.queued || cover.xhr) return;
    cover.queued = true;
    coverWarmQueue.push(cover);
    drainCoverWarmQueue();
  }

  function drainCoverWarmQueue() {
    while (coverWarmActive < coverWarmMaxConcurrency && coverWarmQueue.length > 0) {
      var nextCover = coverWarmQueue.shift();
      nextCover.queued = false;
      if (nextCover.cancelled || !nextCover.defer) continue;
      coverWarmActive++;
      startCoverProbe(nextCover);
    }
  }

  function startCoverProbe(cover) {
    var xhr = new XMLHttpRequest();
    cover.xhr = xhr;
    xhr.open('GET', cover.deferredURL, true);
    xhr.timeout = 15000;
    function finishProbe() {
      if (cover.xhr !== xhr) return false;
      cover.xhr = null;
      coverWarmActive = Math.max(0, coverWarmActive - 1);
      drainCoverWarmQueue();
      return !cover.cancelled && cover.defer;
    }
    xhr.onload = function () {
      var status = xhr.status;
      var retryAfter = null;
      if (status === 503 && typeof xhr.getResponseHeader === 'function') {
        try { retryAfter = xhr.getResponseHeader('Retry-After'); } catch (err) {}
      }
      if (!finishProbe()) return;
      if (status === 200) {
        cover.applied = true;
        if (typeof cover.image.removeAttribute === 'function') {
          cover.image.removeAttribute('src');
        }
        cover.image.src = cover.deferredURL;
        return;
      }
      if (status === 404) {
        cover.defer = false;
        cover.applied = false;
        cover.image.onload = cover.image.onerror = null;
        return;
      }
      if (status === 503) {
        if (cover.retry >= coverRetryDelays.length) {
          cover.finish();
          return;
        }
        var nextDelay = parseCoverRetryAfterMs(retryAfter, coverRetryDelays[cover.retry]);
        cover.retry++;
        scheduleCoverProbe(cover, nextDelay);
        return;
      }
      cover.finish();
    };
    xhr.onerror = xhr.ontimeout = function () {
      if (!finishProbe()) return;
      cover.finish();
    };
    xhr.send(null);
  }

  function resolveCoverVersion() {
    if (coverVer) return coverVer;
    var key = userID ? ('fk115_cover_ver_' + userID) : 'fk115_cover_ver';
    var saved = 0;
    try {
      saved = Number(window.localStorage.getItem(key)) || 0;
    } catch (err) {
      saved = 0;
    }
    if (saved > 0) {
      coverVer = String(saved);
      return coverVer;
    }
    coverVer = String(Date.now());
    try {
      window.localStorage.setItem(key, coverVer);
    } catch (err) {}
    return coverVer;
  }

  function syncEinkCatalogRevision(source) {
    var raw = null;
    if (typeof source === 'number' || typeof source === 'string') {
      raw = source;
    } else if (source && typeof source === 'object') {
      if (source.catalogRevision !== undefined && source.catalogRevision !== null) raw = source.catalogRevision;
      else if (source.catalog_revision !== undefined && source.catalog_revision !== null) raw = source.catalog_revision;
      else if (source.shelfRevision && source.shelfRevision.catalog !== undefined) raw = source.shelfRevision.catalog;
      else if (source.shelf_revision && source.shelf_revision.catalog !== undefined) raw = source.shelf_revision.catalog;
    }
    if (raw === null || raw === undefined || raw === '') return false;
    var nextRev = Number(String(raw).replace(/^\s+|\s+$/g, ''));
    if (!isFinite(nextRev) || nextRev < 0) return false;
    nextRev = Math.floor(nextRev);
    var revKey = userID ? ('fk115_catalog_rev_' + userID) : 'fk115_catalog_rev';
    var prevRaw = null;
    try {
      prevRaw = window.localStorage ? window.localStorage.getItem(revKey) : null;
    } catch (err) {}
    if (prevRaw === null || prevRaw === '') {
      try {
        if (window.localStorage) window.localStorage.setItem(revKey, String(nextRev));
      } catch (err) {}
      return false;
    }
    var prevRev = Number(prevRaw);
    if (isFinite(prevRev) && nextRev > prevRev) {
      var verKey = userID ? ('fk115_cover_ver_' + userID) : 'fk115_cover_ver';
      var curVer = Number(coverVer) || 0;
      coverVer = String(Math.max(Date.now(), curVer + 1));
      try {
        if (window.localStorage) {
          window.localStorage.setItem(revKey, String(nextRev));
          window.localStorage.setItem(verKey, coverVer);
        }
      } catch (err) {}
      return true;
    }
    return false;
  }

  function finishHeaderStep() {
    if (headerPending > 0) headerPending--;
    if (headerPending === 0 && !initAborted) layout();
  }

  if (section === 'libraries') {
    librarySelect.hidden = true;
    sortSelect.onchange = function () {
      window.location.href = libraryURL(id, sortSelect.value, merge);
    };
    mergeToggle.onchange = function () {
      var value = mergeToggle.checked ? '1' : '0';
      try {
        window.localStorage.setItem('fk115_merge_bangumi', value);
      } catch (err) {}
      window.location.href = libraryURL(id, sort, value);
    };
    headerPending++;
    request('GET', '/api/v1/libraries', null, function (status, data) {
      if (handleSession(status)) {
        initAborted = true;
        return;
      }
      if (status === 200 && data) {
        var entries = [{ label: '全部书库', url: libraryURL('', sort, merge) }];
        for (var i = 0; i < data.length; i++) {
          var libraryID = encodeURIComponent(data[i].id);
          if (libraryID === id) title.textContent = data[i].name;
          entries.push({ label: data[i].name, url: libraryURL(libraryID, sort, merge) });
        }
        addSwitcher(byId('library-links'), librarySelect, entries, libraryURL(id, sort, merge));
      }
      finishHeaderStep();
    });
  }
  if (detail) {
    var detailAffectsHeader = section === 'series';
    if (detailAffectsHeader) headerPending++;
    request('GET', detail, null, function (status, item) {
      if (handleSession(status)) {
        initAborted = true;
        return;
      }
      if (status === 200 && item) {
        title.textContent = itemTitle(item);
        if (detailAffectsHeader) {
          var meta = byId('series-meta');
          var summary = (item.metadata && item.metadata.summary) || (item.booksMetadata && item.booksMetadata.summary);
          meta.textContent = item.booksCount + ' 卷 · 已读 ' + item.booksReadCount + ' 卷' + (summary ? ' · ' + summary : '');
          meta.title = meta.textContent;
          meta.hidden = false;
        }
      }
      if (detailAffectsHeader) finishHeaderStep();
    });
  }
  if (section === 'series') {
    headerPending++;
    request('GET', '/admin/api/bookshelf/versions/' + id, null, function (status, data) {
      if (handleSession(status)) {
        initAborted = true;
        return;
      }
      if (status === 200 && data && data.versions && data.versions.length >= 2) {
        var libraryCounts = Object.create(null);
        data.versions.forEach(function (item) {
          libraryCounts[item.library] = (libraryCounts[item.library] || 0) + 1;
        });
        var entries = data.versions.map(function (item) {
          var label = item.library + ' · ' + item.booksCount + ' 卷';
          if (item.name && libraryCounts[item.library] > 1) label += ' · ' + item.name;
          return { label: label, url: seriesURL(encodeURIComponent(item.id)) };
        });
        addSwitcher(byId('version-links'), byId('version-select'), entries, seriesURL(id));
        byId('versions').hidden = false;
      }
      finishHeaderStep();
    });
  }

  function message(text) {
    clearTiles();
    var p = document.createElement('p');
    p.setAttribute('role', 'status');
    p.textContent = text;
    grid.appendChild(p);
  }

  function openBook(event) {
    if (window.MangaAlphaAndroid) return;
    event.preventDefault();
    bookTrigger = this;
    var readerLink = byId('reader-link');
    if (readerLink && typeof readerLink.setAttribute === 'function') {
      readerLink.setAttribute('href', this.getAttribute('href'));
    } else if (readerLink) {
      readerLink.href = this.getAttribute('href');
    }
    modal.hidden = false;
    var cancelButton = byId('cancel');
    if (cancelButton && typeof cancelButton.focus === 'function') cancelButton.focus();
  }

  function closeModal() {
    modal.hidden = true;
    if (bookTrigger && typeof bookTrigger.focus === 'function') bookTrigger.focus();
    bookTrigger = null;
  }

  function dismissBookModal(restoreFocus) {
    if (modal.hidden) return;
    modal.hidden = true;
    if (restoreFocus && bookTrigger && typeof bookTrigger.focus === 'function') {
      bookTrigger.focus();
    }
    bookTrigger = null;
    var readerLink = byId('reader-link');
    if (readerLink && typeof readerLink.removeAttribute === 'function') {
      readerLink.removeAttribute('href');
    }
  }

  function cancelCovers() {
    for (var i = 0; i < tiles.length; i++) {
      var cover = tiles[i].cover;
      cover.cancelled = true;
      cancelCoverProbe(cover);
      cover.image.onload = cover.image.onerror = null;
    }
    coverWarmQueue.length = 0;
    coverWarmActive = 0;
  }

  function clearTiles() {
    cancelCovers();
    grid.textContent = '';
    tiles = [];
  }

  // Single e-ink cover URL entry point (?defer=1&placeholder=0&u=<uid>&v=<ver>, never appending _r=).
  // INVARIANT(§3.1)
  function coverFrame(itemID) {
    var resource = { series: 'series', book: 'books', collection: 'collections', readlist: 'readlists' }[kind];
    var url = '/api/v1/' + resource + '/' + itemID + '/thumbnail';
    var defer = kind === 'series' || kind === 'book';
    var ver = resolveCoverVersion();
    var params = 'placeholder=0' +
      (userID ? '&u=' + encodeURIComponent(userID) : '') +
      (ver ? '&v=' + encodeURIComponent(ver) : '');
    var deferredURL = url + '?defer=1&' + params;
    var frame = document.createElement('div');
    frame.className = 'tile-cover cover-empty';
    var image = document.createElement('img');
    image.alt = '';
    image.hidden = true;
    frame.appendChild(image);
    var cover = {
      frame: frame,
      image: image,
      defer: defer,
      deferredURL: deferredURL,
      retry: 0,
      timer: null,
      queued: false,
      xhr: null,
      applied: false,
      cancelled: false
    };
    cover.finish = function () {
      cancelCoverProbe(cover);
      cover.defer = false;
      cover.applied = false;
      drainCoverWarmQueue();
      image.src = url + '?' + params;
    };
    image.onload = function () {
      cancelCoverProbe(cover);
      cover.defer = false;
      if (image.naturalWidth > 0 && image.naturalHeight > 0) {
        sizeCover(image);
        frame.className = 'tile-cover';
        image.hidden = false;
      }
      image.onload = image.onerror = null;
      drainCoverWarmQueue();
    };
    image.onerror = function () {
      if (cover.cancelled || !cover.defer) {
        image.onload = image.onerror = null;
        return;
      }
      if (cover.applied) {
        cover.finish();
        return;
      }
      if (cover.timer || cover.queued || cover.xhr) return;
      if (cover.retry >= coverRetryDelays.length) {
        cover.finish();
        return;
      }
      var delay = coverRetryDelays[cover.retry];
      cover.retry++;
      scheduleCoverProbe(cover, delay);
    };
    image.src = defer ? deferredURL : url + '?' + params;
    return cover;
  }

  function sizeCover(image) {
    var scale = Math.min((tileLayout.width - 2) / image.naturalWidth,
      (tileLayout.height - 2) / image.naturalHeight);
    image.style.width = (image.naturalWidth * scale + 2) + 'px';
    image.style.height = (image.naturalHeight * scale + 2) + 'px';
  }

  function tile(item) {
    var link = document.createElement('a');
    var name = itemTitle(item);
    var note = '';
    var fullNote = '';
    var date = '';
    var completed = false;
    var isNonComicEPUB = false;
    var itemID = encodeURIComponent(item.id);
    if (kind === 'book') {
      var epubLayout = item.epubLayout || '';
      var isReflow = epubLayout === 'reflow';
      var isDRM = epubLayout === 'drm';
      isNonComicEPUB = isReflow || isDRM;
      var progress = item.readProgress;
      var resume = (progress && progress.page) || 1;
      var pages = item.media && item.media.pagesCount;
      if (isNonComicEPUB) {
        var epubBadge = isReflow ? 'EPUB · 文本' : 'EPUB · DRM';
        link.href = item.fileDownloadUrl || ('/api/v1/books/' + itemID + '/file');
        link.setAttribute('download', '');
        link.setAttribute('data-epub-layout', epubLayout);
        note = epubBadge;
        fullNote = epubBadge + ' · 下载 EPUB';
      } else {
        var seriesID = item && item.seriesId ? encodeURIComponent(item.seriesId) : '';
        link.href = seriesID
          ? '/reader/series/' + seriesID + '/book/' + itemID + '?page=' + resume
          : '/reader/book/' + itemID + '?page=' + resume;
        link.onclick = openBook;
        completed = !!(progress && progress.completed);
        note = completed ? '已读' : (progress ? resume + (pages ? '/' + pages : '页') : '未读');
        fullNote = progress && !completed ? '阅读中 · 第 ' + resume + (pages ? ' / ' + pages : '') + ' 页' : note;
      }
      if (section !== 'series' && item.seriesTitle) {
        if (item.seriesTitle !== name) name = item.seriesTitle + ' · ' + name;
      }
      if (section === 'history' && progress && progress.lastModified) {
        date = progress.lastModified.slice(0, 10);
        fullNote += ' · ' + date;
      }
    } else if (kind === 'series') {
      link.href = seriesURL(itemID);
      note = item.booksCount + '卷';
      fullNote = item.booksCount + ' 卷';
    } else {
      link.href = '/eink/' + section + '/' + itemID;
    }
    link.className = 'tile';
    link.title = name + (fullNote ? ' · ' + fullNote : '');
    link.setAttribute('aria-label', link.title);
    var cover = coverFrame(itemID);
    link.appendChild(cover.frame);
    var meta = document.createElement('div');
    meta.className = 'tile-meta';
    var label = document.createElement('strong');
    label.className = 'tile-title';
    label.textContent = name;
    meta.appendChild(label);
    var status;
    if (note) {
      status = document.createElement('span');
      status.className = isNonComicEPUB ? 'tile-status tile-status-epub' : 'tile-status';
      meta.appendChild(status);
    }
    link.appendChild(meta);
    return { link: link, cover: cover, status: status, note: note, date: date.slice(5), completed: completed };
  }

  function sizeTiles() {
    var width = tileLayout.width;
    var height = tileLayout.height;
    var cols = tileLayout.cols;
    var slack = tileLayout.slack;
    var left = Math.floor(slack / 2);
    for (var i = 0; i < tiles.length; i++) {
      var item = tiles[i];
      var tileStyle = item.link.style;
      tileStyle.width = width + 'px';
      tileStyle.height = (height + textHeight) + 'px';
      tileStyle.marginLeft = (i % cols ? tileGap : left) + 'px';
      tileStyle.marginRight = (i % cols === cols - 1 ? slack - left : 0) + 'px';
      tileStyle.marginTop = (i >= cols ? tileGap : 0) + 'px';
      item.cover.frame.style.width = width + 'px';
      item.cover.frame.style.height = height + 'px';
      if (!item.cover.image.hidden) sizeCover(item.cover.image);
      if (item.status) {
        item.status.textContent = item.note;
        if (item.date && width >= 130) item.status.textContent += ' · ' + item.date;
        else if (item.date && item.completed) item.status.textContent = item.date;
      }
    }
  }

  function render(items) {
    clearTiles();
    if (!items.length) {
      message('暂无内容');
      return;
    }
    var fragment = document.createDocumentFragment();
    for (var i = 0; i < items.length; i++) {
      var card = tile(items[i]);
      fragment.appendChild(card.link);
      tiles.push(card);
    }
    sizeTiles();
    grid.appendChild(fragment);
  }

  function updatePager() {
    var pages = Math.max(1, Math.ceil(total / pageSize));
    pageNumber.max = pages;
    pageNumber.value = page + 1;
    byId('page-count').textContent = '/ ' + pages + ' 页';
    previous.disabled = page <= 0;
    next.disabled = page >= pages - 1;
  }

  function load() {
    if (pending) pending.abort();
    grid.setAttribute('aria-busy', 'true');
    previous.disabled = true;
    next.disabled = true;
    message('正在加载…');
    var url = endpoint;
    var separator = url.indexOf('?') === -1 ? '?' : '&';
    url += separator + 'page=' + page + '&size=' + pageSize +
      (search ? '&search=' + encodeURIComponent(search) : '');
    pending = request('GET', url, null, function (status, data) {
      pending = null;
      grid.setAttribute('aria-busy', 'false');
      if (handleSession(status)) return;
      if (status !== 200 || !data) {
        total = 0;
        page = 0;
        updatePager();
        message('加载失败，请刷新重试');
        return;
      }
      total = data.totalElements;
      var last = Math.max(0, Math.ceil(total / pageSize) - 1);
      if (page > last) {
        page = last;
        rememberPage();
        load();
        return;
      }
      updatePager();
      render(data.content);
    });
  }

  function chooseLayout(width, height) {
    var short = window.innerHeight <= 370;
    // Keep covers readable as more columns fit, with a lower minimum on short screens.
    var preferredWidth = Math.min(width, short ? 84 : Math.min(128, Math.max(64, Math.floor(width / 4) + 1)));
    // A shallow grid can limit even a single row. Keep the column width requirement.
    var minWidth = Math.min(preferredWidth, 2 + Math.floor((height - textHeight - 2) * 7 / 10));
    var best;
    for (var rows = 1; rows <= (short ? 1 : 4); rows++) {
      var maxHeight = Math.floor((height + tileGap) / rows) - textHeight - tileGap;
      if (maxHeight < 4) break;
      for (var cols = 1; cols <= 8; cols++) {
        var maxWidth = Math.floor((width - (cols - 1) * tileGap) / cols);
        if (maxWidth < preferredWidth) break;
        // Apply the 7:10 aspect ratio to the area inside the 1px frame.
        var frameWidth = Math.min(maxWidth, 2 + Math.floor((maxHeight - 2) * 7 / 10));
        var frameHeight = Math.min(maxHeight, 2 + Math.round((frameWidth - 2) * 10 / 7));
        var size = cols * rows;
        if (frameWidth >= minWidth && (!best || size > best.size || (size === best.size && frameWidth > best.width))) {
          best = { cols: cols, width: frameWidth, height: frameHeight, size: size,
            slack: width - cols * frameWidth - (cols - 1) * tileGap };
        }
      }
    }
    return best;
  }

  function layout(resized) {
    window.clearTimeout(resizeTimer);
    resizeTimer = null;
    for (var i = 0; i < switchers.length; i++) {
      var group = switchers[i];
      group.links.hidden = !group.links.childNodes.length ||
        (group.select === librarySelect && window.innerWidth < 600);
      group.select.hidden = !group.links.hidden;
      if (!group.links.hidden && group.links.scrollWidth > group.links.clientWidth) {
        group.links.hidden = true;
        group.select.hidden = false;
      }
    }
    if (document.readyState && document.readyState !== 'complete' && typeof window.getComputedStyle === 'function') {
      var gridStyle = window.getComputedStyle(grid);
      if (gridStyle && gridStyle.overflow !== 'hidden') {
        grid.setAttribute('aria-busy', 'true');
        return;
      }
    }
    // clientHeight rounds up when a header row has a fractional line height.
    var bounds = grid.getBoundingClientRect();
    var gridWidth = Math.floor(bounds.right - bounds.left);
    var gridHeight = Math.floor(bounds.bottom - bounds.top);
    lastLayoutWidth = gridWidth;
    lastLayoutHeight = gridHeight;
    tileLayout = chooseLayout(gridWidth, gridHeight);
    if (!tileLayout) {
      if (pending) pending.abort();
      pending = null;
      pageSize = 0;
      previous.disabled = next.disabled = true;
      if (document.readyState && document.readyState !== 'complete') {
        grid.setAttribute('aria-busy', 'true');
        return;
      }
      clearTiles();
      grid.setAttribute('aria-busy', 'false');
      return;
    }
    var size = tileLayout.size;
    if (pageSize === size) {
      sizeTiles();
      if (resized) {
        for (var j = 0; j < tiles.length; j++) {
          var cover = tiles[j].cover;
          if (cover.timer || cover.queued || cover.xhr) cover.finish();
        }
      }
      return;
    }
    page = Math.floor(page * (pageSize || size) / size);
    if (pageSize) rememberPage();
    pageSize = size;
    load();
  }

  function rememberPage() {
    var params = [];
    if (continuing) params.push('view=continue');
    if (search) params.push('search=' + encodeURIComponent(search));
    listOptions(params, sort, merge);
    if (page > 0) params.push('page=' + (page + 1));
    window.history.replaceState(null, '', path + (params.length ? '?' + params.join('&') : ''));
  }

  function goTo(index) {
    if (!modal.hidden || pending || index === page || index < 0 || index >= Math.ceil(total / pageSize)) return;
    page = index;
    rememberPage();
    load();
  }

  window.__fk115EinkKey = function (action) {
    if (action === 'prev') goTo(page - 1);
    if (action === 'next') goTo(page + 1);
  };
  previous.onclick = function () { window.__fk115EinkKey('prev'); };
  next.onclick = function () { window.__fk115EinkKey('next'); };
  byId('jump').onsubmit = function (event) {
    event.preventDefault();
    goTo(Number(pageNumber.value) - 1);
  };
  byId('cancel').onclick = closeModal;
  document.addEventListener('keydown', function (event) {
    var key = event.key;
    if (!modal.hidden) {
      if (key === 'Escape' || event.keyCode === 27) {
        event.preventDefault();
        closeModal();
      } else if (key === 'Tab' || event.keyCode === 9) {
        event.preventDefault();
        (document.activeElement === byId('cancel') ? byId('reader-link') : byId('cancel')).focus();
      }
      return;
    }
    if (/^(INPUT|TEXTAREA|SELECT)$/.test(event.target.tagName) || event.altKey || event.ctrlKey || event.metaKey) return;
    if (key === 'ArrowLeft' || key === 'PageUp' || event.keyCode === 37 || event.keyCode === 33) {
      event.preventDefault();
      window.__fk115EinkKey('prev');
    }
    if (key === 'ArrowRight' || key === 'PageDown' || event.keyCode === 39 || event.keyCode === 34) {
      event.preventDefault();
      window.__fk115EinkKey('next');
    }
  });

  function scheduleLayout() {
    if (headerPending > 0 || initAborted) return;
    window.clearTimeout(resizeTimer);
    resizeTimer = window.setTimeout(function () { layout(true); }, 80);
  }
  window.addEventListener('resize', scheduleLayout);
  window.addEventListener('orientationchange', scheduleLayout);
  window.addEventListener('load', function () {
    if (headerPending === 0 && !initAborted) layout();
  });
  if (typeof window.ResizeObserver === 'function' && grid) {
    gridResizeObserver = new window.ResizeObserver(function () {
      if (headerPending > 0 || initAborted) return;
      var bounds = grid.getBoundingClientRect();
      var width = Math.floor(bounds.right - bounds.left);
      var height = Math.floor(bounds.bottom - bounds.top);
      if (width === lastLayoutWidth && height === lastLayoutHeight) return;
      scheduleLayout();
    });
    gridResizeObserver.observe(grid);
  }
  window.addEventListener('pagehide', function () {
    window.clearTimeout(resizeTimer);
    resizeTimer = null;
    if (gridResizeObserver) gridResizeObserver.disconnect();
    cancelCovers();
    dismissBookModal(false);
  });
  window.addEventListener('pageshow', function (event) {
    dismissBookModal(true);
    if (event.persisted) {
      if (gridResizeObserver) gridResizeObserver.observe(grid);
      if (headerPending === 0 && !initAborted) {
        var prevSize = pageSize;
        layout();
        if (tileLayout && pageSize === prevSize) load();
      }
    }
  });
  if (headerPending === 0) layout();
}());
