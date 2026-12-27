package updater

import (
	"archive/tar"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/releasesig"
	"github.com/xJogger/fake-komga-115/internal/updater/updatertest"
)

func buildDualFaultArchive(t *testing.T, version string, payload []byte) (assetName string, archiveBytes []byte, archiveHex string) {
	t.Helper()
	pkg := expectedReleasePackagePrefix(version, runtime.GOOS, runtime.GOARCH)
	assetName = expectedAssetFilename(version, runtime.GOOS, runtime.GOARCH)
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
	sum := sha256.Sum256(archiveBytes)
	archiveHex = hex.EncodeToString(sum[:])
	return assetName, archiveBytes, archiveHex
}

func waitSelfUpdateTerminalState(t *testing.T, svc *Service, wantState string, timeout time.Duration) Status {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		st := svc.Status(context.Background())
		if st.SelfUpdateState == wantState {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := svc.Status(context.Background())
	t.Fatalf("timed out waiting for selfUpdateState=%q, got %+v", wantState, st)
	return st
}

func assertNoSensitivePathLeak(t *testing.T, text string, forbiddenPaths ...string) {
	t.Helper()
	for _, p := range forbiddenPaths {
		if p != "" && strings.Contains(text, p) {
			t.Fatalf("sanitized updater error leaked raw path %q in %q", p, text)
		}
	}
}

func TestSelfUpdateCorruptPackageAndVerificationFailuresPreserveOriginalBinary(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		t.Skip("native server self-update is unavailable")
	}

	const targetVer = "v4.11.0"
	const curVer = "v4.10.0"

	goodPayload := updatertest.Executable(t, targetVer)
	assetName, goodArchive, goodHex := buildDualFaultArchive(t, targetVer, goodPayload)
	truncatedArchive := goodArchive[:len(goodArchive)/2]

	// Deterministic synthetic Ed25519 key pair for Domain 3 signed mirror failure testing.
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(0x31 + i)
	}
	privKey := ed25519.NewKeyFromSeed(seed)
	pubHex := hex.EncodeToString(privKey.Public().(ed25519.PublicKey))
	sumsContent := fmt.Sprintf("%s  %s\n", goodHex, assetName)
	validSig, _, err := releasesig.Sign(releasesig.DefaultRepo, targetVer, releasesig.ProductionKeyID, seed, []byte(sumsContent))
	if err != nil {
		t.Fatalf("releasesig.Sign: %v", err)
	}
	rawSig := append([]byte(nil), validSig...)
	for i := len(rawSig) - 1; i >= 0; i-- {
		if (rawSig[i] >= '0' && rawSig[i] <= '9') || (rawSig[i] >= 'a' && rawSig[i] <= 'f') {
			if rawSig[i] == '0' {
				rawSig[i] = '1'
			} else {
				rawSig[i] = '0'
			}
			break
		}
	}
	tamperedSig := string(rawSig)

	cases := []struct {
		name               string
		mode               string
		expectErrSubstring string
	}{
		{
			name:               "truncated_wire_stream_eof_preserves_original",
			mode:               "truncated_eof",
			expectErrSubstring: "网络连接中断",
		},
		{
			name:               "truncated_archive_bytes_fails_sha256_and_preserves_original",
			mode:               "truncated_sha256",
			expectErrSubstring: "SHA-256",
		},
		{
			name:               "tampered_ed25519_sig_on_signed_mirror_fails_closed",
			mode:               "tampered_sig",
			expectErrSubstring: "Ed25519",
		},
		{
			name:               "corrupt_staged_binary_fails_self_check_version",
			mode:               "bad_verify",
			expectErrSubstring: "自检失败",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dataDir := t.TempDir()
			store, err := database.Open(filepath.Join(dataDir, "fake-komga-115.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()

			installDir := filepath.Join(t.TempDir(), "install-secret-host-path")
			if err := os.MkdirAll(installDir, 0o755); err != nil {
				t.Fatal(err)
			}
			origBytes := []byte("#!/bin/sh\necho healthy-v4.10.0\n")
			curBin := filepath.Join(installDir, expectedReleaseBinaryName(runtime.GOOS))
			if err := os.WriteFile(curBin, origBytes, 0o755); err != nil {
				t.Fatal(err)
			}
			origSHA256, err := sha256File(curBin)
			if err != nil {
				t.Fatal(err)
			}
			origInfo, err := os.Stat(curBin)
			if err != nil {
				t.Fatal(err)
			}
			origMode := origInfo.Mode().Perm()

			var failActive atomic.Bool
			failActive.Store(true)

			var ghURL string
			ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/releases/latest":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"tag_name":     targetVer,
						"html_url":     "https://github.com/xJogger/MangaAlpha/releases/tag/" + targetVer,
						"body":         "release notes",
						"published_at": "2026-12-26T00:00:00Z",
						"assets": []map[string]any{
							{"name": assetName, "browser_download_url": ghURL + "/dl/" + assetName, "size": len(goodArchive)},
							{"name": "SHA256SUMS", "browser_download_url": ghURL + "/dl/SHA256SUMS", "size": len(sumsContent)},
						},
					})
				case "/dl/SHA256SUMS":
					if failActive.Load() && tc.mode == "tampered_sig" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					_, _ = w.Write([]byte(sumsContent))
				case "/dl/SHA256SUMS.sig":
					w.WriteHeader(http.StatusNotFound)
				case "/dl/" + assetName:
					if failActive.Load() && tc.mode == "truncated_eof" {
						w.Header().Set("Content-Length", fmt.Sprintf("%d", len(goodArchive)))
						_, _ = w.Write(truncatedArchive)
						return
					}
					if failActive.Load() && tc.mode == "truncated_sha256" {
						_, _ = w.Write(truncatedArchive)
						return
					}
					_, _ = w.Write(goodArchive)
				default:
					http.NotFound(w, r)
				}
			}))
			defer ghSrv.Close()
			ghURL = ghSrv.URL

			mirrorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/releases/" + targetVer + "/SHA256SUMS":
					_, _ = w.Write([]byte(sumsContent))
				case "/releases/" + targetVer + "/SHA256SUMS.sig":
					_, _ = w.Write([]byte(tamperedSig))
				case "/releases/" + targetVer + "/" + assetName:
					_, _ = w.Write(goodArchive)
				default:
					http.NotFound(w, r)
				}
			}))
			defer mirrorSrv.Close()

			svc := NewService(store, nil)
			defer svc.Close()
			svc.SetDataDir(dataDir)
			svc.releaseAPIURL = ghSrv.URL + "/releases/latest"
			svc.currentVersion = curVer
			svc.allowLoopbackTest = true
			svc.restartNotifyDelay = 0
			svc.SetMirrorLatestURL("")
			if tc.mode == "tampered_sig" {
				svc.SetSignedDownloadMirrorBaseURL(mirrorSrv.URL)
				svc.releaseSigTrustedKeys = map[string]string{releasesig.ProductionKeyID: pubHex}
			} else {
				svc.SetSignedDownloadMirrorBaseURL("")
			}
			svc.SetEnvProbe(&EnvProbe{
				ExecutablePath: curBin,
				Args0:          curBin,
				TempDir:        "/nonexistent-tmp",
			})
			if tc.mode == "bad_verify" {
				svc.verifyBinaryFn = func(_ context.Context, _ string, _ string) error {
					if failActive.Load() {
						return errors.New("simulated corrupt binary exit status 139")
					}
					return nil
				}
			}

			if _, err := svc.CheckNow(ctx); err != nil {
				t.Fatalf("CheckNow: %v", err)
			}
			if _, err := svc.StartSelfUpdate(ctx, ApplyRequest{Version: targetVer, BackupDB: false}); err != nil {
				t.Fatalf("StartSelfUpdate: %v", err)
			}

			st := waitSelfUpdateTerminalState(t, svc, SelfUpdateStateFailed, 8*time.Second)
			if !strings.Contains(st.SelfUpdateError, tc.expectErrSubstring) {
				t.Fatalf("SelfUpdateError = %q, want substring %q", st.SelfUpdateError, tc.expectErrSubstring)
			}
			assertNoSensitivePathLeak(t, st.SelfUpdateError, installDir, curBin, dataDir)

			// RestartCh MUST NOT receive a plan on failed download/verify/self-check.
			select {
			case p := <-svc.RestartCh():
				p.CleanupStaging()
				t.Fatalf("unexpected RestartCh plan delivered after failure: %+v", p)
			default:
			}

			// Original binary bytes (SHA-256) and permissions MUST be 100% preserved, with zero staging leftovers.
			gotSHA256, err := sha256File(curBin)
			if err != nil {
				t.Fatalf("sha256File(curBin): %v", err)
			}
			if gotSHA256 != origSHA256 {
				t.Fatalf("original binary SHA-256 mutated: got %s, want %s", gotSHA256, origSHA256)
			}
			if runtime.GOOS != "windows" {
				gotInfo, err := os.Stat(curBin)
				if err != nil {
					t.Fatal(err)
				}
				if gotInfo.Mode().Perm() != origMode {
					t.Fatalf("original binary perm mutated: got %o, want %o", gotInfo.Mode().Perm(), origMode)
				}
			}
			entries, err := os.ReadDir(installDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if strings.HasPrefix(e.Name(), StagingDirPrefix) || strings.HasSuffix(e.Name(), ".old") || strings.HasSuffix(e.Name(), ".prev") {
					t.Fatalf("unexpected leftover file/dir after failed update: %s", e.Name())
				}
			}

			// State machine must recover cleanly: once fault clears, subsequent update succeeds without wedging.
			failActive.Store(false)
			if _, err := svc.StartSelfUpdate(ctx, ApplyRequest{Version: targetVer, BackupDB: false}); err != nil {
				t.Fatalf("subsequent StartSelfUpdate after recovery failed: %v", err)
			}
			select {
			case plan := <-svc.RestartCh():
				plan.CleanupStaging()
			case <-time.After(8 * time.Second):
				t.Fatalf("timed out waiting for healthy retry RestartCh plan (status=%+v)", svc.Status(ctx))
			}
		})
	}
}

func TestOldBackupSwapMidwayAndActivationFailureAutoRollback(t *testing.T) {
	t.Run("midway_rename_failure_atomically_restores_original_bytes_and_perms", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha.exe")
		stagingDir := filepath.Join(dir, StagingDirPrefix+"midway")
		staged := filepath.Join(stagingDir, "mangaalpha.exe")
		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		origContent := []byte("healthy-v4.10.0-binary-content")
		if err := os.WriteFile(target, origContent, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, []byte("new-v4.11.0-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		origSHA256, err := sha256File(target)
		if err != nil {
			t.Fatal(err)
		}

		ops := defaultSwapOps()
		ops.rename = func(oldpath, newpath string) error {
			if oldpath == staged && newpath == target {
				return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EIO}
			}
			return os.Rename(oldpath, newpath)
		}

		rb, err := applyExecutableSwapWithOps(SelfUpdatePlan{
			TargetBinPath: target,
			StagedBinPath: staged,
			StagingDir:    stagingDir,
		}, ops)
		if err == nil {
			t.Fatal("expected swap error on injected EIO")
		}
		if rb != nil {
			t.Fatal("expected nil rollback callback after automatic rollback already ran")
		}
		if errors.Is(err, ErrRollbackFailed) {
			t.Fatalf("expected rollback to succeed without ErrRollbackFailed, got: %v", err)
		}
		assertNoSensitivePathLeak(t, err.Error(), dir, target, staged)

		gotSHA256, err := sha256File(target)
		if err != nil || gotSHA256 != origSHA256 {
			t.Fatalf("target SHA-256 after auto-rollback = %s (err=%v), want %s", gotSHA256, err, origSHA256)
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(target)
			if err != nil || info.Mode().Perm() != 0o755 {
				t.Fatalf("target perms after auto-rollback = %o (err=%v), want 0755", info.Mode().Perm(), err)
			}
		}
		if _, err := os.Lstat(target + ".old"); !os.IsNotExist(err) {
			t.Fatalf("expected .old removed after auto-rollback, err=%v", err)
		}
		if _, err := os.Stat(stagingDir); !os.IsNotExist(err) {
			t.Fatalf("expected staging dir cleaned up, err=%v", err)
		}
	})

	t.Run("post_swap_activation_failure_rolls_back_and_transitions_service_to_failed", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha.exe")
		stagingDir := filepath.Join(dir, StagingDirPrefix+"activate-fail")
		staged := filepath.Join(stagingDir, "mangaalpha.exe")
		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("healthy-v4.10.0-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, []byte("corrupt-truncated-v4.11.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		origSHA256, err := sha256File(target)
		if err != nil {
			t.Fatal(err)
		}

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.mu.Lock()
		svc.applyActive = true
		svc.selfUpdateState = SelfUpdateStateRestarting
		svc.selfUpdateTarget = "v4.11.0"
		svc.mu.Unlock()

		activateCalls := 0
		plan := SelfUpdatePlan{
			TargetBinPath: target,
			StagedBinPath: staged,
			StagingDir:    stagingDir,
		}
		err = svc.ExecutePlanWithRollback(
			plan,
			func(p SelfUpdatePlan) (func() error, string, error) {
				rb, applyErr := applyExecutableSwapWithOldBackup(p)
				return rb, p.TargetBinPath, applyErr
			},
			func(_ string) error {
				activateCalls++
				return &os.PathError{Op: "exec", Path: target, Err: os.ErrPermission}
			},
		)
		if err == nil {
			t.Fatal("expected activation error")
		}
		if errors.Is(err, ErrRollbackFailed) {
			t.Fatalf("rollback should have succeeded cleanly, got: %v", err)
		}
		if activateCalls != 1 {
			t.Fatalf("activateCalls = %d, want 1 (must not enter retry loop)", activateCalls)
		}
		gotSHA256, err := sha256File(target)
		if err != nil || gotSHA256 != origSHA256 {
			t.Fatalf("target SHA-256 after activation rollback = %s (err=%v), want %s", gotSHA256, err, origSHA256)
		}
		if _, err := os.Lstat(target + ".old"); !os.IsNotExist(err) {
			t.Fatalf("expected .old removed after activation rollback, err=%v", err)
		}
		st := svc.Status(context.Background())
		if st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want %q", st.SelfUpdateState, SelfUpdateStateFailed)
		}
		svc.mu.RLock()
		stillActive := svc.applyActive
		svc.mu.RUnlock()
		if stillActive {
			t.Fatal("applyActive must be false after rollback failure recovery")
		}
		assertNoSensitivePathLeak(t, st.SelfUpdateError, dir, target)
	})
}

func TestOldBackupRollbackSecondaryFaultSafeDegradation(t *testing.T) {
	t.Run("midway_swap_fails_and_old_backup_missing", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha.exe")
		oldPath := target + ".old"
		stagingDir := filepath.Join(dir, StagingDirPrefix+"dual-missing")
		staged := filepath.Join(stagingDir, "mangaalpha.exe")
		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("healthy-v4.10.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, []byte("new-v4.11.0"), 0o755); err != nil {
			t.Fatal(err)
		}

		ops := defaultSwapOps()
		ops.rename = func(oldp, newp string) error {
			if oldp == staged && newp == target {
				// Simulate .old backup disappearing before rollback runs.
				_ = os.Remove(oldPath)
				return &os.LinkError{Op: "rename", Old: oldp, New: newp, Err: syscall.EIO}
			}
			return os.Rename(oldp, newp)
		}

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.mu.Lock()
		svc.applyActive = true
		svc.selfUpdateState = SelfUpdateStateInstalling
		svc.selfUpdateTarget = "v4.11.0"
		svc.mu.Unlock()

		err := svc.ExecutePlanWithRollback(
			SelfUpdatePlan{TargetBinPath: target, StagedBinPath: staged, StagingDir: stagingDir},
			func(p SelfUpdatePlan) (func() error, string, error) {
				rb, applyErr := applyExecutableSwapWithOps(p, ops)
				return rb, p.TargetBinPath, applyErr
			},
			func(_ string) error {
				t.Fatal("activateFn must not run when swap fails")
				return nil
			},
		)
		if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, ErrRollbackBackupMissing) {
			t.Fatalf("expected ErrRollbackFailed + ErrRollbackBackupMissing, got: %v", err)
		}
		st := svc.Status(context.Background())
		if st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
		}
		if !strings.Contains(st.SelfUpdateError, "手动") {
			t.Fatalf("expected explicit manual recovery guidance in SelfUpdateError, got: %q", st.SelfUpdateError)
		}
		assertNoSensitivePathLeak(t, st.SelfUpdateError, dir, target, oldPath)
	})

	t.Run("post_swap_activation_fails_and_old_backup_corrupted_refuses_overwrite", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha.exe")
		oldPath := target + ".old"
		stagingDir := filepath.Join(dir, StagingDirPrefix+"dual-corrupt")
		staged := filepath.Join(stagingDir, "mangaalpha.exe")
		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("healthy-v4.10.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, []byte("new-v4.11.0-broken"), 0o755); err != nil {
			t.Fatal(err)
		}

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.mu.Lock()
		svc.applyActive = true
		svc.selfUpdateState = SelfUpdateStateRestarting
		svc.selfUpdateTarget = "v4.11.0"
		svc.mu.Unlock()

		activateCalls := 0
		err := svc.ExecutePlanWithRollback(
			SelfUpdatePlan{TargetBinPath: target, StagedBinPath: staged, StagingDir: stagingDir},
			func(p SelfUpdatePlan) (func() error, string, error) {
				rb, applyErr := applyExecutableSwapWithOldBackup(p)
				return rb, p.TargetBinPath, applyErr
			},
			func(_ string) error {
				activateCalls++
				// Corrupt the .old backup before rollback triggers.
				if wErr := os.WriteFile(oldPath, []byte("corrupted-backup-bytes"), 0o755); wErr != nil {
					t.Fatal(wErr)
				}
				return errors.New("new binary failed startup probe")
			},
		)
		if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, ErrRollbackBackupCorrupted) {
			t.Fatalf("expected ErrRollbackFailed + ErrRollbackBackupCorrupted, got: %v", err)
		}
		if activateCalls != 1 {
			t.Fatalf("activateCalls = %d, want 1", activateCalls)
		}
		// Must NOT overwrite target with corrupted .old backup.
		gotTarget, rErr := os.ReadFile(target)
		if rErr != nil || string(gotTarget) != "new-v4.11.0-broken" {
			t.Fatalf("target should not be overwritten by corrupted backup, got %q (err=%v)", gotTarget, rErr)
		}
		st := svc.Status(context.Background())
		if st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
		}
		if !strings.Contains(st.SelfUpdateError, "手动") || !strings.Contains(st.SelfUpdateError, "损坏") {
			t.Fatalf("expected corrupted backup manual recovery guidance, got: %q", st.SelfUpdateError)
		}
		assertNoSensitivePathLeak(t, st.SelfUpdateError, dir, target, oldPath)
	})

	for _, tc := range []struct {
		name       string
		errno      error
		wantReason string
	}{
		{name: "rollback_rename_EIO", errno: syscall.EIO, wantReason: "磁盘 I/O 错误"},
		{name: "rollback_rename_EACCES", errno: os.ErrPermission, wantReason: "权限不足"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "mangaalpha.exe")
			oldPath := target + ".old"
			stagingDir := filepath.Join(dir, StagingDirPrefix+tc.name)
			staged := filepath.Join(stagingDir, "mangaalpha.exe")
			if err := os.MkdirAll(stagingDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("healthy-v4.10.0"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(staged, []byte("new-v4.11.0"), 0o755); err != nil {
				t.Fatal(err)
			}

			ops := defaultSwapOps()
			ops.rename = func(oldp, newp string) error {
				if oldp == staged && newp == target {
					return &os.LinkError{Op: "rename", Old: oldp, New: newp, Err: syscall.EIO}
				}
				if oldp == oldPath && newp == target {
					return &os.LinkError{Op: "rename", Old: oldp, New: newp, Err: tc.errno}
				}
				return os.Rename(oldp, newp)
			}

			svc := NewService(nil, nil)
			defer svc.Close()
			svc.mu.Lock()
			svc.applyActive = true
			svc.selfUpdateState = SelfUpdateStateRestarting
			svc.selfUpdateTarget = "v4.11.0"
			svc.mu.Unlock()

			err := svc.ExecutePlanWithRollback(
				SelfUpdatePlan{TargetBinPath: target, StagedBinPath: staged, StagingDir: stagingDir},
				func(p SelfUpdatePlan) (func() error, string, error) {
					rb, applyErr := applyExecutableSwapWithOps(p, ops)
					return rb, p.TargetBinPath, applyErr
				},
				nil,
			)
			if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, tc.errno) {
				t.Fatalf("expected ErrRollbackFailed wrapping %v, got: %v", tc.errno, err)
			}
			st := svc.Status(context.Background())
			if st.SelfUpdateState != SelfUpdateStateFailed {
				t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
			}
			if !strings.Contains(st.SelfUpdateError, "手动") || !strings.Contains(st.SelfUpdateError, tc.wantReason) {
				t.Fatalf("SelfUpdateError = %q, want manual guidance + %q", st.SelfUpdateError, tc.wantReason)
			}
			assertNoSensitivePathLeak(t, st.SelfUpdateError, dir, target, oldPath)

			svc.mu.RLock()
			stillActive := svc.applyActive
			svc.mu.RUnlock()
			if stillActive {
				t.Fatal("applyActive must be false after dual-fault rollback failure")
			}
		})
	}

	t.Run("nil_service_nil_apply_and_nil_rollback_never_panic", func(t *testing.T) {
		var nilSvc *Service
		nilSvc.RecordApplyFailure(errors.New("ignored"))
		if err := nilSvc.ExecutePlanWithRollback(SelfUpdatePlan{}, nil, nil); err == nil {
			t.Fatal("expected error for nil applyFn")
		}

		svc := NewService(nil, nil)
		defer svc.Close()
		err := svc.ExecutePlanWithRollback(
			SelfUpdatePlan{},
			func(SelfUpdatePlan) (func() error, string, error) { return nil, "bin", nil },
			func(string) error { return errors.New("boom") },
		)
		if !errors.Is(err, ErrRollbackFailed) {
			t.Fatalf("expected ErrRollbackFailed when rollback callback is nil, got: %v", err)
		}
		if st := svc.Status(context.Background()); st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("expected terminal failed state, got: %+v", st)
		}
	})
}

func TestFormatApplyFailure_SanitizesAndDeduplicates(t *testing.T) {
	t.Parallel()
	if got := FormatApplyFailure(nil); got != "应用更新失败" {
		t.Fatalf("FormatApplyFailure(nil) = %q, want default message", got)
	}
	rawPath := "/home/alice/private/bin/mangaalpha"
	joined := errors.Join(
		UpdateError("启动新版本失败", &os.PathError{Op: "fork/exec", Path: rawPath, Err: os.ErrPermission}),
		ErrRollbackFailed,
		UpdateError(errMsgRollbackManualRecovery, &os.PathError{Op: "rename", Path: rawPath + ".old", Err: syscall.EIO}),
	)
	got := FormatApplyFailure(joined)
	if !strings.Contains(got, "启动新版本失败") || !strings.Contains(got, "手动") {
		t.Fatalf("FormatApplyFailure(joined) = %q, missing expected summary", got)
	}
	if strings.Contains(got, rawPath) || strings.Contains(got, "/home/alice") {
		t.Fatalf("FormatApplyFailure(joined) leaked host path in %q", got)
	}

	// End-to-end check on real applyExecutableSwapWithOldBackup rejecting existing .old backup.
	dir := t.TempDir()
	target := filepath.Join(dir, "mangaalpha.exe")
	stagingDir := filepath.Join(dir, StagingDirPrefix+"precheck-old")
	staged := filepath.Join(stagingDir, "mangaalpha.exe")
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{target, target + ".old", staged} {
		if err := os.WriteFile(p, []byte("bin"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_, oldErr := applyExecutableSwapWithOldBackup(SelfUpdatePlan{
		TargetBinPath: target,
		StagedBinPath: staged,
		StagingDir:    stagingDir,
	})
	if got := FormatApplyFailure(oldErr); got != "上一次升级的旧程序文件仍然存在" {
		t.Fatalf("FormatApplyFailure(existing .old) = %q, want %q", got, "上一次升级的旧程序文件仍然存在")
	}
	if got := FormatApplyFailure(fmt.Errorf("apply failed: %w", oldErr)); got != "上一次升级的旧程序文件仍然存在" {
		t.Fatalf("FormatApplyFailure(wrapped existing .old) = %q, want %q", got, "上一次升级的旧程序文件仍然存在")
	}

	// Arbitrary raw errors containing host paths must still be sanitized (never leaked verbatim).
	rawErr := errors.New("unexpected failure touching " + rawPath)
	sanitized := FormatApplyFailure(rawErr)
	if strings.Contains(sanitized, rawPath) || strings.Contains(sanitized, "/home/alice") {
		t.Fatalf("FormatApplyFailure(rawErr) leaked host path: %q", sanitized)
	}
	if sanitized != "应用更新失败（操作未完成）" {
		t.Fatalf("FormatApplyFailure(rawErr) = %q, want generic sanitized failure", sanitized)
	}
}
