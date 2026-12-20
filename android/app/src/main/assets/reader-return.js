(function () {
    // Strictly ES5 syntax for Android 6 WebView; yields immediately when the SPA
    // registers window.__mangaalphaOnReaderReturn so reader-return never double-runs.
    // INVARIANT(§6.6)
    function hasNativeReaderReturnHandler() {
        if (typeof window.__mangaalphaOnReaderReturn === 'function') return true;
        var root = typeof document !== 'undefined' ? document.documentElement : null;
        return Boolean(root && typeof root.getAttribute === 'function' && (
            root.getAttribute('data-reader-return-native') === '1' ||
            root.getAttribute('data-mangaalpha-reader-return') === 'native'
        ));
    }

    if (window.__mangaAlphaReaderReturn || hasNativeReaderReturnHandler()) return;
    window.__mangaAlphaReaderReturn = true;

    function hasOwn(obj, key) {
        return Object.prototype.hasOwnProperty.call(obj, key);
    }

    function copyHeaders(headers, extraKey, extraValue) {
        var out = {};
        if (headers) {
            for (var key in headers) {
                if (hasOwn(headers, key)) out[key] = headers[key];
            }
        }
        if (extraKey) out[extraKey] = extraValue;
        return out;
    }

    function isNodeConnected(el) {
        if (!el) return false;
        if (typeof el.isConnected === 'boolean') return el.isConnected;
        var root = typeof document !== 'undefined' ? document.documentElement : null;
        return Boolean(root && typeof root.contains === 'function' && root.contains(el));
    }

    function setOnlyChild(parent, child) {
        if (!parent) return;
        while (parent.firstChild) {
            parent.removeChild(parent.firstChild);
        }
        if (child) {
            parent.appendChild(child);
        }
    }

    function matchesSelector(el, selector) {
        if (!el) return false;
        var fn = el.matches || el.webkitMatchesSelector || el.msMatchesSelector;
        return typeof fn === 'function' ? fn.call(el, selector) : false;
    }

    function node(tag, className, text) {
        var element = document.createElement(tag);
        element.className = className;
        element.textContent = text == null ? '' : String(text);
        return element;
    }

    function badgeText(page, total) {
        return '第 ' + page + (total > 0 ? (' / ' + total) : '') + ' 页';
    }

    function isCompleted(update) {
        return update.completed != null ? Boolean(update.completed) : (update.page >= update.total);
    }

    function hasQueryParam(search, name) {
        if (!search) return false;
        var raw = search.charAt(0) === '?' ? search.slice(1) : search;
        if (!raw) return false;
        var parts = raw.split('&');
        for (var i = 0; i < parts.length; i++) {
            if (!parts[i]) continue;
            var eq = parts[i].indexOf('=');
            var key = eq >= 0 ? parts[i].slice(0, eq) : parts[i];
            try {
                key = decodeURIComponent(key.replace(/\+/g, ' '));
            } catch (err) {
                // ignore malformed escape
            }
            if (key === name) return true;
        }
        return false;
    }

    function setQueryParam(search, name, value) {
        var raw = search ? (search.charAt(0) === '?' ? search.slice(1) : search) : '';
        var parts = raw ? raw.split('&') : [];
        var encodedPair = encodeURIComponent(name) + '=' + encodeURIComponent(String(value));
        var out = [];
        var replaced = false;
        for (var i = 0; i < parts.length; i++) {
            if (!parts[i]) continue;
            var eq = parts[i].indexOf('=');
            var key = eq >= 0 ? parts[i].slice(0, eq) : parts[i];
            try {
                key = decodeURIComponent(key.replace(/\+/g, ' '));
            } catch (err) {
                // ignore malformed escape
            }
            if (key === name) {
                if (!replaced) {
                    out.push(encodedPair);
                    replaced = true;
                }
                continue;
            }
            out.push(parts[i]);
        }
        if (!replaced) {
            out.push(encodedPair);
        }
        return '?' + out.join('&');
    }

    function readCoverVersion(userId) {
        if (!userId) return '';
        try {
            var raw = localStorage.getItem('fk115_cover_ver_' + userId);
            return raw == null ? '' : String(raw).trim();
        } catch (err) {
            return '';
        }
    }

    function buildSeriesThumbnailUrl(seriesId, userId) {
        var ver = readCoverVersion(userId);
        return '/api/v1/series/' + seriesId + '/thumbnail?u=' + encodeURIComponent(userId) +
            (ver ? '&v=' + encodeURIComponent(ver) : '') +
            '&defer=1&placeholder=1';
    }

    function replaceMarkAction(container, update, headers) {
        var button = container.querySelector(
            '[data-book-read], [data-book-unread], #bk-mark-read, #bk-mark-unread'
        );
        if (!button) return;
        var completed = isCompleted(update);
        var wasCompleted = button.hasAttribute('data-book-unread') || button.id === 'bk-mark-unread';
        if (completed === wasCompleted) return;
        var next = button.cloneNode(false);
        if (button.id) next.id = completed ? 'bk-mark-unread' : 'bk-mark-read';
        if (!button.id) {
            next.removeAttribute(completed ? 'data-book-read' : 'data-book-unread');
            next.setAttribute(completed ? 'data-book-unread' : 'data-book-read', update.bookId);
        }
        next.textContent = completed ? '标为未读' : '标为已读';
        next.addEventListener('click', function () {
            if (typeof fetch !== 'function') return;
            var url = '/api/v1/books/' + encodeURIComponent(update.bookId) + '/read-progress';
            next.disabled = true;
            var options = completed
                ? {method: 'DELETE', headers: copyHeaders(headers)}
                : {
                    method: 'PATCH',
                    headers: copyHeaders(headers, 'Content-Type', 'application/json'),
                    body: JSON.stringify({completed: true})
                };
            fetch(url, options).then(function (response) {
                if (response && response.ok && isNodeConnected(next)) {
                    window.dispatchEvent(new PopStateEvent('popstate'));
                }
                next.disabled = false;
            }, function () {
                next.disabled = false;
            });
        });
        if (button.parentNode && typeof button.parentNode.replaceChild === 'function') {
            button.parentNode.replaceChild(next, button);
        }
    }

    function refreshVisibleBooks(updates, headers) {
        var links = document.querySelectorAll('a[href^="/reader/series/"]');
        for (var i = 0; i < links.length; i++) {
            var link = links[i];
            var url;
            try {
                url = new URL(link.href);
            } catch (err) {
                continue;
            }
            var match = url.pathname.match(/^\/reader\/series\/[^/]+\/book\/([A-Za-z0-9_-]+)\/?$/);
            var id = match ? match[1] : null;
            var update = (id && hasOwn(updates, id)) ? updates[id] : null;
            var hasIncognito = url.searchParams
                ? url.searchParams.has('incognito')
                : hasQueryParam(url.search, 'incognito');
            if (!update || hasIncognito) continue;
            var page = update.page;
            var total = update.total;
            var done = isCompleted(update);
            var progress = badgeText(page, total);
            var nextPage = done ? '1' : String(page);
            var nextSearch;
            if (url.searchParams) {
                url.searchParams.set('page', nextPage);
                nextSearch = url.search;
            } else {
                nextSearch = setQueryParam(url.search, 'page', nextPage);
            }
            link.href = url.pathname + nextSearch + url.hash;
            var row = typeof link.closest === 'function'
                ? link.closest('[data-book-row], [data-book-card], .detail-hero, .history-main, .history-sub-item')
                : null;
            if (matchesSelector(row, '[data-book-row]')) {
                var rowBadge = row.querySelector('.volume-meta .badge');
                if (rowBadge) {
                    rowBadge.className = done ? 'badge badge-success' : 'badge badge-accent';
                    rowBadge.textContent = done ? '已读' : progress;
                }
                link.textContent = done ? '阅读' : '继续读';
                replaceMarkAction(row, update, headers);
            } else if (matchesSelector(row, '[data-book-card]')) {
                var cover = row.querySelector('.poster-thumb');
                if (cover) {
                    var cardBadge = cover.querySelector('.poster-badge-top-right') || cover.appendChild(node('span', '', ''));
                    cardBadge.className = 'poster-badge-top-right' + (done ? ' is-read' : '');
                    cardBadge.textContent = done ? '已读' : (page + '/' + total);
                    var bar = cover.querySelector('.poster-progress-bar span');
                    if (!bar) {
                        bar = node('span', '', '');
                        cover.appendChild(node('div', 'poster-progress-bar', '')).appendChild(bar);
                    }
                    var pct = total > 0 ? Math.min(100, Math.round(page * 100 / total)) : 0;
                    bar.style.width = pct + '%';
                }
                link.textContent = done ? '阅读' : '继续读';
                replaceMarkAction(row, update, headers);
            } else if (matchesSelector(row, '.history-main, .history-sub-item')) {
                var histBadge = row.querySelector('.badge-accent, .badge-success');
                if (histBadge) {
                    histBadge.className = done ? 'badge badge-success' : 'badge badge-accent';
                    histBadge.textContent = done ? '已读完' : progress;
                }
            } else if (matchesSelector(row, '.detail-hero') && matchesSelector(link, '.detail-cta > a') &&
                row.querySelector('#book-cover-img')) {
                link.textContent = done ? '▶ 立即在线阅读' : ('▶ 继续阅读（第 ' + page + ' 页）');
                var detailBadges = row.querySelector('.detail-badges');
                if (detailBadges) {
                    var badgeItems = detailBadges.querySelectorAll('.badge');
                    var detailBadge = null;
                    for (var j = 0; j < badgeItems.length; j++) {
                        if (/^(已读完|第 \d.*页|阅读至第)/.test(badgeItems[j].textContent.trim())) {
                            detailBadge = badgeItems[j];
                            break;
                        }
                    }
                    if (!detailBadge) {
                        detailBadge = detailBadges.appendChild(node('span', '', ''));
                    }
                    detailBadge.className = done ? 'badge badge-success' : 'badge badge-accent';
                    detailBadge.textContent = done ? '已读完' : progress;
                }
                replaceMarkAction(row, update, headers);
            }
        }
    }

    function refreshContinue(userId, headers) {
        if (hasNativeReaderReturnHandler()) return;
        if (typeof fetch !== 'function') return;
        var target = document.getElementById('home-continue');
        if (!target || location.pathname !== '/') return;
        var raw = localStorage.getItem('fk115_display.' + userId + '.homeContinueSize');
        var size = raw == null ? 8 : Math.max(0, Math.min(24, Number(raw)));
        if (!size) return;
        var merge = localStorage.getItem('fk115_merge_bangumi') === '1' ? 1 : 0;
        fetch('/admin/api/bookshelf/continue-reading?size=' + size + '&merge_bangumi=' + merge, {headers: headers})
            .then(function (response) {
                if (!response || !response.ok) return null;
                return response.json();
            })
            .then(function (payload) {
                if (!payload) return;
                var content = payload.content;
                if (hasNativeReaderReturnHandler() || !isNodeConnected(target) || location.pathname !== '/') return;
                if (!content || !content.length) {
                    setOnlyChild(target, null);
                    return;
                }
                var section = node('section', 'section-block', '');
                var heading = node('div', 'section-head', '');
                heading.appendChild(node('h2', '', '继续阅读'));
                var cards = node('div', 'continue-grid', '');
                section.appendChild(heading);
                section.appendChild(cards);
                for (var i = 0; i < content.length; i++) {
                    var group = content[i];
                    var book = (group && group.primary) ? group.primary : group;
                    if (!book || !book.id || !book.seriesId) continue;
                    var seriesId = encodeURIComponent(book.seriesId);
                    var page = (book.readProgress && book.readProgress.page) ? book.readProgress.page : 1;
                    var seriesUrl = '/series/' + seriesId +
                        (group.mergedByBangumi && group.bgmSubjectId ? '?versions=1' : '');
                    var seriesTitle = book.seriesTitle || book.name || '未命名';
                    var cover = node('a', '', '');
                    cover.href = seriesUrl;
                    cover.setAttribute('data-nav', '');
                    var image = node('img', '', '');
                    image.src = buildSeriesThumbnailUrl(seriesId, userId);
                    image.alt = '';
                    image.loading = 'lazy';
                    cover.appendChild(image);

                    var info = node('div', 'continue-info', '');
                    var series = node('a', 'continue-series', seriesTitle);
                    series.href = seriesUrl;
                    series.title = seriesTitle;
                    series.setAttribute('data-nav', '');
                    var volumeTitle = (book.metadata && book.metadata.title) ? book.metadata.title : book.name;
                    var volume = node('div', 'continue-book', volumeTitle);
                    volume.title = volume.textContent;
                    var badges = node('div', 'continue-badges', '');
                    var pagesCount = (book.media && book.media.pagesCount) ? book.media.pagesCount : 0;
                    badges.appendChild(node('span', 'badge badge-accent', badgeText(page, pagesCount)));
                    if (group.otherInProgressCount > 0) {
                        badges.appendChild(node('span', 'badge', '另有 ' + group.otherInProgressCount + ' 卷在读'));
                    }
                    info.appendChild(series);
                    info.appendChild(volume);
                    info.appendChild(badges);

                    var read = node('a', 'btn btn-primary btn-sm', '继续读');
                    read.href = '/reader/series/' + seriesId + '/book/' + encodeURIComponent(book.id) + '?page=' + page;
                    var card = node('div', 'continue-card', '');
                    card.appendChild(cover);
                    card.appendChild(info);
                    card.appendChild(read);
                    cards.appendChild(card);
                }
                setOnlyChild(target, section);
            }, function () {});
    }

    window.addEventListener('mangaalpha:reader-return', function (event) {
        if (hasNativeReaderReturnHandler()) return;
        var detail = (event && event.detail) ? event.detail : {};
        var userId = detail.userId;
        var progress = detail.progress;
        if (!userId || !Array.isArray(progress) || !progress.length) return;
        var updates = {};
        for (var i = 0; i < progress.length; i++) {
            var entry = progress[i];
            if (entry && entry.bookId) {
                updates[entry.bookId] = entry;
            }
        }
        var headers = {'X-FK115-User-Id': userId, 'X-FK115-UI': '1'};
        refreshVisibleBooks(updates, headers);
        refreshContinue(userId, headers);
    });
})();
