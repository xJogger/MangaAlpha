package bangumi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestCoverTierContextAndURLUpgrade(t *testing.T) {
	if got := CoverTierFromContext(context.Background()); got != CoverTierCommon {
		t.Fatalf("default CoverTier = %q, want %q", got, CoverTierCommon)
	}
	if got := CoverTierFromContext(WithCoverTier(context.Background(), CoverTierLarge)); got != CoverTierLarge {
		t.Fatalf("WithCoverTier(large) = %q, want %q", got, CoverTierLarge)
	}
	if got := CoverTierFromContext(WithCoverTier(context.Background(), CoverTier("unknown"))); got != CoverTierCommon {
		t.Fatalf("WithCoverTier(unknown) = %q, want %q", got, CoverTierCommon)
	}

	for _, tc := range []struct {
		raw          string
		tier         CoverTier
		wantPrimary  string
		wantFallback string
	}{
		{
			raw:          "https://api.bgm.tv/v0/subjects/100/image?type=common",
			tier:         CoverTierCommon,
			wantPrimary:  "https://api.bgm.tv/v0/subjects/100/image?type=common",
			wantFallback: "https://api.bgm.tv/v0/subjects/100/image?type=common",
		},
		{
			raw:          "https://api.bgm.tv/v0/subjects/100/image?type=common",
			tier:         CoverTierLarge,
			wantPrimary:  "https://api.bgm.tv/v0/subjects/100/image?type=large",
			wantFallback: "https://api.bgm.tv/v0/subjects/100/image?type=common",
		},
		{
			raw:          "https://lain.bgm.tv/r/400/pic/cover/l/01/02/100_abc.jpg",
			tier:         CoverTierLarge,
			wantPrimary:  "https://lain.bgm.tv/r/800/pic/cover/l/01/02/100_abc.jpg",
			wantFallback: "https://lain.bgm.tv/r/400/pic/cover/l/01/02/100_abc.jpg",
		},
		{
			raw:          "https://lain.bgm.tv/pic/cover/c/01/02/100_abc.jpg",
			tier:         CoverTierLarge,
			wantPrimary:  "https://lain.bgm.tv/r/800/pic/cover/l/01/02/100_abc.jpg",
			wantFallback: "https://lain.bgm.tv/pic/cover/c/01/02/100_abc.jpg",
		},
		{
			raw:          "https://lain.bgm.tv/pic/cover/l/01/02/100_abc.jpg",
			tier:         CoverTierLarge,
			wantPrimary:  "https://lain.bgm.tv/r/800/pic/cover/l/01/02/100_abc.jpg",
			wantFallback: "https://lain.bgm.tv/pic/cover/l/01/02/100_abc.jpg",
		},
		{
			raw:          "https://evil.example.invalid/pic/cover/c/100.jpg",
			tier:         CoverTierLarge,
			wantPrimary:  "https://evil.example.invalid/pic/cover/c/100.jpg",
			wantFallback: "https://evil.example.invalid/pic/cover/c/100.jpg",
		},
	} {
		gotPrimary, gotFallback := UpgradeCoverURLForTier(tc.raw, 100, tc.tier)
		if gotPrimary != tc.wantPrimary || gotFallback != tc.wantFallback {
			t.Fatalf("UpgradeCoverURLForTier(%q, %q) = (%q, %q), want (%q, %q)",
				tc.raw, tc.tier, gotPrimary, gotFallback, tc.wantPrimary, tc.wantFallback)
		}
	}

	r800, ok := UpgradeLainLargeToR800("https://lain.bgm.tv/pic/cover/l/01/02/100_abc.jpg")
	if !ok || r800 != "https://lain.bgm.tv/r/800/pic/cover/l/01/02/100_abc.jpg" {
		t.Fatalf("UpgradeLainLargeToR800 = (%q, %v)", r800, ok)
	}
	if _, ok := UpgradeLainLargeToR800("https://evil.example.invalid/pic/cover/l/100.jpg"); ok {
		t.Fatal("UpgradeLainLargeToR800 must reject untrusted host")
	}
	if _, ok := UpgradeLainLargeToR800("https://lain.bgm.tv/pic/cover/c/100.jpg"); ok {
		t.Fatal("UpgradeLainLargeToR800 must only match /pic/cover/l/")
	}
	cands := ExpandCoverCandidatesForTier("https://lain.bgm.tv/pic/cover/c/01/02/100_abc.jpg", 100, CoverTierLarge)
	wantCands := []string{
		"https://lain.bgm.tv/r/800/pic/cover/l/01/02/100_abc.jpg",
		"https://lain.bgm.tv/pic/cover/l/01/02/100_abc.jpg",
		"https://lain.bgm.tv/pic/cover/c/01/02/100_abc.jpg",
	}
	if len(cands) != len(wantCands) || cands[0] != wantCands[0] || cands[1] != wantCands[1] || cands[2] != wantCands[2] {
		t.Fatalf("ExpandCoverCandidatesForTier = %v, want %v", cands, wantCands)
	}
}

type coverTierRoundTripper func(*http.Request) (*http.Response, error)

func (f coverTierRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLiveClientFetchCoverBytesHonorsCoverTierAndFallback(t *testing.T) {
	t.Run("anonymous_prefers_r800_then_raw_large_then_common", func(t *testing.T) {
		var requested []string
		client := NewLiveClient()
		client.http = &http.Client{
			Transport: coverTierRoundTripper(func(r *http.Request) (*http.Response, error) {
				requested = append(requested, r.URL.String())
				if r.URL.Path == "/v0/subjects/501" {
					nsfw := false
					body, _ := json.Marshal(map[string]any{
						"id":   501,
						"nsfw": nsfw,
						"images": map[string]string{
							"large":  "https://lain.bgm.tv/pic/cover/l/501.jpg",
							"common": "https://lain.bgm.tv/pic/cover/c/501.jpg",
						},
					})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
				}
				if r.URL.Path == "/r/800/pic/cover/l/501.jpg" || r.URL.Path == "/pic/cover/l/501.jpg" {
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				}
				if r.URL.Path == "/pic/cover/c/501.jpg" {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("common-fallback-bytes")), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}),
		}

		ctx := WithCoverTier(t.Context(), CoverTierLarge)
		got, err := client.FetchCoverBytes(ctx, "", 501)
		if err != nil || string(got) != "common-fallback-bytes" {
			t.Fatalf("FetchCoverBytes(r800->large->common fallback) = (%q, %v)", got, err)
		}
		wantOrder := []string{
			"https://api.bgm.tv/v0/subjects/501",
			"https://lain.bgm.tv/r/800/pic/cover/l/501.jpg",
			"https://lain.bgm.tv/pic/cover/l/501.jpg",
			"https://lain.bgm.tv/pic/cover/c/501.jpg",
		}
		if len(requested) != len(wantOrder) {
			t.Fatalf("unexpected request order: got=%v want=%v", requested, wantOrder)
		}
		for i, want := range wantOrder {
			if requested[i] != want {
				t.Fatalf("request[%d] = %q, want %q (all=%v)", i, requested[i], want, requested)
			}
		}
	})

	t.Run("nsfw_scope_upgrades_api_image_endpoint_to_large", func(t *testing.T) {
		var requested []string
		client := NewLiveClient()
		client.http = &http.Client{
			Transport: coverTierRoundTripper(func(r *http.Request) (*http.Response, error) {
				requested = append(requested, r.URL.String())
				if r.URL.String() == "https://api.bgm.tv/v0/subjects/502/image?type=large" {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("large-bytes")), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}),
		}
		ctx := database.WithUserScope(WithCoverTier(t.Context(), CoverTierLarge), database.UserScope{
			UserID: "admin", IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
		})
		got, err := client.FetchCoverBytes(ctx, "https://api.bgm.tv/v0/subjects/502/image?type=common", 502)
		if err != nil || string(got) != "large-bytes" {
			t.Fatalf("FetchCoverBytes(large) = (%q, %v)", got, err)
		}
		if len(requested) != 1 || requested[0] != "https://api.bgm.tv/v0/subjects/502/image?type=large" {
			t.Fatalf("unexpected requests: %v", requested)
		}
	})

	t.Run("nsfw_302_intercepts_to_r800_without_fetching_raw_large_and_strips_bearer", func(t *testing.T) {
		var requested []string
		client := NewLiveClient()
		client.readToken = func(context.Context) string { return "secret-token" }
		client.http = &http.Client{
			Transport: coverTierRoundTripper(func(r *http.Request) (*http.Response, error) {
				requested = append(requested, r.URL.String())
				switch r.URL.String() {
				case "https://api.bgm.tv/v0/subjects/601/image?type=large":
					if r.Header.Get("Authorization") != "Bearer secret-token" {
						t.Errorf("expected Bearer token on api.bgm.tv, got %q", r.Header.Get("Authorization"))
					}
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/ab/cd/601.jpg"}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				case "https://lain.bgm.tv/r/800/pic/cover/l/ab/cd/601.jpg":
					if r.Header.Get("Authorization") != "" {
						t.Errorf("Bearer token leaked to lain.bgm.tv: %q", r.Header.Get("Authorization"))
					}
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("r800-bytes")), Request: r}, nil
				case "https://lain.bgm.tv/pic/cover/l/ab/cd/601.jpg":
					t.Fatal("raw /pic/cover/l/ must NOT be downloaded when /r/800/ succeeds")
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}),
		}
		ctx := database.WithUserScope(WithCoverTier(t.Context(), CoverTierLarge), database.UserScope{
			UserID: "admin", IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
		})
		got, err := client.FetchCoverBytes(ctx, "", 601)
		if err != nil || string(got) != "r800-bytes" {
			t.Fatalf("FetchCoverBytes(302->r800) = (%q, %v)", got, err)
		}
		if len(requested) != 2 || requested[0] != "https://api.bgm.tv/v0/subjects/601/image?type=large" || requested[1] != "https://lain.bgm.tv/r/800/pic/cover/l/ab/cd/601.jpg" {
			t.Fatalf("unexpected request order: %v", requested)
		}
	})

	t.Run("nsfw_302_r800_404_falls_back_to_raw_large_then_common", func(t *testing.T) {
		var requested []string
		client := NewLiveClient()
		client.http = &http.Client{
			Transport: coverTierRoundTripper(func(r *http.Request) (*http.Response, error) {
				requested = append(requested, r.URL.String())
				switch r.URL.String() {
				case "https://api.bgm.tv/v0/subjects/602/image?type=large":
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/602.jpg"}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    r,
					}, nil
				case "https://lain.bgm.tv/r/800/pic/cover/l/602.jpg":
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				case "https://lain.bgm.tv/pic/cover/l/602.jpg":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("raw-large-fallback")), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}),
		}
		ctx := database.WithUserScope(WithCoverTier(t.Context(), CoverTierLarge), database.UserScope{
			UserID: "admin", IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
		})
		got, err := client.FetchCoverBytes(ctx, "", 602)
		if err != nil || string(got) != "raw-large-fallback" {
			t.Fatalf("FetchCoverBytes(r800 404->raw large) = (%q, %v)", got, err)
		}
		if len(requested) != 3 || requested[1] != "https://lain.bgm.tv/r/800/pic/cover/l/602.jpg" || requested[2] != "https://lain.bgm.tv/pic/cover/l/602.jpg" {
			t.Fatalf("unexpected request order: %v", requested)
		}
	})

	t.Run("nsfw_302_blocks_disallowed_ssrf_location", func(t *testing.T) {
		var requested []string
		client := NewLiveClient()
		client.http = &http.Client{
			Transport: coverTierRoundTripper(func(r *http.Request) (*http.Response, error) {
				requested = append(requested, r.URL.String())
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"https://evil.example.invalid/pic/cover/l/603.jpg"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    r,
				}, nil
			}),
		}
		ctx := database.WithUserScope(WithCoverTier(t.Context(), CoverTierLarge), database.UserScope{
			UserID: "admin", IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
		})
		_, err := client.FetchCoverBytes(ctx, "", 603)
		if err != ErrCoverUnavailable {
			t.Fatalf("expected ErrCoverUnavailable, got %v", err)
		}
		for _, u := range requested {
			if strings.Contains(u, "evil.example.invalid") {
				t.Fatalf("SSRF redirect target must never be requested: %v", requested)
			}
		}
	})

	t.Run("r800_415_500_and_subtimeout_fall_back_to_raw_large", func(t *testing.T) {
		ctx := database.WithUserScope(WithCoverTier(t.Context(), CoverTierLarge), database.UserScope{
			UserID: "admin", IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
		})

		// 1. /r/800/ returns 415 (resize worker unsupported format) -> immediate fallback to /pic/cover/l/.
		client415 := NewLiveClient()
		client415.coverRetryWaits = []time.Duration{}
		client415.http = &http.Client{
			Transport: coverTierRoundTripper(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case "https://api.bgm.tv/v0/subjects/604/image?type=large":
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/604.jpg"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				case "https://lain.bgm.tv/r/800/pic/cover/l/604.jpg":
					return &http.Response{StatusCode: http.StatusUnsupportedMediaType, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				case "https://lain.bgm.tv/pic/cover/l/604.jpg":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("raw-large-after-415")), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}),
		}
		if got, err := client415.FetchCoverBytes(ctx, "", 604); err != nil || string(got) != "raw-large-after-415" {
			t.Fatalf("FetchCoverBytes(r800 415->raw large) = (%q, %v)", got, err)
		}

		// 2. /r/800/ hangs past sub-timeout (30ms) while outer parent ctx remains alive -> falls back to /pic/cover/l/.
		clientTimeout := NewLiveClient()
		clientTimeout.r800Timeout = 30 * time.Millisecond
		clientTimeout.coverRetryWaits = []time.Duration{}
		clientTimeout.http = &http.Client{
			Transport: coverTierRoundTripper(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case "https://api.bgm.tv/v0/subjects/605/image?type=large":
					return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{"https://lain.bgm.tv/pic/cover/l/605.jpg"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				case "https://lain.bgm.tv/r/800/pic/cover/l/605.jpg":
					<-r.Context().Done()
					return nil, r.Context().Err()
				case "https://lain.bgm.tv/pic/cover/l/605.jpg":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("raw-large-after-subtimeout")), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}),
		}
		if got, err := clientTimeout.FetchCoverBytes(ctx, "", 605); err != nil || string(got) != "raw-large-after-subtimeout" {
			t.Fatalf("FetchCoverBytes(r800 subtimeout->raw large) = (%q, %v)", got, err)
		}

		// 3. Direct candidate expansion (anonymous item.Images.Large) when /r/800/ returns 500 -> falls back to /pic/cover/l/.
		clientAnon500 := NewLiveClient()
		clientAnon500.coverRetryWaits = []time.Duration{}
		clientAnon500.http = &http.Client{
			Transport: coverTierRoundTripper(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/v0/subjects/606":
					nsfw := false
					body, _ := json.Marshal(map[string]any{"id": 606, "nsfw": nsfw, "images": map[string]string{"large": "https://lain.bgm.tv/pic/cover/l/606.jpg", "common": "https://lain.bgm.tv/pic/cover/c/606.jpg"}})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
				case "/r/800/pic/cover/l/606.jpg":
					return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
				case "/pic/cover/l/606.jpg":
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("anon-raw-large-after-500")), Request: r}, nil
				}
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
			}),
		}
		if got, err := clientAnon500.FetchCoverBytes(WithCoverTier(t.Context(), CoverTierLarge), "", 606); err != nil || string(got) != "anon-raw-large-after-500" {
			t.Fatalf("FetchCoverBytes(anon r800 500->raw large) = (%q, %v)", got, err)
		}
	})
}
