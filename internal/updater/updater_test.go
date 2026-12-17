package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/updater/updatertest"
)

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v2.5.0", "v2.4.0", 1},
		{"2.5.0", "v2.5.0-preview.8", 1},
		{"v2.5.0", "v2.5.0-dev", 1},
		{"v2.5.0", "v2.5.0+abc123", 0},
		{"v2.4.0", "v2.5.0", -1},
		{"v2.4.0", "v2.5.0-preview+7899704", -1},
		{"v2.5.0", "v2.5.0", 0},
	}
	for _, tc := range cases {
		got := CompareVersions(tc.a, tc.b)
		if (got > 0 && tc.want <= 0) || (got < 0 && tc.want >= 0) || (got == 0 && tc.want != 0) {
			t.Fatalf("CompareVersions(%q, %q) = %d, want sign %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCheckNowAndVerifiedAssetDownload(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "updater.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	apkPayload := []byte("fake-signed-apk-binary-payload-v2.5.0")
	sum := sha256.Sum256(apkPayload)
	sumHex := hex.EncodeToString(sum[:])

	var serverURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v2.5.0",
				"html_url":     "https://github.com/xJogger/MangaAlpha/releases/tag/v2.5.0",
				"body":         "## MangaAlpha 2.5.0\n- New features",
				"published_at": "2026-11-22T00:00:00Z",
				"assets": []map[string]any{
					{
						"name":                 "mangaalpha-arm64.apk",
						"browser_download_url": serverURL + "/dl/mangaalpha-arm64.apk",
						"size":                 len(apkPayload),
					},
					{
						"name":                 "SHA256SUMS",
						"browser_download_url": serverURL + "/dl/SHA256SUMS",
						"size":                 90,
					},
				},
			})
		case "/dl/SHA256SUMS":
			fmt.Fprintf(w, "%s  mangaalpha-arm64.apk\n", sumHex)
		case "/dl/mangaalpha-arm64.apk":
			_, _ = w.Write(apkPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	serverURL = ts.URL

	svc := NewService(store, nil)
	defer svc.Close()
	svc.releaseAPIURL = ts.URL + "/releases/latest"
	svc.currentVersion = "v2.4.0"
	svc.goos = "android"
	svc.goarch = "arm64"
	svc.inDocker = false
	svc.allowLoopbackTest = true

	st, err := svc.CheckNow(ctx)
	if err != nil {
		t.Fatalf("CheckNow: %v", err)
	}
	if !st.HasUpdate || st.LatestVersion != "v2.5.0" || st.AssetName != "mangaalpha-arm64.apk" {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.SelfUpdateSupported || st.SelfUpdateLayout != LayoutAndroid {
		t.Fatalf("expected android selfUpdateSupported=false layout=android, got %+v", st)
	}

	var maxSeen int64
	apkPath, err := svc.DownloadVerifiedAsset(ctx, t.TempDir(), func(done, total int64) {
		if done > maxSeen {
			maxSeen = done
		}
	})
	if err != nil {
		t.Fatalf("DownloadVerifiedAsset: %v", err)
	}
	gotBytes, err := os.ReadFile(apkPath)
	if err != nil || string(gotBytes) != string(apkPayload) {
		t.Fatalf("downloaded file mismatch: err=%v len=%d", err, len(gotBytes))
	}
	if maxSeen != int64(len(apkPayload)) {
		t.Fatalf("progress callback maxSeen=%d want %d", maxSeen, len(apkPayload))
	}

	// Dismiss version hides update banner flag
	dismiss := "v2.5.0"
	st2, err := svc.UpdateConfig(ctx, nil, &dismiss)
	if err != nil || !st2.Dismissed {
		t.Fatalf("expected dismissed=true, got %+v err=%v", st2, err)
	}
}

func TestAllowedUpdateURLAndRedirectRejection(t *testing.T) {
	allowed := []string{
		"https://github.com/xJogger/MangaAlpha/releases/download/v3.5.0/mangaalpha_v3.5.0_linux_amd64.tar.gz",
		"https://objects.githubusercontent.com/github-production-release-asset-2e65be/abc",
		"https://release-assets.githubusercontent.com/github-production-release-asset/def",
		"https://api.github.com/repos/xJogger/MangaAlpha/releases/latest",
	}
	for _, u := range allowed {
		if err := isAllowedUpdateURL(u, false); err != nil {
			t.Fatalf("expected allowed URL %q, got err: %v", u, err)
		}
	}
	rejected := []string{
		"http://github.com/xJogger/MangaAlpha/releases/latest",
		"https://evil.example.com/mangaalpha.tar.gz",
		"https://user:pass@github.com/xJogger/MangaAlpha",
		"http://127.0.0.1:25600/evil",
		"file:///etc/passwd",
	}
	for _, u := range rejected {
		if err := isAllowedUpdateURL(u, false); err == nil {
			t.Fatalf("expected URL %q to be rejected", u)
		}
	}
}

func TestDetectSelfUpdateCapabilityLayouts(t *testing.T) {
	t.Run("docker", func(t *testing.T) {
		c := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0", InDocker: true,
		})
		if c.Supported || c.Layout != LayoutDocker || !strings.Contains(c.Reason, "docker pull") {
			t.Fatalf("unexpected docker capability: %+v", c)
		}
	})

	t.Run("android", func(t *testing.T) {
		c := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "android", GOARCH: "arm64", CurrentVersion: "v3.4.0",
		})
		if c.Supported || c.Layout != LayoutAndroid || !strings.Contains(c.Reason, "APK") {
			t.Fatalf("unexpected android capability: %+v", c)
		}
	})

	t.Run("go_run_and_temp_dir", func(t *testing.T) {
		tmpRoot := t.TempDir()
		c1 := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: filepath.Join(tmpRoot, "go-build1234", "b001", "exe", "server"),
			TempDir:        "/nonexistent-tmp",
		})
		if c1.Supported || c1.Layout != LayoutGoRun {
			t.Fatalf("expected go_run for go-build path, got %+v", c1)
		}
		binInTmp := filepath.Join(tmpRoot, "mangaalpha")
		_ = os.WriteFile(binInTmp, []byte("bin"), 0o755)
		c2 := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: binInTmp,
			Args0:          binInTmp,
			TempDir:        tmpRoot,
		})
		if c2.Supported || c2.Layout != LayoutGoRun {
			t.Fatalf("expected go_run for temp dir binary, got %+v", c2)
		}
	})

	t.Run("standalone_valid_readonly_and_preview", func(t *testing.T) {
		appDir := filepath.Join(t.TempDir(), "opt-mangaalpha")
		if err := os.MkdirAll(appDir, 0o755); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(appDir, "mangaalpha")
		if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
			t.Fatal(err)
		}

		// Valid official release
		cOK := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: bin, Args0: bin, TempDir: "/nonexistent-tmp",
		})
		resolvedBin, err := filepath.EvalSymlinks(bin)
		if err != nil {
			t.Fatal(err)
		}
		if !cOK.Supported || cOK.Layout != LayoutStandalone || cOK.TargetBinPath != resolvedBin {
			t.Fatalf("expected valid standalone capability, got %+v", cOK)
		}

		// Preview build keeps detected layout and returns exact reason
		cPrev := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.5.0-local-preview.1",
			ExecutablePath: bin, Args0: bin, TempDir: "/nonexistent-tmp",
		})
		if cPrev.Supported || cPrev.Layout != LayoutStandalone || !strings.Contains(cPrev.Reason, "开发或预览构建") {
			t.Fatalf("expected preview rejection keeping layout=standalone, got %+v", cPrev)
		}

		// Read-only directory keeps detected layout and disables self-update
		cRO := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: bin, Args0: bin, TempDir: "/nonexistent-tmp",
			CheckWritableFn: func(string) error { return fs.ErrPermission },
		})
		if cRO.Supported || cRO.Layout != LayoutStandalone || !strings.Contains(cRO.Reason, "写权限") {
			t.Fatalf("expected readonly rejection keeping layout=standalone, got %+v", cRO)
		}
	})

	t.Run("symlink_current_and_unknown_symlinks", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Unix deployment symlinks")
		}
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		relDir := filepath.Join(root, "releases", "v3.4.0")
		if err := os.MkdirAll(relDir, 0o755); err != nil {
			t.Fatal(err)
		}
		realBin := filepath.Join(relDir, "fake-komga-115")
		if err := os.WriteFile(realBin, []byte("v3.4.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		currentLink := filepath.Join(root, "current")
		if err := os.Symlink(filepath.Join("releases", "v3.4.0"), currentLink); err != nil {
			t.Fatal(err)
		}
		invoked := filepath.Join(currentLink, "fake-komga-115")

		// Linux /proc/self/exe returns resolved path while Args[0] keeps current/ symlink
		cSym := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: realBin, Args0: invoked, TempDir: "/nonexistent-tmp",
		})
		if !cSym.Supported || cSym.Layout != LayoutSymlinkCurrent || cSym.BinaryName != "fake-komga-115" || cSym.SymlinkIsAbs {
			t.Fatalf("expected valid symlink_current layout, got %+v", cSym)
		}

		// Relative invocation ./current/fake-komga-115 with WorkingDir
		cRel := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: realBin, Args0: "./current/fake-komga-115", WorkingDir: root, TempDir: "/nonexistent-tmp",
		})
		if !cRel.Supported || cRel.Layout != LayoutSymlinkCurrent {
			t.Fatalf("expected relative Args0 symlink_current layout, got %+v", cRel)
		}

		// Unknown symlink: latest -> releases/v3.4.0
		latestLink := filepath.Join(root, "latest")
		if err := os.Symlink(filepath.Join("releases", "v3.4.0"), latestLink); err != nil {
			t.Fatal(err)
		}
		cBadName := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: realBin, Args0: filepath.Join(latestLink, "fake-komga-115"), TempDir: "/nonexistent-tmp",
		})
		if cBadName.Supported || cBadName.Layout != LayoutUnsupported {
			t.Fatalf("expected unsupported for non-current symlink, got %+v", cBadName)
		}

		// Unknown symlink: binary file itself is symlink
		usrBinDir := filepath.Join(root, "usrbin")
		_ = os.MkdirAll(usrBinDir, 0o755)
		fileSym := filepath.Join(usrBinDir, "mangaalpha")
		if err := os.Symlink(realBin, fileSym); err != nil {
			t.Fatal(err)
		}
		cFileSym := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: realBin, Args0: fileSym, TempDir: "/nonexistent-tmp",
		})
		if cFileSym.Supported || cFileSym.Layout != LayoutUnsupported {
			t.Fatalf("expected unsupported for direct binary symlink, got %+v", cFileSym)
		}

		// Unknown symlink: cross-directory current -> /other/v3.4.0
		otherDir := filepath.Join(t.TempDir(), "other", "v3.4.0")
		_ = os.MkdirAll(otherDir, 0o755)
		otherBin := filepath.Join(otherDir, "mangaalpha")
		_ = os.WriteFile(otherBin, []byte("bin"), 0o755)
		crossBase := filepath.Join(t.TempDir(), "cross")
		_ = os.MkdirAll(filepath.Join(crossBase, "releases"), 0o755)
		_ = os.Symlink(otherDir, filepath.Join(crossBase, "current"))
		cCross := DetectSelfUpdateCapability(EnvProbe{
			GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
			ExecutablePath: otherBin, Args0: filepath.Join(crossBase, "current", "mangaalpha"), TempDir: "/nonexistent-tmp",
		})
		if cCross.Supported || cCross.Layout != LayoutUnsupported {
			t.Fatalf("expected unsupported for cross-dir symlink, got %+v", cCross)
		}
	})
}

func makeTarGz(t *testing.T, entries []struct {
	name     string
	typeflag byte
	body     []byte
	linkname string
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Size:     int64(len(e.body)),
			Mode:     0o755,
			Linkname: e.linkname,
		}
		if e.typeflag == tar.TypeDir {
			hdr.Mode = 0o755
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeZip(t *testing.T, entries []struct {
	name string
	body []byte
	mode fs.FileMode
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		} else {
			hdr.SetMode(0o755)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if len(e.body) > 0 {
			if _, err := w.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestExtractVerifiedBinaryAndVersionCheck(t *testing.T) {
	ctx := context.Background()
	pkg := "mangaalpha_v3.5.0_linux_amd64"
	nativeBinary := updatertest.Executable(t, "v3.5.0")

	// Valid tar.gz
	tarPath := filepath.Join(t.TempDir(), "good.tar.gz")
	_ = os.WriteFile(tarPath, makeTarGz(t, []struct {
		name     string
		typeflag byte
		body     []byte
		linkname string
	}{
		{name: pkg + "/", typeflag: tar.TypeDir},
		{name: pkg + "/README.md", typeflag: tar.TypeReg, body: []byte("readme")},
		{name: pkg + "/mangaalpha", typeflag: tar.TypeReg, body: nativeBinary},
	}), 0o600)

	staged := filepath.Join(t.TempDir(), expectedReleaseBinaryName(runtime.GOOS))
	if err := ExtractVerifiedBinary(ctx, tarPath, "v3.5.0", "linux", "amd64", staged); err != nil {
		t.Fatalf("ExtractVerifiedBinary tar.gz: %v", err)
	}
	if err := verifyStagedBinaryVersion(ctx, staged, "v3.5.0"); err != nil {
		t.Fatalf("verifyStagedBinaryVersion expected pass: %v", err)
	}
	if err := verifyStagedBinaryVersion(ctx, staged, "v3.6.0"); err == nil {
		t.Fatalf("expected version mismatch to fail")
	}

	// Reject tar.gz with zip-slip
	slipPath := filepath.Join(t.TempDir(), "slip.tar.gz")
	_ = os.WriteFile(slipPath, makeTarGz(t, []struct {
		name     string
		typeflag byte
		body     []byte
		linkname string
	}{
		{name: pkg + "/../../evil", typeflag: tar.TypeReg, body: []byte("x")},
		{name: pkg + "/mangaalpha", typeflag: tar.TypeReg, body: []byte("unused executable")},
	}), 0o600)
	if err := ExtractVerifiedBinary(ctx, slipPath, "v3.5.0", "linux", "amd64", filepath.Join(t.TempDir(), "b")); err == nil {
		t.Fatalf("expected zip-slip tar.gz to be rejected")
	}

	// Reject tar.gz with symlink
	symPath := filepath.Join(t.TempDir(), "sym.tar.gz")
	_ = os.WriteFile(symPath, makeTarGz(t, []struct {
		name     string
		typeflag byte
		body     []byte
		linkname string
	}{
		{name: pkg + "/link", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
		{name: pkg + "/mangaalpha", typeflag: tar.TypeReg, body: []byte("unused executable")},
	}), 0o600)
	if err := ExtractVerifiedBinary(ctx, symPath, "v3.5.0", "linux", "amd64", filepath.Join(t.TempDir(), "b")); err == nil {
		t.Fatalf("expected symlink tar.gz to be rejected")
	}

	// Reject tar.gz with extra binary outside expected path
	extraPath := filepath.Join(t.TempDir(), "extra.tar.gz")
	_ = os.WriteFile(extraPath, makeTarGz(t, []struct {
		name     string
		typeflag byte
		body     []byte
		linkname string
	}{
		{name: pkg + "/docs/mangaalpha", typeflag: tar.TypeReg, body: []byte("unused executable")},
		{name: pkg + "/mangaalpha", typeflag: tar.TypeReg, body: []byte("unused executable")},
	}), 0o600)
	if err := ExtractVerifiedBinary(ctx, extraPath, "v3.5.0", "linux", "amd64", filepath.Join(t.TempDir(), "b")); err == nil {
		t.Fatalf("expected extra executable tar.gz to be rejected")
	}

	// Valid zip (windows)
	winPkg := "mangaalpha_v3.5.0_windows_amd64"
	winExe := []byte("MZ-fake-windows-exe")
	zipPath := filepath.Join(t.TempDir(), "good.zip")
	_ = os.WriteFile(zipPath, makeZip(t, []struct {
		name string
		body []byte
		mode fs.FileMode
	}{
		{name: winPkg + "/README.md", body: []byte("hi")},
		{name: winPkg + "/mangaalpha.exe", body: winExe},
	}), 0o600)
	winStaged := filepath.Join(t.TempDir(), "mangaalpha.exe")
	if err := ExtractVerifiedBinary(ctx, zipPath, "v3.5.0", "windows", "amd64", winStaged); err != nil {
		t.Fatalf("ExtractVerifiedBinary zip: %v", err)
	}
	if got, _ := os.ReadFile(winStaged); string(got) != string(winExe) {
		t.Fatalf("extracted zip exe mismatch")
	}

	// Reject zip with path traversal
	badZip := filepath.Join(t.TempDir(), "bad.zip")
	_ = os.WriteFile(badZip, makeZip(t, []struct {
		name string
		body []byte
		mode fs.FileMode
	}{
		{name: winPkg + "/../mangaalpha.exe", body: winExe},
	}), 0o600)
	if err := ExtractVerifiedBinary(ctx, badZip, "v3.5.0", "windows", "amd64", filepath.Join(t.TempDir(), "x.exe")); err == nil {
		t.Fatalf("expected path traversal zip to fail")
	}

	// Reject zip with symlink entry
	symZip := filepath.Join(t.TempDir(), "sym.zip")
	_ = os.WriteFile(symZip, makeZip(t, []struct {
		name string
		body []byte
		mode fs.FileMode
	}{
		{name: winPkg + "/badlink", body: []byte("/etc/passwd"), mode: fs.ModeSymlink | 0o777},
		{name: winPkg + "/mangaalpha.exe", body: winExe},
	}), 0o600)
	if err := ExtractVerifiedBinary(ctx, symZip, "v3.5.0", "windows", "amd64", filepath.Join(t.TempDir(), "x.exe")); err == nil {
		t.Fatalf("expected symlink zip to fail")
	}
}

func TestSelfUpdateApplyFlowBackupAndFailureHandling(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("native server self-update is unavailable")
	}
	t.Run(LayoutStandalone, func(t *testing.T) {
		testSelfUpdateApplyFlow(t, LayoutStandalone)
	})
	if runtime.GOOS != "windows" {
		t.Run(LayoutSymlinkCurrent, func(t *testing.T) {
			testSelfUpdateApplyFlow(t, LayoutSymlinkCurrent)
		})
	}
}

func testSelfUpdateApplyFlow(t *testing.T, layout string) {
	ctx := context.Background()
	dataDir := t.TempDir()
	store, err := database.Open(filepath.Join(dataDir, "fake-komga-115.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	installDir := filepath.Join(t.TempDir(), "install")
	stagingParent := installDir
	exeDir := installDir
	if layout == LayoutSymlinkCurrent {
		stagingParent = filepath.Join(installDir, "releases")
		exeDir = filepath.Join(stagingParent, "v3.4.0")
	}
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	curBin := filepath.Join(exeDir, expectedReleaseBinaryName(runtime.GOOS))
	if err := os.WriteFile(curBin, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if layout == LayoutSymlinkCurrent {
		if err := os.Symlink(filepath.Join("releases", "v3.4.0"), filepath.Join(installDir, "current")); err != nil {
			t.Fatal(err)
		}
	}

	pkg := expectedReleasePackagePrefix("v3.5.0", runtime.GOOS, runtime.GOARCH)
	assetName := expectedAssetFilename("v3.5.0", runtime.GOOS, runtime.GOARCH)
	payload := updatertest.Executable(t, "v3.5.0")
	var archiveBytes []byte
	if runtime.GOOS == "windows" {
		archiveBytes = makeZip(t, []struct {
			name string
			body []byte
			mode fs.FileMode
		}{{name: pkg + "/mangaalpha.exe", body: payload}})
	} else {
		archiveBytes = makeTarGz(t, []struct {
			name     string
			typeflag byte
			body     []byte
			linkname string
		}{{name: pkg + "/mangaalpha", typeflag: tar.TypeReg, body: payload}})
	}
	goodSum := sha256.Sum256(archiveBytes)
	goodHex := hex.EncodeToString(goodSum[:])

	serveTampered := false
	var serverURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v3.5.0",
				"html_url":     "https://github.com/xJogger/MangaAlpha/releases/tag/v3.5.0",
				"body":         "release notes",
				"published_at": "2026-11-27T00:00:00Z",
				"assets": []map[string]any{
					{
						"name":                 assetName,
						"browser_download_url": serverURL + "/dl/pkg.tar.gz",
						"size":                 len(archiveBytes),
					},
					{
						"name":                 "SHA256SUMS",
						"browser_download_url": serverURL + "/dl/SHA256SUMS",
						"size":                 128,
					},
				},
			})
		case "/dl/SHA256SUMS":
			fmt.Fprintf(w, "%s  %s\n", goodHex, assetName)
		case "/dl/pkg.tar.gz":
			if serveTampered {
				_, _ = w.Write([]byte("tampered-payload"))
				return
			}
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	serverURL = ts.URL

	svc := NewService(store, nil)
	defer svc.Close()
	svc.SetDataDir(dataDir)
	svc.releaseAPIURL = ts.URL + "/releases/latest"
	svc.currentVersion = "v3.4.0"
	svc.allowLoopbackTest = true
	svc.restartNotifyDelay = 0
	svc.SetEnvProbe(&EnvProbe{
		ExecutablePath: curBin,
		Args0:          curBin,
		TempDir:        "/nonexistent-tmp",
	})

	if _, err := svc.CheckNow(ctx); err != nil {
		t.Fatalf("CheckNow: %v", err)
	}

	if _, err := svc.StartSelfUpdate(ctx, ApplyRequest{}); !errors.Is(err, ErrVersionRequired) {
		t.Fatalf("expected a required version, got %v", err)
	}

	// 1. Insufficient disk space intercepts backupDb=true synchronously
	svc.freeSpaceFn = func(string) (int64, error) { return 1024, nil }
	if _, err := svc.StartSelfUpdate(ctx, ApplyRequest{Version: "v3.5.0", BackupDB: true}); !errors.Is(err, ErrInsufficientDiskSpace) {
		t.Fatalf("expected ErrInsufficientDiskSpace, got %v", err)
	}

	// 2. Tampered archive fails SHA-256, cleans temp staging dirs, sets failed state
	svc.freeSpaceFn = func(string) (int64, error) { return 10 << 30, nil }
	serveTampered = true
	if _, err := svc.StartSelfUpdate(ctx, ApplyRequest{Version: "v3.5.0", BackupDB: false}); err != nil {
		t.Fatalf("StartSelfUpdate tampered start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		st := svc.Status(ctx)
		if st.SelfUpdateState == SelfUpdateStateFailed {
			if st.SelfUpdateError == "" {
				t.Fatalf("expected SelfUpdateError on failed update")
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := svc.Status(ctx); st.SelfUpdateState != SelfUpdateStateFailed {
		t.Fatalf("expected state=failed, got %+v", st)
	}
	entries, err := os.ReadDir(stagingParent)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), StagingDirPrefix) {
			t.Fatalf("leftover staging dir %s after failure", e.Name())
		}
	}

	// 3. Valid update with backupDb=true succeeds, creates SQLite backup, emits SelfUpdatePlan
	serveTampered = false
	if _, err := svc.StartSelfUpdate(ctx, ApplyRequest{Version: "v3.5.0", BackupDB: true}); err != nil {
		t.Fatalf("StartSelfUpdate valid: %v", err)
	}
	if _, err := svc.StartSelfUpdate(ctx, ApplyRequest{Version: "v3.5.0", BackupDB: false}); !errors.Is(err, ErrSelfUpdateInProgress) {
		t.Fatalf("expected concurrent StartSelfUpdate -> ErrSelfUpdateInProgress, got %v", err)
	}

	var plan SelfUpdatePlan
	select {
	case plan = <-svc.RestartCh():
	case <-time.After(8 * time.Second):
		t.Fatalf("timed out waiting for RestartCh plan (status=%+v)", svc.Status(ctx))
	}
	defer plan.CleanupStaging()
	if plan.TargetVersion != "v3.5.0" || plan.Layout != layout || plan.BackupPath == "" {
		t.Fatalf("unexpected SelfUpdatePlan: %+v", plan)
	}
	stagedInParent, err := filepath.EvalSymlinks(filepath.Dir(plan.StagingDir))
	if err != nil {
		t.Fatal(err)
	}
	wantParent, err := filepath.EvalSymlinks(stagingParent)
	if err != nil {
		t.Fatal(err)
	}
	if stagedInParent != wantParent || filepath.Dir(plan.StagedBinPath) != plan.StagingDir {
		t.Fatalf("staged binary at %q, want a staging directory in %q", plan.StagedBinPath, wantParent)
	}
	if !strings.Contains(plan.BackupPath, "db-before-self-update-v3.4.0-to-v3.5.0-") || filepath.Base(plan.BackupPath) != "fake-komga-115.db" {
		t.Fatalf("unexpected backup path: %q", plan.BackupPath)
	}
	backupStore, err := database.Open(plan.BackupPath)
	if err != nil {
		t.Fatalf("open backup sqlite: %v", err)
	}
	_ = backupStore.Close()
}

func TestUpdateStatusOmitsSensitiveErrorDetails(t *testing.T) {
	service := NewService(nil, nil)
	defer service.Close()
	fixtureURL := &url.URL{
		Scheme: "https", Host: "example.invalid", Path: "/release",
		User: url.UserPassword("fixture-user", "fixture-password"), RawQuery: "token=fixture-token",
	}
	path := filepath.Join(t.TempDir(), "example installation", "update")
	pathErr := &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
	service.recordError(&url.Error{Op: "Get", URL: fixtureURL.String(), Err: context.DeadlineExceeded})
	service.failSelfUpdate(UpdateError("写入更新包失败", pathErr))
	status := service.Status(context.Background())
	if !strings.Contains(status.LastError, "超时") || !strings.Contains(status.SelfUpdateError, "权限不足") {
		t.Fatalf("expected useful, safe error categories, got %q and %q", status.LastError, status.SelfUpdateError)
	}
	for _, detail := range []string{status.LastError, status.SelfUpdateError, status.SelfUpdateMessage} {
		for _, forbidden := range []string{path, fixtureURL.Host, "fixture-user", "fixture-password", "fixture-token"} {
			if strings.Contains(detail, forbidden) {
				t.Fatal("sensitive error detail was exposed")
			}
		}
	}
}

func TestStaleCachedReleaseVersionInversionCleared(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "stale-cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	stalePayload, err := json.Marshal(cachedRelease{
		LatestVersion: "v4.0.0",
		ReleaseURL:    "https://github.com/xJogger/MangaAlpha/releases/tag/v4.0.0",
		ReleaseNotes:  "old v4.0.0 changelog",
		PublishedAt:   "2026-01-01T00:00:00Z",
		AssetName:     "mangaalpha_v4.0.0_linux_amd64.tar.gz",
		AssetURL:      "https://github.com/xJogger/MangaAlpha/releases/download/v4.0.0/mangaalpha_v4.0.0_linux_amd64.tar.gz",
		AssetSize:     12345,
		ChecksumsURL:  "https://github.com/xJogger/MangaAlpha/releases/download/v4.0.0/SHA256SUMS",
		CheckedAt:     time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, SettingUpdateCacheJSON, string(stalePayload)); err != nil {
		t.Fatal(err)
	}

	// 1. NewService / loadCached with currentVersion > cached LatestVersion clears both view and DB setting.
	svc := NewService(store, nil)
	defer svc.Close()
	svc.SetCurrentVersion("v4.1.0")
	// Re-persist stale cache and explicitly exercise loadCached under v4.1.0.
	if err := store.SetSetting(ctx, SettingUpdateCacheJSON, string(stalePayload)); err != nil {
		t.Fatal(err)
	}
	svc.loadCached(ctx)

	st := svc.Status(ctx)
	if st.LatestVersion != "" || st.ReleaseURL != "" || st.ReleaseNotes != "" ||
		st.AssetName != "" || st.AssetURL != "" || st.ChecksumsURL != "" || st.CheckedAt != "" ||
		st.HasUpdate {
		t.Fatalf("expected stale cache cleared in Status, got %+v", st)
	}
	rawSetting, err := store.GetSetting(ctx, SettingUpdateCacheJSON)
	if err != nil {
		t.Fatalf("GetSetting: %v", err)
	}
	if strings.TrimSpace(rawSetting) != "" {
		t.Fatalf("expected SettingUpdateCacheJSON cleared in DB, got %q", rawSetting)
	}

	// 2. Status() also clears an in-memory inverted cache even without calling loadCached again.
	svc.mu.Lock()
	svc.cached = cachedRelease{
		LatestVersion: "v4.0.9",
		ReleaseURL:    "https://github.com/xJogger/MangaAlpha/releases/tag/v4.0.9",
		ReleaseNotes:  "older notes",
		AssetName:     "a.tar.gz",
		AssetURL:      "https://github.com/xJogger/MangaAlpha/releases/download/v4.0.9/a.tar.gz",
		ChecksumsURL:  "https://github.com/xJogger/MangaAlpha/releases/download/v4.0.9/SHA256SUMS",
		CheckedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	svc.mu.Unlock()
	st2 := svc.Status(ctx)
	if st2.LatestVersion != "" || st2.ReleaseNotes != "" || st2.CheckedAt != "" {
		t.Fatalf("expected in-memory stale cache masked by Status(), got %+v", st2)
	}

	// 3. Equal version (v4.1.0 == v4.1.0) is NOT stale and remains visible.
	svc.mu.Lock()
	svc.cached.LatestVersion = "v4.1.0"
	svc.mu.Unlock()
	stEq := svc.Status(ctx)
	if stEq.LatestVersion != "v4.1.0" || stEq.HasUpdate {
		t.Fatalf("expected equal version kept as latest, got %+v", stEq)
	}

	// 4. Uncomparable dev version must not treat cached release as inverted.
	svc.SetCurrentVersion("dev")
	svc.mu.Lock()
	svc.cached.LatestVersion = "v4.0.0"
	svc.mu.Unlock()
	stDev := svc.Status(ctx)
	if stDev.LatestVersion != "v4.0.0" {
		t.Fatalf("expected uncomparable dev currentVersion to preserve cached release, got %+v", stDev)
	}
}

func TestCheckNowRateLimitFallbackWebRedirectAndVerifyDownload(t *testing.T) {
	ctx := context.Background()
	for _, apiStatus := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(fmt.Sprintf("api_http_%d", apiStatus), func(t *testing.T) {
			store, err := database.Open(filepath.Join(t.TempDir(), fmt.Sprintf("fallback-%d.db", apiStatus)))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			const targetTag = "v4.5.0"
			assetName := expectedAssetFilename(targetTag, "linux", "amd64")
			assetBody := []byte("fake-tar-gz-payload-from-fallback-v4.5.0")
			sum := sha256.Sum256(assetBody)
			sumHex := hex.EncodeToString(sum[:])

			var webHits, sumHits int
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/releases/latest":
					if apiStatus == http.StatusForbidden {
						w.Header().Set("X-RateLimit-Remaining", "0")
					}
					w.WriteHeader(apiStatus)
					_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
				case "/web/releases/latest":
					webHits++
					http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/"+targetTag, http.StatusFound)
				case "/xJogger/MangaAlpha/releases/tag/" + targetTag:
					t.Errorf("fallback should stop at 302 Location without fetching release HTML page")
					w.WriteHeader(http.StatusOK)
				case "/dl/" + targetTag + "/SHA256SUMS":
					sumHits++
					fmt.Fprintf(w, "%s  %s\n", sumHex, assetName)
				case "/dl/" + targetTag + "/" + assetName:
					_, _ = w.Write(assetBody)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()

			svc := NewService(store, nil)
			defer svc.Close()
			svc.SetCurrentVersion("v4.4.0")
			svc.releaseAPIURL = ts.URL + "/api/releases/latest"
			svc.releaseHTMLFallbackURL = ts.URL + "/web/releases/latest"
			svc.releaseDownloadBaseURL = ts.URL + "/dl"
			svc.goos = "linux"
			svc.goarch = "amd64"
			svc.inDocker = false
			svc.allowLoopbackTest = true

			st, err := svc.CheckNow(ctx)
			if err != nil {
				t.Fatalf("CheckNow fallback failed: %v", err)
			}
			if webHits != 1 || sumHits != 1 {
				t.Fatalf("expected 1 web redirect hit and 1 SHA256SUMS hit, got web=%d sum=%d", webHits, sumHits)
			}
			if !st.HasUpdate || st.LatestVersion != targetTag || st.LastError != "" {
				t.Fatalf("unexpected fallback status: %+v", st)
			}
			if st.ReleaseURL != DefaultReleaseTagBaseURL+"/"+targetTag {
				t.Fatalf("ReleaseURL = %q, want %q", st.ReleaseURL, DefaultReleaseTagBaseURL+"/"+targetTag)
			}
			if st.AssetName != assetName || st.AssetURL != ts.URL+"/dl/"+targetTag+"/"+assetName || st.ChecksumsURL != ts.URL+"/dl/"+targetTag+"/SHA256SUMS" {
				t.Fatalf("unexpected fallback asset URLs: %+v", st)
			}
			if st.AssetSize != 0 {
				t.Fatalf("expected AssetSize=0 for fallback, got %d", st.AssetSize)
			}
			if !strings.Contains(st.ReleaseNotes, "回退通道") {
				t.Fatalf("expected degraded release notes hint, got %q", st.ReleaseNotes)
			}

			// Verify DownloadVerifiedAsset supports AssetSize == 0 with full streaming SHA-256 check.
			dlPath, err := svc.DownloadVerifiedAsset(ctx, t.TempDir(), nil)
			if err != nil {
				t.Fatalf("DownloadVerifiedAsset with AssetSize==0: %v", err)
			}
			got, err := os.ReadFile(dlPath)
			if err != nil || string(got) != string(assetBody) {
				t.Fatalf("downloaded payload mismatch: err=%v len=%d", err, len(got))
			}
		})
	}
}

func TestCheckNowFallbackRejectsPendingAssetsAndNonOfficialTags(t *testing.T) {
	ctx := context.Background()

	t.Run("missing_platform_asset_in_sha256sums", func(t *testing.T) {
		store, err := database.Open(filepath.Join(t.TempDir(), "pending-asset.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/releases/latest":
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.WriteHeader(http.StatusForbidden)
			case "/web/releases/latest":
				http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/v4.5.0", http.StatusFound)
			case "/dl/v4.5.0/SHA256SUMS":
				// Only darwin asset published so far; linux/amd64 still building in CI.
				fmt.Fprintf(w, "%s  mangaalpha_v4.5.0_darwin_arm64.tar.gz\n", strings.Repeat("a", 64))
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		svc := NewService(store, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.4.0")
		svc.releaseAPIURL = ts.URL + "/api/releases/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/releases/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if !errors.Is(err, errReleaseAssetPending) {
			t.Fatalf("expected errReleaseAssetPending, got %v", err)
		}
		if st.LatestVersion != "" || st.AssetURL != "" {
			t.Fatalf("expected cache not polluted on pending asset, got %+v", st)
		}
		if !strings.Contains(st.LastError, "构建") {
			t.Fatalf("expected clear pending-build error message, got %q", st.LastError)
		}
	})

	t.Run("sha256sums_404_while_ci_building", func(t *testing.T) {
		store, err := database.Open(filepath.Join(t.TempDir(), "pending-404.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/releases/latest":
				w.WriteHeader(http.StatusTooManyRequests)
			case "/web/releases/latest":
				http.Redirect(w, r, "/xJogger/MangaAlpha/releases/tag/v4.5.0", http.StatusFound)
			default:
				http.NotFound(w, r)
			}
		}))
		defer ts.Close()

		svc := NewService(store, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.4.0")
		svc.releaseAPIURL = ts.URL + "/api/releases/latest"
		svc.releaseHTMLFallbackURL = ts.URL + "/web/releases/latest"
		svc.releaseDownloadBaseURL = ts.URL + "/dl"
		svc.goos = "linux"
		svc.goarch = "amd64"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if !errors.Is(err, errReleaseAssetPending) {
			t.Fatalf("expected errReleaseAssetPending on 404 SHA256SUMS, got %v", err)
		}
		if st.LatestVersion != "" {
			t.Fatalf("expected cache not polluted, got %+v", st)
		}
	})

	badRedirects := []struct {
		name     string
		location string
		wantErr  error
	}{
		{name: "prerelease_tag", location: "/xJogger/MangaAlpha/releases/tag/v4.5.0-rc.1", wantErr: errInvalidReleaseTag},
		{name: "draft_tag", location: "/xJogger/MangaAlpha/releases/tag/untagged-abcdef", wantErr: errInvalidReleaseTag},
		{name: "nested_path", location: "/xJogger/MangaAlpha/releases/tag/v4.5.0/evil", wantErr: errInvalidReleaseTag},
		{name: "releases_index", location: "/xJogger/MangaAlpha/releases", wantErr: errInvalidReleaseTag},
		{name: "untrusted_host", location: "https://evil.example.com/xJogger/MangaAlpha/releases/tag/v4.5.0", wantErr: nil},
	}
	for _, tc := range badRedirects {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/releases/latest":
					w.WriteHeader(http.StatusForbidden)
				case "/web/releases/latest":
					http.Redirect(w, r, tc.location, http.StatusFound)
				default:
					w.WriteHeader(http.StatusOK)
				}
			}))
			defer ts.Close()

			svc := NewService(nil, nil)
			defer svc.Close()
			svc.SetCurrentVersion("v4.4.0")
			svc.releaseAPIURL = ts.URL + "/api/releases/latest"
			svc.releaseHTMLFallbackURL = ts.URL + "/web/releases/latest"
			svc.releaseDownloadBaseURL = ts.URL + "/dl"
			svc.goos = "linux"
			svc.goarch = "amd64"
			svc.allowLoopbackTest = true

			st, err := svc.CheckNow(ctx)
			if err == nil {
				t.Fatalf("expected redirect %q to be rejected", tc.location)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("got err=%v, want %v", err, tc.wantErr)
			}
			if st.LatestVersion != "" {
				t.Fatalf("expected empty LatestVersion on rejected redirect, got %+v", st)
			}
		})
	}
}

func TestUpdaterHTTPStatusErrorClassification(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name         string
		statusCode   int
		headers      map[string]string
		body         string
		wantCode     string
		wantSubstr   string
		forbidSubstr string
	}{
		{
			name:       "403_ratelimit_header",
			statusCode: http.StatusForbidden,
			headers:    map[string]string{"X-RateLimit-Remaining": "0"},
			body:       `{"message":"API rate limit exceeded"}`,
			wantCode:   "RATE_LIMITED",
			wantSubstr: "GitHub 接口匿名限流，请稍后重试或更换代理节点",
		},
		{
			name:       "403_ratelimit_body",
			statusCode: http.StatusForbidden,
			body:       `{"message":"API rate limit exceeded for 1.2.3.4"}`,
			wantCode:   "RATE_LIMITED",
			wantSubstr: "GitHub 接口匿名限流，请稍后重试或更换代理节点",
		},
		{
			name:         "403_generic_waf_or_proxy",
			statusCode:   http.StatusForbidden,
			body:         `forbidden by reverse proxy waf`,
			wantCode:     "HTTP_403",
			wantSubstr:   "远端拒绝访问",
			forbidSubstr: "限流",
		},
		{
			name:       "429_too_many_requests",
			statusCode: http.StatusTooManyRequests,
			body:       `too many requests`,
			wantCode:   "RATE_LIMITED",
			wantSubstr: "GitHub 接口匿名限流，请稍后重试或更换代理节点",
		},
		{
			name:       "502_bad_gateway",
			statusCode: http.StatusBadGateway,
			wantCode:   "UPSTREAM_GATEWAY_ERROR",
			wantSubstr: "代理或远端网关返回错误",
		},
		{
			name:       "503_service_unavailable",
			statusCode: http.StatusServiceUnavailable,
			wantCode:   "UPSTREAM_GATEWAY_ERROR",
			wantSubstr: "代理或远端网关返回错误",
		},
		{
			name:       "504_gateway_timeout",
			statusCode: http.StatusGatewayTimeout,
			wantCode:   "UPSTREAM_GATEWAY_ERROR",
			wantSubstr: "代理或远端网关返回错误",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.statusCode)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()

			svc := NewService(nil, nil)
			defer svc.Close()
			svc.releaseAPIURL = ts.URL + "/releases/latest"
			svc.allowLoopbackTest = true
			// Note: releaseHTMLFallbackURL intentionally unset so CheckNow surfaces primary status classification.

			st, err := svc.CheckNow(ctx)
			if err == nil {
				t.Fatalf("expected HTTP %d error", tc.statusCode)
			}
			if gotCode := diagnostics.ClassifyError(err); gotCode != tc.wantCode {
				t.Fatalf("DiagnosticCode = %q, want %q (err=%v)", gotCode, tc.wantCode, err)
			}
			if !strings.Contains(st.LastError, tc.wantSubstr) {
				t.Fatalf("LastError = %q, want substring %q", st.LastError, tc.wantSubstr)
			}
			if tc.forbidSubstr != "" && strings.Contains(st.LastError, tc.forbidSubstr) {
				t.Fatalf("LastError = %q, must not contain %q", st.LastError, tc.forbidSubstr)
			}
		})
	}
}

func TestSetCurrentVersionReverseEvictsInvertedCacheAndClearsPersistedSetting(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(filepath.Join(t.TempDir(), "updater-reverse-evict.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cachedPayload, err := json.Marshal(cachedRelease{
		LatestVersion: "v4.4.0",
		ReleaseURL:    "https://github.com/xJogger/MangaAlpha/releases/tag/v4.4.0",
		ReleaseNotes:  "v4.4.0 notes",
		PublishedAt:   "2026-05-01T00:00:00Z",
		AssetName:     "mangaalpha_v4.4.0_linux_amd64.tar.gz",
		AssetURL:      "https://github.com/xJogger/MangaAlpha/releases/download/v4.4.0/mangaalpha_v4.4.0_linux_amd64.tar.gz",
		AssetSize:     12345,
		ChecksumsURL:  "https://github.com/xJogger/MangaAlpha/releases/download/v4.4.0/SHA256SUMS",
		CheckedAt:     time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, SettingUpdateCacheJSON, string(cachedPayload)); err != nil {
		t.Fatal(err)
	}

	// Simulate starting with "dev" so loadCached loads "v4.4.0" without evicting it.
	svc := NewService(store, nil)
	defer svc.Close()
	svc.SetCurrentVersion("dev")
	if err := store.SetSetting(ctx, SettingUpdateCacheJSON, string(cachedPayload)); err != nil {
		t.Fatal(err)
	}
	svc.loadCached(ctx)

	if stDev := svc.Status(ctx); stDev.LatestVersion != "v4.4.0" {
		t.Fatalf("expected dev startup to retain cached v4.4.0, got %+v", stDev)
	}
	rawBefore, err := store.GetSetting(ctx, SettingUpdateCacheJSON)
	if err != nil || strings.TrimSpace(rawBefore) == "" {
		t.Fatalf("expected persisted cache before SetCurrentVersion, got %q err=%v", rawBefore, err)
	}

	// Advancing currentVersion to v4.4.1 makes v4.4.0 stale -> SetCurrentVersion MUST evict memory AND clear DB setting!
	svc.SetCurrentVersion("v4.4.1")
	svc.mu.RLock()
	inMemLatest := svc.cached.LatestVersion
	svc.mu.RUnlock()
	if inMemLatest != "" {
		t.Fatalf("expected s.cached evicted immediately by SetCurrentVersion, got %q", inMemLatest)
	}
	if stAfter := svc.Status(ctx); stAfter.LatestVersion != "" || stAfter.HasUpdate {
		t.Fatalf("expected Status() empty after reverse eviction, got %+v", stAfter)
	}
	rawAfter, err := store.GetSetting(ctx, SettingUpdateCacheJSON)
	if err != nil {
		t.Fatalf("GetSetting: %v", err)
	}
	if strings.TrimSpace(rawAfter) != "" {
		t.Fatalf("expected SettingUpdateCacheJSON cleared after reverse eviction, got %q", rawAfter)
	}

	// Restoring an older version (v4.3.0) recovers evictedCached as before.
	svc.SetCurrentVersion("v4.3.0")
	if stRestored := svc.Status(ctx); stRestored.LatestVersion != "v4.4.0" || !stRestored.HasUpdate {
		t.Fatalf("expected evictedCached restored when setting v4.3.0, got %+v", stRestored)
	}
}

func TestCheckNowConcurrentWaitersAndContextCancel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("waiters_share_result_and_respect_ctx_cancel", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		var hits atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			close(started)
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v4.6.0",
				"html_url":     "https://github.com/xJogger/MangaAlpha/releases/tag/v4.6.0",
				"body":         "Release notes",
				"published_at": "2026-12-16T00:00:00Z",
			})
		}))
		defer ts.Close()

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.5.0")
		svc.releaseAPIURL = ts.URL + "/releases/latest"
		svc.allowLoopbackTest = true

		type res struct {
			st  Status
			err error
		}
		leaderCh := make(chan res, 1)
		go func() {
			st, err := svc.CheckNow(ctx)
			leaderCh <- res{st, err}
		}()
		<-started

		// Waiter with canceled context returns immediately without canceling the leader.
		cancelCtx, cancel := context.WithCancel(ctx)
		cancelWaiterCh := make(chan res, 1)
		go func() {
			st, err := svc.CheckNow(cancelCtx)
			cancelWaiterCh <- res{st, err}
		}()
		cancel()
		select {
		case cw := <-cancelWaiterCh:
			if !errors.Is(cw.err, context.Canceled) {
				t.Fatalf("canceled waiter err = %v, want context.Canceled", cw.err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("canceled waiter did not return promptly")
		}

		// Two normal concurrent waiters block until leader completes and receive final Status + nil err.
		var wg sync.WaitGroup
		waiterRes := make([]res, 2)
		for i := range 2 {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				st, err := svc.CheckNow(ctx)
				waiterRes[idx] = res{st, err}
			}(i)
		}
		// Give waiters a moment to park on <-done, then release the HTTP response.
		time.Sleep(30 * time.Millisecond)
		close(release)
		wg.Wait()
		leader := <-leaderCh

		if leader.err != nil || !leader.st.HasUpdate || leader.st.LatestVersion != "v4.6.0" || leader.st.Checking {
			t.Fatalf("leader result = %+v (err=%v)", leader.st, leader.err)
		}
		for i, wr := range waiterRes {
			if wr.err != nil || !wr.st.HasUpdate || wr.st.LatestVersion != "v4.6.0" || wr.st.Checking {
				t.Fatalf("waiter[%d] result = %+v (err=%v), want v4.6.0 Checking=false nil err", i, wr.st, wr.err)
			}
		}
		if hits.Load() != 1 {
			t.Fatalf("expected single in-flight HTTP request, got %d", hits.Load())
		}
	})

	t.Run("waiters_receive_leader_error", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-release
			w.WriteHeader(http.StatusNotFound)
		}))
		defer ts.Close()

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.5.0")
		svc.releaseAPIURL = ts.URL + "/releases/latest"
		svc.allowLoopbackTest = true

		leaderErr := make(chan error, 1)
		go func() {
			_, err := svc.CheckNow(ctx)
			leaderErr <- err
		}()
		<-started

		waiterErr := make(chan error, 1)
		go func() {
			_, err := svc.CheckNow(ctx)
			waiterErr <- err
		}()
		time.Sleep(30 * time.Millisecond)
		close(release)

		lErr := <-leaderErr
		wErr := <-waiterErr
		if lErr == nil || wErr == nil {
			t.Fatalf("expected non-nil errors for leader (%v) and waiter (%v)", lErr, wErr)
		}
	})
}

func TestCheckNowTier1RejectsDraftPrereleaseNonOfficialAndSanitizesHTMLURL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	rejectCases := []struct {
		name    string
		payload map[string]any
	}{
		{"draft", map[string]any{"tag_name": "v4.6.0", "draft": true, "html_url": "https://github.com/xJogger/MangaAlpha/releases/tag/v4.6.0"}},
		{"prerelease", map[string]any{"tag_name": "v4.6.0", "prerelease": true, "html_url": "https://github.com/xJogger/MangaAlpha/releases/tag/v4.6.0"}},
		{"non_official_tag", map[string]any{"tag_name": "v4.6.0-rc.1", "html_url": "https://github.com/xJogger/MangaAlpha/releases/tag/v4.6.0-rc.1"}},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = json.NewEncoder(w).Encode(tc.payload)
			}))
			defer ts.Close()

			svc := NewService(nil, nil)
			defer svc.Close()
			svc.SetCurrentVersion("v4.5.0")
			svc.releaseAPIURL = ts.URL + "/releases/latest"
			svc.allowLoopbackTest = true

			st, err := svc.CheckNow(ctx)
			if !errors.Is(err, errInvalidReleaseTag) {
				t.Fatalf("Tier 1 %s err = %v, want errInvalidReleaseTag", tc.name, err)
			}
			if st.LatestVersion != "" || st.HasUpdate {
				t.Fatalf("Tier 1 %s unexpectedly cached release: %+v", tc.name, st)
			}
		})
	}

	t.Run("non_github_html_url_canonicalized", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v4.6.0",
				"html_url": "https://evil.example/phishing",
			})
		}))
		defer ts.Close()

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.SetCurrentVersion("v4.5.0")
		svc.releaseAPIURL = ts.URL + "/releases/latest"
		svc.allowLoopbackTest = true

		st, err := svc.CheckNow(ctx)
		if err != nil {
			t.Fatalf("CheckNow: %v", err)
		}
		wantURL := DefaultReleaseTagBaseURL + "/v4.6.0"
		if st.ReleaseURL != wantURL {
			t.Fatalf("ReleaseURL = %q, want canonical %q", st.ReleaseURL, wantURL)
		}
	})
}
