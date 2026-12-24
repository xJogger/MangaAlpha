package unpacktrap

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestZeroUnpackTrapGuardConcurrencyAndWrappers(t *testing.T) {
	t.Parallel()
	g := New()
	if !g.Armed() {
		t.Fatal("new guard must start armed")
	}

	// Concurrent wrapped ReaderAt hits while armed must be -race-safe and capture stacks.
	payload := bytes.Repeat([]byte("fixture-archive-bytes-"), 8)
	ra := g.WrapReaderAt("local:Series/Vol01.cbz", bytes.NewReader(payload))
	rd := g.WrapReader("local:Series/Vol02.cbz", bytes.NewReader(payload))

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			buf := make([]byte, 16)
			_, err := ra.ReadAt(buf, 0)
			if !errors.Is(err, ErrTrappedByteRead) {
				t.Errorf("armed ReadAt err = %v, want ErrTrappedByteRead", err)
			}
		}()
		go func() {
			defer wg.Done()
			buf := make([]byte, 16)
			_, err := rd.Read(buf)
			if !errors.Is(err, ErrTrappedByteRead) {
				t.Errorf("armed Read err = %v, want ErrTrappedByteRead", err)
			}
		}()
	}
	wg.Wait()

	if got := g.Hits(); got != 16 {
		t.Fatalf("Hits() = %d, want 16", got)
	}
	if got := g.ArmedHits(); got != 16 {
		t.Fatalf("ArmedHits() = %d, want 16", got)
	}
	violations := g.Violations()
	if len(violations) != 16 || !strings.Contains(violations[0].Stack, "TestZeroUnpackTrapGuardConcurrencyAndWrappers") {
		t.Fatalf("expected 16 violations with Go stack trace, got len=%d", len(violations))
	}

	// Disarm allows real reads to succeed while continuing to increment Hits().
	g.Reset()
	g.Disarm()
	buf := make([]byte, 12)
	if n, err := ra.ReadAt(buf, 0); err != nil || n != 12 || string(buf) != "fixture-arch" {
		t.Fatalf("disarmed ReadAt = (%d, %q, %v)", n, string(buf), err)
	}
	if g.Hits() != 1 || g.ArmedHits() != 0 || len(g.Violations()) != 0 {
		t.Fatalf("after disarmed read: hits=%d armedHits=%d violations=%d", g.Hits(), g.ArmedHits(), len(g.Violations()))
	}
}

func TestZeroUnpackWebDAVServerAllowsPropfindAndTrapsGet(t *testing.T) {
	t.Parallel()
	g := New()
	srv := NewWebDAVServer(t, g, "/comics", map[string][]byte{
		"Starlight/Vol01.cbz": []byte("synthetic-cbz-bytes"),
	})

	// PROPFIND and HEAD must not trip the armed trap.
	req, err := http.NewRequest("PROPFIND", srv.URL()+"/comics/", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus || !strings.Contains(string(body), "Starlight") {
		t.Fatalf("PROPFIND status=%d body=%s", resp.StatusCode, string(body))
	}

	headResp, err := http.Head(srv.URL() + "/comics/Starlight/Vol01.cbz")
	if err != nil {
		t.Fatal(err)
	}
	headResp.Body.Close()
	if headResp.StatusCode != http.StatusOK {
		t.Fatalf("HEAD status=%d, want 200", headResp.StatusCode)
	}
	g.AssertZeroHits(t, "PROPFIND+HEAD")

	// GET while armed must return 403 and record a violation.
	getResp, err := http.Get(srv.URL() + "/comics/Starlight/Vol01.cbz")
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if getResp.StatusCode != http.StatusForbidden {
		t.Fatalf("armed GET status=%d, want 403", getResp.StatusCode)
	}
	if g.ArmedHits() != 1 || len(g.Violations()) != 1 {
		t.Fatalf("expected 1 armed hit, got armedHits=%d violations=%d", g.ArmedHits(), len(g.Violations()))
	}

	// Disarmed Range GET must return 206 Partial Content.
	g.Disarm()
	rangeReq, _ := http.NewRequest(http.MethodGet, srv.URL()+"/comics/Starlight/Vol01.cbz", nil)
	rangeReq.Header.Set("Range", "bytes=0-8")
	rangeResp, err := http.DefaultClient.Do(rangeReq)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(rangeResp.Body)
	rangeResp.Body.Close()
	if rangeResp.StatusCode != http.StatusPartialContent || string(part) != "synthetic" {
		t.Fatalf("disarmed Range GET status=%d body=%q", rangeResp.StatusCode, string(part))
	}
}
