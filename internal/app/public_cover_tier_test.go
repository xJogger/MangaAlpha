package app

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
)

func TestPublicBangumiCoverFetcherCoverTierLargeAndFallback(t *testing.T) {
	t.Run("large_hits_type_large_directly", func(t *testing.T) {
		var seen []string
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						seen = append(seen, r.URL.String())
						if r.URL.String() == "https://api.bgm.tv/v0/subjects/701/image?type=large" {
							return &http.Response{
								StatusCode: http.StatusOK,
								Body:       io.NopCloser(strings.NewReader("public-large-cover")),
								Request:    r,
							}, nil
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
		if err != nil || string(got) != "public-large-cover" {
			t.Fatalf("fetch(large) = (%q, %v)", got, err)
		}
		if len(seen) != 1 || seen[0] != "https://api.bgm.tv/v0/subjects/701/image?type=large" {
			t.Fatalf("unexpected requests: %v", seen)
		}
	})

	t.Run("r800_and_large_404_fall_back_to_common", func(t *testing.T) {
		var seen []string
		fetcher := &publicBangumiCoverFetcher{
			newClient: func(string) *http.Client {
				return &http.Client{
					Transport: roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						seen = append(seen, r.URL.String())
						if r.URL.String() == "https://lain.bgm.tv/r/800/pic/cover/l/01/02/702.jpg" || r.URL.String() == "https://lain.bgm.tv/pic/cover/l/01/02/702.jpg" {
							return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
						}
						if r.URL.String() == "https://lain.bgm.tv/r/400/pic/cover/l/01/02/702.jpg" {
							return &http.Response{
								StatusCode: http.StatusOK,
								Body:       io.NopCloser(strings.NewReader("public-common-fallback")),
								Request:    r,
							}, nil
						}
						return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
					}),
				}
			},
			retryWaits: []time.Duration{time.Millisecond},
			wait:       func(context.Context, time.Duration) error { return nil },
		}
		ctx := bangumi.WithCoverTier(t.Context(), bangumi.CoverTierLarge)
		got, err := fetcher.fetch(ctx, "", "https://lain.bgm.tv/r/400/pic/cover/l/01/02/702.jpg", 702)
		if err != nil || string(got) != "public-common-fallback" {
			t.Fatalf("fetch(r800->large->common) = (%q, %v)", got, err)
		}
		want := []string{
			"https://lain.bgm.tv/r/800/pic/cover/l/01/02/702.jpg",
			"https://lain.bgm.tv/pic/cover/l/01/02/702.jpg",
			"https://lain.bgm.tv/r/400/pic/cover/l/01/02/702.jpg",
		}
		if len(seen) != len(want) || seen[0] != want[0] || seen[1] != want[1] || seen[2] != want[2] {
			t.Fatalf("unexpected requests: got=%v want=%v", seen, want)
		}
	})
}
