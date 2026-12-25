package httpserver

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestRetiredEinkStaticGuideHeadAndBilingualContract(t *testing.T) {
	f := newV33HTTPFixture(t, false, false)
	reInlineEventAttr := regexp.MustCompile(`(?i)\bon[a-z]+\s*=`)

	for _, target := range []string{"/eink", "/eink/", "/eink/libraries", "/eink/series/any-series"} {
		getReq := httptest.NewRequest(http.MethodGet, target, nil)
		getReq.SetBasicAuth("owner", v33TestPassword)
		getRes := f.serve(t, getReq, http.StatusOK)

		headReq := httptest.NewRequest(http.MethodHead, target, nil)
		headReq.SetBasicAuth("owner", v33TestPassword)
		headRes := f.serve(t, headReq, http.StatusOK)

		if headRes.Body.Len() != 0 {
			t.Fatalf("HEAD %s wrote %d bytes, want 0", target, headRes.Body.Len())
		}
		if headRes.Header().Get("Content-Type") != "text/html; charset=utf-8" ||
			headRes.Header().Get("Cache-Control") != "private, no-store" ||
			headRes.Header().Get("X-Content-Type-Options") != "nosniff" ||
			headRes.Header().Get("Content-Length") != strconv.Itoa(getRes.Body.Len()) {
			t.Fatalf("HEAD %s headers mismatch GET: HEAD=%v GET=%v", target, headRes.Header(), getRes.Header())
		}

		body := getRes.Body.String()
		lower := strings.ToLower(body)
		if strings.Contains(lower, "<script") || strings.Contains(lower, "<link") {
			t.Fatalf("GET %s retired guide must contain zero scripts and zero external stylesheets", target)
		}
		if reInlineEventAttr.MatchString(body) {
			t.Fatalf("GET %s retired guide must contain zero inline JS event attributes", target)
		}
		for _, needle := range []string{
			"#ffffff",
			"#000000",
			"mangaalpha-eink.apk",
			"mangaalpha.koplugin",
			"English Notice",
			`href="/?standard=1"`,
		} {
			if !strings.Contains(body, needle) {
				t.Fatalf("GET %s retired guide missing %q", target, needle)
			}
		}
	}

	// Ensure /api/v1/eink/probe endpoint remains intact after retiring web /eink shell.
	probeReq := httptest.NewRequest(http.MethodPost, "/api/v1/eink/probe", strings.NewReader(`{}`))
	probeReq.SetBasicAuth("owner", v33TestPassword)
	probeReq.Header.Set("Content-Type", "application/json")
	probeRes := httptest.NewRecorder()
	f.handler.ServeHTTP(probeRes, probeReq)
	if probeRes.Code == http.StatusNotFound {
		t.Fatalf("POST /api/v1/eink/probe must remain registered (got 404)")
	}
}
