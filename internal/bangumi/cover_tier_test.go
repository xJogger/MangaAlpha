package bangumi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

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
			wantPrimary:  "https://lain.bgm.tv/pic/cover/l/01/02/100_abc.jpg",
			wantFallback: "https://lain.bgm.tv/r/400/pic/cover/l/01/02/100_abc.jpg",
		},
		{
			raw:          "https://lain.bgm.tv/pic/cover/c/01/02/100_abc.jpg",
			tier:         CoverTierLarge,
			wantPrimary:  "https://lain.bgm.tv/pic/cover/l/01/02/100_abc.jpg",
			wantFallback: "https://lain.bgm.tv/pic/cover/c/01/02/100_abc.jpg",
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
}

type coverTierRoundTripper func(*http.Request) (*http.Response, error)

func (f coverTierRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLiveClientFetchCoverBytesHonorsCoverTierAndFallback(t *testing.T) {
	t.Run("anonymous_prefers_large_then_falls_back_to_common", func(t *testing.T) {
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
				if r.URL.Path == "/pic/cover/l/501.jpg" {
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
			t.Fatalf("FetchCoverBytes(large->common fallback) = (%q, %v)", got, err)
		}
		if len(requested) != 3 || requested[1] != "https://lain.bgm.tv/pic/cover/l/501.jpg" || requested[2] != "https://lain.bgm.tv/pic/cover/c/501.jpg" {
			t.Fatalf("unexpected request order: %v", requested)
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
}
