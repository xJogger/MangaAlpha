package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type trackingReadCloser struct {
	reader io.Reader
	closed *atomic.Int32
}

func (r *trackingReadCloser) Read(p []byte) (int, error) {
	return r.reader.Read(p)
}

func (r *trackingReadCloser) Close() error {
	r.closed.Add(1)
	return nil
}

type errAfterBytesReader struct {
	prefix []byte
	read   bool
	err    error
}

func (r *errAfterBytesReader) Read(p []byte) (int, error) {
	if !r.read {
		r.read = true
		return copy(p, r.prefix), nil
	}
	return 0, r.err
}

func TestPublicBangumiCoverFetcherPoolsClientAndRebuildsOnProxyChange(t *testing.T) {
	bangumi.SetAllowLoopbackCoversForTest(true)
	t.Cleanup(func() { bangumi.SetAllowLoopbackCoversForTest(false) })

	var srvRequests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srvRequests.Add(1)
		if r.Header.Get("User-Agent") != "MangaAlpha" {
			t.Errorf("unexpected User-Agent %q", r.Header.Get("User-Agent"))
		}
		_, _ = w.Write([]byte("pooled-cover"))
	}))
	defer srv.Close()

	var newClients, dialCount atomic.Int32
	var created []*http.Client
	fetcher := &publicBangumiCoverFetcher{
		newClient: func(_ string) *http.Client {
			newClients.Add(1)
			tr := &http.Transport{
				DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
					dialCount.Add(1)
					return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, addr)
				},
				MaxIdleConns:    4,
				IdleConnTimeout: 30 * time.Second,
			}
			c := &http.Client{Timeout: 5 * time.Second, Transport: tr}
			created = append(created, c)
			return c
		},
		retryWaits: []time.Duration{time.Millisecond, time.Millisecond},
		wait:       func(context.Context, time.Duration) error { return nil },
	}
	defer fetcher.closeIdleConnections()

	ctx := t.Context()
	coverURL := srv.URL + "/pic/cover/c/1.jpg"
	for i := range 3 {
		got, err := fetcher.fetch(ctx, "http://127.0.0.1:18080", coverURL, 100)
		if err != nil || string(got) != "pooled-cover" {
			t.Fatalf("call %d: got=%q err=%v", i, got, err)
		}
	}
	if newClients.Load() != 1 || dialCount.Load() != 1 || srvRequests.Load() != 3 {
		t.Fatalf("expected 1 pooled client & 1 TCP dial for 3 requests, got clients=%d dials=%d reqs=%d",
			newClients.Load(), dialCount.Load(), srvRequests.Load())
	}

	// Switching proxy rebuilds client and closes idle connections on the previous client.
	got, err := fetcher.fetch(ctx, "http://127.0.0.1:18081", coverURL, 100)
	if err != nil || string(got) != "pooled-cover" {
		t.Fatalf("after proxy switch: got=%q err=%v", got, err)
	}
	if newClients.Load() != 2 || dialCount.Load() != 2 || len(created) != 2 {
		t.Fatalf("expected client rebuild on proxy change, got clients=%d dials=%d", newClients.Load(), dialCount.Load())
	}

	// Same new proxy reuses the second pooled client without extra dials.
	got, err = fetcher.fetch(ctx, " http://127.0.0.1:18081 ", coverURL, 100)
	if err != nil || string(got) != "pooled-cover" {
		t.Fatalf("repeat trimmed proxy: got=%q err=%v", got, err)
	}
	if newClients.Load() != 2 || dialCount.Load() != 2 || srvRequests.Load() != 5 {
		t.Fatalf("expected trimmed same proxy reuse, got clients=%d dials=%d reqs=%d",
			newClients.Load(), dialCount.Load(), srvRequests.Load())
	}
}

func TestPublicBangumiCoverFetcherTransientRetriesAndBodyClose(t *testing.T) {
	const coverURL = "https://lain.bgm.tv/pic/cover/c/100.jpg"

	for _, status := range []int{
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout,
		520, 522, 524,
	} {
		t.Run(fmt.Sprintf("http_%d_recovers", status), func(t *testing.T) {
			var attempts, closed atomic.Int32
			var waits []time.Duration
			fetcher := &publicBangumiCoverFetcher{
				newClient: func(string) *http.Client {
					return &http.Client{
						Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
							if r.Header.Get("User-Agent") != "MangaAlpha" {
								t.Errorf("missing User-Agent header")
							}
							n := attempts.Add(1)
							if n <= 2 {
								return &http.Response{
									StatusCode: status,
									Body:       &trackingReadCloser{reader: strings.NewReader("retry"), closed: &closed},
									Request:    r,
								}, nil
							}
							return &http.Response{
								StatusCode: http.StatusOK,
								Body:       &trackingReadCloser{reader: strings.NewReader("ok-cover"), closed: &closed},
								Request:    r,
							}, nil
						}),
					}
				},
				retryWaits: []time.Duration{250 * time.Millisecond, 600 * time.Millisecond},
				wait: func(_ context.Context, d time.Duration) error {
					waits = append(waits, d)
					return nil
				},
			}
			got, err := fetcher.fetch(t.Context(), "", coverURL, 100)
			if err != nil || string(got) != "ok-cover" {
				t.Fatalf("got=%q err=%v", got, err)
			}
			if attempts.Load() != 3 || closed.Load() != 3 || len(waits) != 2 ||
				waits[0] != 250*time.Millisecond || waits[1] != 600*time.Millisecond {
				t.Fatalf("attempts=%d closed=%d waits=%v", attempts.Load(), closed.Load(), waits)
			}
		})
	}

	t.Run("transport_and_body_read_errors_recover", func(t *testing.T) {
		var attempts, closed atomic.Int32
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						switch attempts.Add(1) {
						case 1:
							return nil, io.ErrUnexpectedEOF
						case 2:
							return &http.Response{
								StatusCode: http.StatusOK,
								Body:       &trackingReadCloser{reader: &errAfterBytesReader{prefix: []byte("partial"), err: io.ErrUnexpectedEOF}, closed: &closed},
								Request:    r,
							}, nil
						default:
							return &http.Response{
								StatusCode: http.StatusOK,
								Body:       &trackingReadCloser{reader: strings.NewReader("full-bytes"), closed: &closed},
								Request:    r,
							}, nil
						}
					}),
				}
			},
			retryWaits: []time.Duration{time.Millisecond, time.Millisecond},
			wait:       func(context.Context, time.Duration) error { return nil },
		}
		got, err := fetcher.fetch(t.Context(), "", coverURL, 100)
		if err != nil || string(got) != "full-bytes" || attempts.Load() != 3 || closed.Load() != 2 {
			t.Fatalf("got=%q err=%v attempts=%d closed=%d", got, err, attempts.Load(), closed.Load())
		}
	})

	t.Run("exhausted_503_returns_transient_error", func(t *testing.T) {
		var attempts, closed atomic.Int32
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						attempts.Add(1)
						return &http.Response{
							StatusCode: http.StatusServiceUnavailable,
							Body:       &trackingReadCloser{reader: strings.NewReader("busy"), closed: &closed},
							Request:    r,
						}, nil
					}),
				}
			},
			retryWaits: []time.Duration{time.Millisecond, time.Millisecond},
			wait:       func(context.Context, time.Duration) error { return nil },
		}
		_, err := fetcher.fetch(t.Context(), "", coverURL, 100)
		if err == nil || errors.Is(err, bangumi.ErrCoverUnavailable) || attempts.Load() != 3 || closed.Load() != 3 {
			t.Fatalf("expected non-permanent error after 3 attempts, got err=%v attempts=%d closed=%d",
				err, attempts.Load(), closed.Load())
		}
	})
}

func TestPublicBangumiCoverFetcherPermanentNoRetryAndCancel(t *testing.T) {
	const coverURL = "https://lain.bgm.tv/pic/cover/c/100.jpg"

	for _, status := range []int{http.StatusNoContent, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone} {
		t.Run(fmt.Sprintf("permanent_%d_no_retry", status), func(t *testing.T) {
			var attempts, closed atomic.Int32
			fetcher := &publicBangumiCoverFetcher{
				newClient: func(string) *http.Client {
					return &http.Client{
						Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
							attempts.Add(1)
							return &http.Response{
								StatusCode: status,
								Body:       &trackingReadCloser{reader: strings.NewReader(""), closed: &closed},
								Request:    r,
							}, nil
						}),
					}
				},
				retryWaits: []time.Duration{time.Millisecond, time.Millisecond},
				wait: func(context.Context, time.Duration) error {
					t.Fatal("permanent status must not wait for retry")
					return nil
				},
			}
			_, err := fetcher.fetch(t.Context(), "", coverURL, 100)
			if !errors.Is(err, bangumi.ErrCoverUnavailable) || attempts.Load() != 1 || closed.Load() != 1 {
				t.Fatalf("err=%v attempts=%d closed=%d", err, attempts.Load(), closed.Load())
			}
		})
	}

	t.Run("redirect_to_no_icon_subject_no_retry", func(t *testing.T) {
		var attempts atomic.Int32
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						attempts.Add(1)
						if r.URL.Host == "api.bgm.tv" {
							return &http.Response{
								StatusCode: http.StatusFound,
								Header:     http.Header{"Location": []string{"https://lain.bgm.tv/img/no_icon_subject.png"}},
								Body:       io.NopCloser(strings.NewReader("")),
								Request:    r,
							}, nil
						}
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader("placeholder")),
							Request:    r,
						}, nil
					}),
				}
			},
			retryWaits: []time.Duration{time.Millisecond, time.Millisecond},
			wait: func(context.Context, time.Duration) error {
				t.Fatal("no_icon_subject must not wait for retry")
				return nil
			},
		}
		_, err := fetcher.fetch(t.Context(), "", "", 100)
		if !errors.Is(err, bangumi.ErrCoverUnavailable) || attempts.Load() != 2 {
			t.Fatalf("err=%v attempts=%d", err, attempts.Load())
		}
	})

	t.Run("redirect_to_disallowed_domain_no_retry", func(t *testing.T) {
		var attempts atomic.Int32
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						attempts.Add(1)
						return &http.Response{
							StatusCode: http.StatusFound,
							Header:     http.Header{"Location": []string{"https://evil.example.invalid/cover.jpg"}},
							Body:       io.NopCloser(strings.NewReader("")),
							Request:    r,
						}, nil
					}),
				}
			},
			retryWaits: []time.Duration{time.Millisecond, time.Millisecond},
			wait: func(context.Context, time.Duration) error {
				t.Fatal("disallowed redirect must not wait for retry")
				return nil
			},
		}
		_, err := fetcher.fetch(t.Context(), "", coverURL, 100)
		if !errors.Is(err, bangumi.ErrCoverUnavailable) || attempts.Load() != 1 {
			t.Fatalf("err=%v attempts=%d", err, attempts.Load())
		}
	})

	t.Run("empty_and_oversized_body_no_retry", func(t *testing.T) {
		for _, body := range [][]byte{{}, bytes.Repeat([]byte("a"), (16<<20)+1)} {
			var attempts atomic.Int32
			fetcher := &publicBangumiCoverFetcher{
				newClient: func(string) *http.Client {
					return &http.Client{
						Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
							attempts.Add(1)
							return &http.Response{
								StatusCode: http.StatusOK,
								Body:       io.NopCloser(bytes.NewReader(body)),
								Request:    r,
							}, nil
						}),
					}
				},
				retryWaits: []time.Duration{time.Millisecond, time.Millisecond},
				wait: func(context.Context, time.Duration) error {
					t.Fatal("empty/oversized body must not wait for retry")
					return nil
				},
			}
			_, err := fetcher.fetch(t.Context(), "", coverURL, 100)
			if !errors.Is(err, bangumi.ErrCoverUnavailable) || attempts.Load() != 1 {
				t.Fatalf("len=%d err=%v attempts=%d", len(body), err, attempts.Load())
			}
		}
	})

	t.Run("context_cancelled_during_backoff", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		var attempts atomic.Int32
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						attempts.Add(1)
						return &http.Response{
							StatusCode: http.StatusBadGateway,
							Body:       io.NopCloser(strings.NewReader("")),
							Request:    r,
						}, nil
					}),
				}
			},
			retryWaits: []time.Duration{5 * time.Second, 5 * time.Second},
			wait: func(wCtx context.Context, d time.Duration) error {
				cancel()
				return waitPublicCoverRetry(wCtx, d)
			},
		}
		_, err := fetcher.fetch(ctx, "", coverURL, 100)
		if !errors.Is(err, context.Canceled) || attempts.Load() != 1 {
			t.Fatalf("err=%v attempts=%d", err, attempts.Load())
		}
	})
}

func TestPublicBangumiCoverFetcherSharesLiveClientTransportPool(t *testing.T) {
	live := bangumi.NewLiveClient()
	defer live.CloseIdleConnections()

	fetcher := newPublicBangumiCoverFetcherWithTransport(live.SharedTransport)
	defer fetcher.closeIdleConnections()

	c1 := fetcher.httpClient("")
	tr1, ok := c1.Transport.(*http.Transport)
	if !ok || tr1 == nil {
		t.Fatalf("expected *http.Transport, got %T", c1.Transport)
	}
	liveTr, err := live.SharedTransport("")
	if err != nil {
		t.Fatal(err)
	}
	if tr1 != liveTr {
		t.Fatal("publicBangumiCoverFetcher did not share LiveClient's underlying *http.Transport")
	}
	if tr1.MaxIdleConns != 64 || tr1.MaxIdleConnsPerHost != 16 || tr1.IdleConnTimeout != 90*time.Second {
		t.Fatalf("unexpected shared transport pool settings: MaxIdleConns=%d MaxIdleConnsPerHost=%d IdleConnTimeout=%v",
			tr1.MaxIdleConns, tr1.MaxIdleConnsPerHost, tr1.IdleConnTimeout)
	}

	// Switching proxy updates the shared transport and closes old idle connections.
	c2 := fetcher.httpClient("http://127.0.0.1:18089")
	tr2, ok := c2.Transport.(*http.Transport)
	if !ok || tr2 == nil || tr2 == tr1 {
		t.Fatalf("expected new *http.Transport on proxy switch, got %T same=%v", c2.Transport, tr2 == tr1)
	}
	liveTr2, err := live.SharedTransport("http://127.0.0.1:18089")
	if err != nil || liveTr2 != tr2 {
		t.Fatalf("LiveClient and publicBangumiCoverFetcher diverged after proxy switch: err=%v same=%v", err, liveTr2 == tr2)
	}
}

func TestPublicBangumiCoverFetcherIntercepts302ToR800AndFallsBack(t *testing.T) {
	t.Run("302_rewrites_to_r800_zero_raw_large_bytes_and_closes_body", func(t *testing.T) {
		var requested []string
		var redirectBodyClosed atomic.Int32
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						requested = append(requested, r.URL.String())
						switch r.URL.String() {
						case "https://api.bgm.tv/v0/subjects/701/image?type=large":
							return &http.Response{
								StatusCode: http.StatusFound,
								Header:     http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/11/22/701.jpg"}},
								Body:       &trackingReadCloser{reader: strings.NewReader(""), closed: &redirectBodyClosed},
								Request:    r,
							}, nil
						case "https://lain.bgm.tv/r/800/pic/cover/l/11/22/701.jpg":
							return &http.Response{
								StatusCode: http.StatusOK,
								Body:       io.NopCloser(strings.NewReader("r800-public-bytes")),
								Request:    r,
							}, nil
						case "https://lain.bgm.tv/pic/cover/l/11/22/701.jpg":
							t.Fatal("raw /pic/cover/l/ must NOT be downloaded when /r/800/ succeeds")
						}
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}),
				}
			},
			retryWaits: []time.Duration{time.Millisecond},
			wait:       func(context.Context, time.Duration) error { return nil },
		}

		ctx := bangumi.WithCoverTier(t.Context(), bangumi.CoverTierLarge)
		got, err := fetcher.fetch(ctx, "", "", 701)
		if err != nil || string(got) != "r800-public-bytes" {
			t.Fatalf("got=(%q, %v), want r800-public-bytes", got, err)
		}
		if redirectBodyClosed.Load() != 1 {
			t.Fatalf("redirectBodyClosed = %d, want 1", redirectBodyClosed.Load())
		}
		if len(requested) != 2 || requested[0] != "https://api.bgm.tv/v0/subjects/701/image?type=large" || requested[1] != "https://lain.bgm.tv/r/800/pic/cover/l/11/22/701.jpg" {
			t.Fatalf("unexpected request order: %v", requested)
		}
	})

	t.Run("r800_404_falls_back_to_raw_large_location", func(t *testing.T) {
		var requested []string
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						requested = append(requested, r.URL.String())
						switch r.URL.String() {
						case "https://api.bgm.tv/v0/subjects/702/image?type=large":
							return &http.Response{
								StatusCode: http.StatusFound,
								Header:     http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/702.jpg"}},
								Body:       io.NopCloser(strings.NewReader("")),
								Request:    r,
							}, nil
						case "https://lain.bgm.tv/r/800/pic/cover/l/702.jpg":
							return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						case "https://lain.bgm.tv/pic/cover/l/702.jpg":
							return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("raw-large-ok")), Request: r}, nil
						}
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}),
				}
			},
			retryWaits: []time.Duration{time.Millisecond},
			wait:       func(context.Context, time.Duration) error { return nil },
		}

		ctx := bangumi.WithCoverTier(t.Context(), bangumi.CoverTierLarge)
		got, err := fetcher.fetch(ctx, "", "", 702)
		if err != nil || string(got) != "raw-large-ok" {
			t.Fatalf("got=(%q, %v), want raw-large-ok", got, err)
		}
		if len(requested) != 3 || requested[1] != "https://lain.bgm.tv/r/800/pic/cover/l/702.jpg" || requested[2] != "https://lain.bgm.tv/pic/cover/l/702.jpg" {
			t.Fatalf("unexpected request order: %v", requested)
		}
	})

	t.Run("r800_and_raw_large_404_fall_back_to_common", func(t *testing.T) {
		var requested []string
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						requested = append(requested, r.URL.String())
						switch r.URL.String() {
						case "https://api.bgm.tv/v0/subjects/703/image?type=large":
							return &http.Response{
								StatusCode: http.StatusFound,
								Header:     http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/703.jpg"}},
								Body:       io.NopCloser(strings.NewReader("")),
								Request:    r,
							}, nil
						case "https://api.bgm.tv/v0/subjects/703/image?type=common":
							return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("common-ok")), Request: r}, nil
						}
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}),
				}
			},
			retryWaits: []time.Duration{time.Millisecond},
			wait:       func(context.Context, time.Duration) error { return nil },
		}

		ctx := bangumi.WithCoverTier(t.Context(), bangumi.CoverTierLarge)
		got, err := fetcher.fetch(ctx, "", "", 703)
		if err != nil || string(got) != "common-ok" {
			t.Fatalf("got=(%q, %v), want common-ok", got, err)
		}
		want := []string{
			"https://api.bgm.tv/v0/subjects/703/image?type=large",
			"https://lain.bgm.tv/r/800/pic/cover/l/703.jpg",
			"https://lain.bgm.tv/pic/cover/l/703.jpg",
			"https://api.bgm.tv/v0/subjects/703/image?type=common",
		}
		if len(requested) != len(want) {
			t.Fatalf("got=%v want=%v", requested, want)
		}
		for i := range want {
			if requested[i] != want[i] {
				t.Fatalf("requested[%d]=%q want=%q (all=%v)", i, requested[i], want[i], requested)
			}
		}
	})

	t.Run("302_ssrf_disallowed_and_no_icon_blocked_immediately", func(t *testing.T) {
		for _, badLoc := range []string{
			"https://evil.example.invalid/pic/cover/l/704.jpg",
			"https://lain.bgm.tv/img/no_icon_subject.png",
		} {
			var requested []string
			fetcher := &publicBangumiCoverFetcher{
				newClient: func(string) *http.Client {
					return &http.Client{
						Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
							requested = append(requested, r.URL.String())
							if r.URL.String() == "https://api.bgm.tv/v0/subjects/704/image?type=large" {
								return &http.Response{
									StatusCode: http.StatusFound,
									Header:     http.Header{"Location": []string{badLoc}},
									Body:       io.NopCloser(strings.NewReader("")),
									Request:    r,
								}, nil
							}
							return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						}),
					}
				},
				retryWaits: []time.Duration{time.Millisecond},
				wait: func(context.Context, time.Duration) error {
					t.Fatal("disallowed/no_icon 302 must not retry")
					return nil
				},
			}
			ctx := bangumi.WithCoverTier(t.Context(), bangumi.CoverTierLarge)
			_, err := fetcher.fetch(ctx, "", "", 704)
			if !errors.Is(err, bangumi.ErrCoverUnavailable) {
				t.Fatalf("badLoc=%q: got err=%v, want ErrCoverUnavailable", badLoc, err)
			}
			for _, u := range requested {
				if u == badLoc {
					t.Fatalf("must not fetch blocked 302 target %q (requested=%v)", badLoc, requested)
				}
			}
		}
	})

	t.Run("r800_415_502_and_subtimeout_fall_back_to_raw_large", func(t *testing.T) {
		ctx := bangumi.WithCoverTier(t.Context(), bangumi.CoverTierLarge)

		// 1. 302 -> /r/800/ returns HTTP 415 -> falls back immediately to /pic/cover/l/.
		fetcher415 := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						switch r.URL.String() {
						case "https://api.bgm.tv/v0/subjects/706/image?type=large":
							return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/706.jpg"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						case "https://lain.bgm.tv/r/800/pic/cover/l/706.jpg":
							return &http.Response{StatusCode: http.StatusUnsupportedMediaType, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						case "https://lain.bgm.tv/pic/cover/l/706.jpg":
							return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("public-raw-after-415")), Request: r}, nil
						}
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}),
				}
			},
			retryWaits: []time.Duration{},
			wait:       func(context.Context, time.Duration) error { return nil },
		}
		if got, err := fetcher415.fetch(ctx, "", "", 706); err != nil || string(got) != "public-raw-after-415" {
			t.Fatalf("fetch(r800 415->raw large) = (%q, %v)", got, err)
		}

		// 2. 302 -> /r/800/ hangs past sub-timeout (30ms) while parent ctx stays alive -> falls back to /pic/cover/l/.
		fetcherSubTimeout := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						switch r.URL.String() {
						case "https://api.bgm.tv/v0/subjects/707/image?type=large":
							return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/707.jpg"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						case "https://lain.bgm.tv/r/800/pic/cover/l/707.jpg":
							<-r.Context().Done()
							return nil, r.Context().Err()
						case "https://lain.bgm.tv/pic/cover/l/707.jpg":
							return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("public-raw-after-subtimeout")), Request: r}, nil
						}
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}),
				}
			},
			retryWaits:  []time.Duration{},
			wait:        func(context.Context, time.Duration) error { return nil },
			r800Timeout: 30 * time.Millisecond,
		}
		if got, err := fetcherSubTimeout.fetch(ctx, "", "", 707); err != nil || string(got) != "public-raw-after-subtimeout" {
			t.Fatalf("fetch(r800 subtimeout->raw large) = (%q, %v)", got, err)
		}

		// 3. Explicit CDN URL -> /r/800/ returns 502 -> falls back to /pic/cover/l/.
		fetcher502 := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						switch r.URL.String() {
						case "https://lain.bgm.tv/r/800/pic/cover/l/708.jpg":
							return &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						case "https://lain.bgm.tv/pic/cover/l/708.jpg":
							return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("public-explicit-raw-after-502")), Request: r}, nil
						}
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}),
				}
			},
			retryWaits: []time.Duration{},
			wait:       func(context.Context, time.Duration) error { return nil },
		}
		if got, err := fetcher502.fetch(ctx, "", "https://lain.bgm.tv/pic/cover/l/708.jpg", 708); err != nil || string(got) != "public-explicit-raw-after-502" {
			t.Fatalf("fetch(explicit r800 502->raw large) = (%q, %v)", got, err)
		}
	})
}
