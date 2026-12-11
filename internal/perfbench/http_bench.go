package perfbench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	pagecache "github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

type HTTPReport struct {
	Scale   string       `json:"scale"`
	Seed    int64        `json:"seed"`
	Rounds  int          `json:"rounds"`
	Results []HTTPResult `json:"results"`
}

type HTTPResult struct {
	Scenario     string      `json:"scenario"`
	Case         string      `json:"case"`
	Paths        []string    `json:"paths"`
	Analyze      bool        `json:"analyze"`
	CacheState   string      `json:"cacheState"`
	Samples      int         `json:"samples"`
	P50MS        float64     `json:"p50Ms"`
	P95MS        float64     `json:"p95Ms"`
	P99MS        float64     `json:"p99Ms"`
	MaxMS        float64     `json:"maxMs"`
	AverageBytes float64     `json:"averageBytes"`
	StatusCodes  map[int]int `json:"statusCodes"`
}

type httpCase struct {
	scenario, name string
	paths          []string
	archiveID      string
	kind           requestKind
	reader         bool
}

type requestKind uint8

const (
	metadataRequest requestKind = iota
	archiveIndex
	originalPage
	lowBandwidthPage
)

func httpCases(s Slots) []httpCase {
	cases := []httpCase{
		{scenario: "admin", name: "status", paths: []string{"/admin/api/status"}},
		{scenario: "admin", name: "cache", paths: []string{"/admin/api/cache"}},
		{scenario: "admin", name: "libraries", paths: []string{"/admin/api/libraries"}},
		{scenario: "admin", name: "jobs", paths: []string{"/admin/api/scans?limit=25"}},
		{scenario: "library", name: "libraries", paths: []string{"/api/v1/libraries"}},
		{scenario: "library", name: "home", paths: []string{"/"}},
		{scenario: "library", name: "home-continue", paths: []string{"/admin/api/bookshelf/continue-reading?size=12&merge_bangumi=1"}, reader: true},
		{scenario: "library", name: "home-updated", paths: []string{"/admin/api/bookshelf/series?merge_bangumi=1&sort=lastModifiedDate,desc&size=26"}},
		{scenario: "library", name: "home-added", paths: []string{"/admin/api/bookshelf/series?merge_bangumi=1&sort=createdDate,desc&size=20"}},
		{scenario: "library", name: "history-deep", paths: []string{"/admin/api/bookshelf/history?page=2&size=12"}, reader: true},
		{scenario: "library", name: "main", paths: []string{"/api/v1/series?size=60&library_id=" + s.MainLibraryID}},
		{scenario: "library", name: "all", paths: []string{"/api/v1/series?size=60"}},
		{scenario: "library", name: "merged", paths: []string{"/admin/api/bookshelf/series?merge_bangumi=1&size=60"}},
		{scenario: "library", name: "deep-90", paths: []string{"/api/v1/series?size=60&page=" + strconv.Itoa(s.DeepPage)}},
		{scenario: "library", name: "common-tag", paths: []string{"/api/v1/series?size=60&tag=" + url.QueryEscape(s.CommonTag)}},
		{scenario: "library", name: "rare-tag", paths: []string{"/api/v1/series?size=60&tag=" + url.QueryEscape(s.RareTag)}},
		{scenario: "library", name: "fts-chinese", paths: []string{"/api/v1/series?size=60&search=" + url.QueryEscape(s.FTSQuery)}},
		{scenario: "library", name: "fts-latin", paths: []string{"/api/v1/series?size=60&search=" + url.QueryEscape(ftsLatin)}},
	}
	for _, item := range []struct{ name, id string }{
		{"big", s.BigSeriesID}, {"monster", s.MonsterSeriesID}, {"median", s.MedianSeriesID},
		{"oneshot", s.OneshotSeriesID}, {"union", s.UnionSeriesID}, {"duplicate-bangumi", s.DupBgmSeriesID},
	} {
		detail := "/admin/api/series/" + item.id + "/detail?booksLimit=60&includeMaint=0"
		booksOnly := detail + "&booksOnly=1"
		if item.name == "big" || item.name == "monster" {
			booksOnly += "&booksOffset=60"
		}
		cases = append(cases,
			httpCase{scenario: "series", name: item.name + "-detail", paths: []string{detail}},
			httpCase{scenario: "series", name: item.name + "-books-only", paths: []string{booksOnly}},
			httpCase{scenario: "series", name: item.name + "-versions", paths: []string{"/admin/api/bookshelf/series/" + item.id + "/versions"}},
		)
	}
	for _, item := range []struct{ name, id string }{
		{"first", s.FirstBookID}, {"middle", s.MidBookID}, {"last", s.LastBookID}, {"union", s.UnionBookID},
	} {
		cases = append(cases, httpCase{scenario: "book", name: item.name + "-detail", paths: []string{"/admin/api/books/" + item.id + "/detail"}})
	}
	cbz, pdf, enc := s.SyntheticCBZBookID, s.SyntheticPDFBookID, s.SyntheticEncBookID
	return append(cases,
		readingCase("cbz-index", cbz, archiveIndex, 0, 0),
		readingCase("cbz-page-1-original", cbz, originalPage, 1, 1),
		readingCase("cbz-page-1-low-bandwidth", cbz, lowBandwidthPage, 1, 1),
		readingCase("cbz-pages-2-11-original", cbz, originalPage, 2, 11),
		readingCase("cbz-pages-2-11-low-bandwidth", cbz, lowBandwidthPage, 2, 11),
		readingCase("pdf-index", pdf, archiveIndex, 0, 0),
		readingCase("pdf-pages-1-12", pdf, originalPage, 1, 12),
		readingCase("encrypted-cbz-index", enc, archiveIndex, 0, 0),
		readingCase("encrypted-cbz-page-1", enc, originalPage, 1, 1),
	)
}

func readingCase(name, id string, kind requestKind, first, last int) httpCase {
	base := "/api/v1/books/" + id + "/pages"
	test := httpCase{scenario: "reading", name: name, archiveID: id, kind: kind}
	if kind == archiveIndex {
		test.paths = []string{base}
		return test
	}
	for i := first; i <= last; i++ {
		path := base + "/" + strconv.Itoa(i)
		if kind == lowBandwidthPage {
			path += "?low_bw=1"
		} else {
			path += "/raw"
		}
		test.paths = append(test.paths, path)
	}
	return test
}

type benchServer struct {
	testServer    *httptest.Server
	server        *httpserver.Server
	store         *database.Store
	cache         *pagecache.Manager
	thumbs        *thumbnail.Service
	admin, reader *http.Client
}

func openBenchServer(ctx context.Context, dir string, m Manifest) (*benchServer, func(), error) {
	dataDir := filepath.Join(dir, m.DataDir)
	store, err := database.Open(dbPath(dir))
	if err != nil {
		return nil, nil, err
	}
	cache, err := pagecache.New(store, filepath.Join(dataDir, "cache"))
	if err != nil {
		store.Close()
		return nil, nil, err
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	thumbs, err := thumbnail.NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, logger)
	if err != nil {
		store.Close()
		return nil, nil, err
	}
	dav := webdav.NewManager()
	archives := archive.NewServiceWithWebDAV(store, nil, dav, cache, logger)
	scans := scanner.NewWithWebDAV(store, nil, dav, logger)
	s := httpserver.New(store, nil, scans, cache, archives, thumbs, nil, nil,
		httpserver.RuntimeInfo{DataDir: dataDir, Host: "127.0.0.1"}, logger).WithServices(dav, nil)
	// The production router runs over an actual TCP listener. Scheduled work and
	// startup shelf prewarming are excluded so the measured routes control cache state.
	server := httptest.NewServer(s.Handler())
	cleanup := func() {
		s.CloseSSE()
		server.Close()
		scans.Close()
		archives.Close()
		store.Close()
	}
	b := &benchServer{testServer: server, server: s, store: store, cache: cache, thumbs: thumbs}
	b.admin, err = b.login(ctx, m.Credentials.Admin)
	if err == nil {
		b.reader, err = b.login(ctx, m.Credentials.Reader)
	}
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return b, cleanup, nil
}

func (b *benchServer) login(ctx context.Context, credential Credential) (*http.Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	client := *b.testServer.Client()
	client.Jar = jar
	client.Timeout = 90 * time.Second
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	body, err := json.Marshal(credential)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.testServer.URL+"/admin/api/auth/login", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", b.testServer.URL)
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	_, drainErr := io.Copy(io.Discard, res.Body)
	closeErr := res.Body.Close()
	if res.StatusCode != http.StatusOK || len(jar.Cookies(req.URL)) == 0 {
		return nil, fmt.Errorf("fixture login failed with HTTP %d", res.StatusCode)
	}
	return &client, errors.Join(drainErr, closeErr)
}

func (b *benchServer) request(ctx context.Context, path string, reader bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.testServer.URL+path, nil)
	if err != nil {
		return nil, err
	}
	// Measure application payload bytes with no HTTP compression negotiation.
	req.Header.Set("Accept-Encoding", "identity")
	client := b.admin
	if reader {
		client = b.reader
	}
	return client.Do(req)
}

type responseSample struct {
	duration   time.Duration
	size       int64
	status     int
	unexpected bool
}

func (b *benchServer) measure(ctx context.Context, c httpCase, path string) (responseSample, error) {
	start := time.Now()
	res, err := b.request(ctx, path, c.reader)
	if err != nil {
		return responseSample{}, err
	}
	size, err := io.Copy(io.Discard, res.Body)
	closeErr := res.Body.Close()
	ms := responseSample{duration: time.Since(start), size: size, status: res.StatusCode}
	low := res.Header.Get("X-FK115-Low-Bandwidth") == "1"
	ms.unexpected = res.StatusCode != http.StatusOK || (c.kind == lowBandwidthPage) != low
	return ms, errors.Join(err, closeErr)
}

func (b *benchServer) reset(ctx context.Context, c httpCase) error {
	switch c.kind {
	case archiveIndex:
		return b.store.DeleteArchiveIndex(ctx, c.archiveID)
	case originalPage, lowBandwidthPage:
		return b.cache.DeleteBookPages(ctx, []string{c.archiveID})
	default:
		// Invalidate in-memory results while preserving the OS and SQLite page caches.
		_, err := b.store.DB().ExecContext(ctx, "UPDATE shelf_revision SET catalog=catalog+1,progress=progress+1 WHERE id=1")
		b.store.InvalidateGlobalPerformance()
		b.server.InvalidateAdminCacheUsage()
		return err
	}
}

// RunHTTPBench benchmarks disposable copies in both planner states. The input
// must be a closed fixture generated by Generate.
func RunHTTPBench(ctx context.Context, fixtureDir string, rounds int) (HTTPReport, error) {
	if rounds < 1 {
		return HTTPReport{}, errors.New("HTTP rounds must be positive")
	}
	m, err := readManifest(fixtureDir)
	if err != nil {
		return HTTPReport{}, err
	}
	report := HTTPReport{Scale: m.Scale, Seed: m.Seed, Rounds: rounds}
	var validationErr error
	for _, analyze := range []bool{false, true} {
		err := withBenchCopy(ctx, fixtureDir, m, analyze, func(b *benchServer) error {
			for _, c := range httpCases(m.Slots) {
				for _, cold := range []bool{true, false} {
					if c.kind == originalPage || c.kind == lowBandwidthPage {
						// Page timings start after the page index exists.
						prime := readingCase(c.name, c.archiveID, archiveIndex, 0, 0)
						sample, err := b.measure(ctx, prime, prime.paths[0])
						if err != nil {
							return err
						}
						if sample.unexpected {
							return fmt.Errorf("%s index warmup: HTTP %d", c.name, sample.status)
						}
					}
					samples, err := measureRounds(ctx, b, c, cold, rounds)
					if err != nil {
						return fmt.Errorf("%s/%s: %w", c.scenario, c.name, err)
					}
					result, failures := summarize(c, analyze, cold, samples)
					report.Results = append(report.Results, result)
					if failures != 0 {
						validationErr = errors.Join(validationErr, fmt.Errorf("%s/%s: %d unexpected responses (%s, analyze=%t)", c.scenario, c.name, failures, result.CacheState, analyze))
					}
				}
			}
			return nil
		})
		if err != nil {
			return report, errors.Join(validationErr, err)
		}
	}
	return report, validationErr
}

func withBenchCopy(ctx context.Context, source string, m Manifest, analyze bool, use func(*benchServer) error) error {
	dir, err := os.MkdirTemp("", "mangaalpha-perf-http-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := copyFixture(ctx, source, dir); err != nil {
		return err
	}
	if err := configureOutput(ctx, dir, dir, Options{}, &m); err != nil {
		return err
	}
	if m.Analyze != analyze {
		db, err := sqlOpenFixture(dir)
		if err != nil {
			return err
		}
		query := "DROP TABLE IF EXISTS sqlite_stat1; DROP TABLE IF EXISTS sqlite_stat4"
		if analyze {
			query = "ANALYZE"
		}
		_, err = db.ExecContext(ctx, query)
		if err := errors.Join(err, db.Close()); err != nil {
			return err
		}
	}
	b, closeServer, err := openBenchServer(ctx, dir, m)
	if err != nil {
		return err
	}
	defer closeServer()
	return use(b)
}

func measureRounds(ctx context.Context, b *benchServer, c httpCase, cold bool, rounds int) ([]responseSample, error) {
	var samples []responseSample
	if !cold {
		for _, path := range c.paths {
			if _, err := b.measure(ctx, c, path); err != nil {
				return nil, err
			}
		}
	}
	for range rounds {
		if cold {
			if err := b.reset(ctx, c); err != nil {
				return nil, err
			}
		}
		for _, path := range c.paths {
			sample, err := b.measure(ctx, c, path)
			if err != nil {
				return nil, err
			}
			samples = append(samples, sample)
		}
	}
	return samples, nil
}

func summarize(c httpCase, analyze, cold bool, samples []responseSample) (HTTPResult, int) {
	state := "hot"
	if cold {
		state = "cold"
	}
	result := HTTPResult{
		Scenario: c.scenario, Case: c.name, Paths: c.paths, Analyze: analyze, CacheState: state,
		Samples: len(samples), StatusCodes: make(map[int]int),
	}
	durations := make([]time.Duration, len(samples))
	var bytes int64
	failures := 0
	for i, sample := range samples {
		durations[i] = sample.duration
		bytes += sample.size
		result.StatusCodes[sample.status]++
		if sample.unexpected {
			failures++
		}
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	p := func(q float64) float64 {
		return float64(durations[int(math.Ceil(q*float64(len(samples))))-1]) / float64(time.Millisecond)
	}
	result.P50MS, result.P95MS, result.P99MS, result.MaxMS = p(.5), p(.95), p(.99), p(1)
	result.AverageBytes = float64(bytes) / float64(len(samples))
	return result, failures
}

func (r HTTPReport) Markdown() string {
	var out strings.Builder
	fmt.Fprintf(&out, "# MangaAlpha synthetic HTTP benchmark\n\nScale `%s`, seed `%d`, %d rounds per case and state. Latencies include response body transfer over loopback.\n\n", r.Scale, r.Seed, r.Rounds)
	out.WriteString("Before each cold round, metadata cases invalidate shelf results, global performance statistics and admin cache usage. Reading cases remove the saved archive index or clear cached page variants. Hot samples follow a priming request for each path. OS and SQLite page caches stay in place.\n\n")
	out.WriteString("| Scenario | Case | ANALYZE | Cache | Requests | P50 ms | P95 ms | P99 ms | Max ms | Mean bytes | HTTP statuses |\n")
	out.WriteString("| --- | --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
	for _, row := range r.Results {
		statuses := make([]int, 0, len(row.StatusCodes))
		for status := range row.StatusCodes {
			statuses = append(statuses, status)
		}
		sort.Ints(statuses)
		codes := make([]string, 0, len(statuses))
		for _, status := range statuses {
			codes = append(codes, fmt.Sprintf("%d × %d", status, row.StatusCodes[status]))
		}
		fmt.Fprintf(&out, "| %s | %s | %t | %s | %d | %.3f | %.3f | %.3f | %.3f | %.0f | %s |\n",
			row.Scenario, row.Case, row.Analyze, row.CacheState, row.Samples, row.P50MS, row.P95MS, row.P99MS, row.MaxMS, row.AverageBytes, strings.Join(codes, ", "))
	}
	return out.String()
}
