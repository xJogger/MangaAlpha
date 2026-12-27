//go:build !windows

package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestUnixStandaloneSwapAndRollbackDualFaults(t *testing.T) {
	t.Run("midway_rename_failure_leaves_original_intact_and_cleans_prev", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha")
		prevPath := target + ".prev"
		stagingDir := filepath.Join(dir, StagingDirPrefix+"unix-midway")
		staged := filepath.Join(stagingDir, "mangaalpha")
		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("healthy-unix-v4.10.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, []byte("new-unix-v4.11.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		origSHA256, err := sha256File(target)
		if err != nil {
			t.Fatal(err)
		}

		ops := defaultSwapOps()
		ops.rename = func(oldp, newp string) error {
			if oldp == staged && newp == target {
				return &os.LinkError{Op: "rename", Old: oldp, New: newp, Err: syscall.EIO}
			}
			return os.Rename(oldp, newp)
		}

		rb, execTarget, err := applyUnixPlanWithOps(SelfUpdatePlan{
			Layout:        LayoutStandalone,
			TargetBinPath: target,
			StagedBinPath: staged,
			StagingDir:    stagingDir,
		}, ops)
		if err == nil || rb != nil || execTarget != "" {
			t.Fatalf("expected clean failure on midway rename EIO, got rbNonNil=%v target=%q err=%v", rb != nil, execTarget, err)
		}
		assertNoSensitivePathLeak(t, err.Error(), dir, target, staged)

		gotSHA256, err := sha256File(target)
		if err != nil || gotSHA256 != origSHA256 {
			t.Fatalf("original binary SHA-256 = %s (err=%v), want %s", gotSHA256, err, origSHA256)
		}
		info, err := os.Stat(target)
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("original binary perms = %o (err=%v), want 0755", info.Mode().Perm(), err)
		}
		if _, err := os.Lstat(prevPath); !os.IsNotExist(err) {
			t.Fatalf("expected .prev removed after failed swap, err=%v", err)
		}
		if _, err := os.Stat(stagingDir); !os.IsNotExist(err) {
			t.Fatalf("expected staging dir cleaned, err=%v", err)
		}
	})

	t.Run("post_swap_exec_failure_auto_rollbacks_and_is_idempotent", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha")
		stagingDir := filepath.Join(dir, StagingDirPrefix+"unix-exec-fail")
		staged := filepath.Join(stagingDir, "mangaalpha")
		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("healthy-unix-v4.10.0"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, []byte("broken-unix-v4.11.0"), 0o755); err != nil {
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

		var capturedRollback func() error
		activateCalls := 0
		err = svc.ExecutePlanWithRollback(
			SelfUpdatePlan{
				Layout:        LayoutStandalone,
				TargetBinPath: target,
				StagedBinPath: staged,
				StagingDir:    stagingDir,
			},
			func(p SelfUpdatePlan) (func() error, string, error) {
				rb, execT, applyErr := ApplyUnixPlan(p)
				capturedRollback = rb
				return rb, execT, applyErr
			},
			func(execT string) error {
				activateCalls++
				if execT != target {
					t.Fatalf("execTarget = %q, want %q", execT, target)
				}
				return &os.PathError{Op: "exec", Path: execT, Err: syscall.ENOEXEC}
			},
		)
		if err == nil {
			t.Fatal("expected activation error")
		}
		if errors.Is(err, ErrRollbackFailed) {
			t.Fatalf("expected automatic rollback to succeed, got: %v", err)
		}
		if activateCalls != 1 {
			t.Fatalf("activateCalls = %d, want 1", activateCalls)
		}
		gotSHA256, err := sha256File(target)
		if err != nil || gotSHA256 != origSHA256 {
			t.Fatalf("restored binary SHA-256 = %s (err=%v), want %s", gotSHA256, err, origSHA256)
		}
		info, err := os.Stat(target)
		if err != nil || info.Mode().Perm() != 0o750 {
			t.Fatalf("restored binary perms = %o (err=%v), want 0750", info.Mode().Perm(), err)
		}
		if _, err := os.Lstat(target + ".prev"); !os.IsNotExist(err) {
			t.Fatalf("expected .prev removed after rollback, err=%v", err)
		}
		// Calling rollback a second time must be a safe idempotent no-op.
		if capturedRollback == nil {
			t.Fatal("expected rollback callback")
		}
		if secondErr := capturedRollback(); secondErr != nil {
			t.Fatalf("second rollback() call returned unexpected error: %v", secondErr)
		}

		st := svc.Status(context.Background())
		if st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
		}
		assertNoSensitivePathLeak(t, st.SelfUpdateError, dir, target)
	})

	for _, tc := range []struct {
		name         string
		faultKind    string
		wantSentinel error
		wantReason   string
	}{
		{
			name:         "prev_backup_missing",
			faultKind:    "missing",
			wantSentinel: ErrRollbackBackupMissing,
			wantReason:   "缺失",
		},
		{
			name:         "prev_backup_corrupted",
			faultKind:    "corrupted",
			wantSentinel: ErrRollbackBackupCorrupted,
			wantReason:   "损坏",
		},
		{
			name:         "rollback_rename_EIO",
			faultKind:    "eio",
			wantSentinel: syscall.EIO,
			wantReason:   "磁盘 I/O 错误",
		},
		{
			name:         "rollback_rename_EACCES",
			faultKind:    "eacces",
			wantSentinel: os.ErrPermission,
			wantReason:   "权限不足",
		},
	} {
		t.Run("secondary_fault_"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "mangaalpha")
			prevPath := target + ".prev"
			stagingDir := filepath.Join(dir, StagingDirPrefix+tc.name)
			staged := filepath.Join(stagingDir, "mangaalpha")
			if err := os.MkdirAll(stagingDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(target, []byte("healthy-unix-v4.10.0"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(staged, []byte("broken-unix-v4.11.0"), 0o755); err != nil {
				t.Fatal(err)
			}

			ops := defaultSwapOps()
			ops.rename = func(oldp, newp string) error {
				if oldp == prevPath && newp == target {
					switch tc.faultKind {
					case "eio":
						return &os.LinkError{Op: "rename", Old: oldp, New: newp, Err: syscall.EIO}
					case "eacces":
						return &os.LinkError{Op: "rename", Old: oldp, New: newp, Err: os.ErrPermission}
					}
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

			activateCalls := 0
			err := svc.ExecutePlanWithRollback(
				SelfUpdatePlan{
					Layout:        LayoutStandalone,
					TargetBinPath: target,
					StagedBinPath: staged,
					StagingDir:    stagingDir,
				},
				func(p SelfUpdatePlan) (func() error, string, error) {
					return applyUnixPlanWithOps(p, ops)
				},
				func(_ string) error {
					activateCalls++
					switch tc.faultKind {
					case "missing":
						_ = os.Remove(prevPath)
					case "corrupted":
						if wErr := os.WriteFile(prevPath, []byte("corrupted-prev-bytes"), 0o755); wErr != nil {
							t.Fatal(wErr)
						}
					}
					return errors.New("simulated post-swap exec crash")
				},
			)
			if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, tc.wantSentinel) {
				t.Fatalf("expected ErrRollbackFailed + %v, got: %v", tc.wantSentinel, err)
			}
			if activateCalls != 1 {
				t.Fatalf("activateCalls = %d, want 1 (must not loop)", activateCalls)
			}
			if tc.faultKind == "corrupted" {
				// Refuses to overwrite target with a corrupted backup file.
				got, rErr := os.ReadFile(target)
				if rErr != nil || string(got) != "broken-unix-v4.11.0" {
					t.Fatalf("target should not be overwritten by corrupted .prev, got %q (err=%v)", got, rErr)
				}
			}

			st := svc.Status(context.Background())
			if st.SelfUpdateState != SelfUpdateStateFailed {
				t.Fatalf("SelfUpdateState = %q, want failed (must not wedge in installing/restarting)", st.SelfUpdateState)
			}
			if !strings.Contains(st.SelfUpdateError, "手动") || !strings.Contains(st.SelfUpdateError, tc.wantReason) {
				t.Fatalf("SelfUpdateError = %q, want manual recovery guidance + %q", st.SelfUpdateError, tc.wantReason)
			}
			assertNoSensitivePathLeak(t, st.SelfUpdateError, dir, target, prevPath)

			svc.mu.RLock()
			stillActive := svc.applyActive
			svc.mu.RUnlock()
			if stillActive {
				t.Fatal("applyActive must be false after dual-fault rollback failure")
			}
		})
	}
}

func TestUnixSymlinkCurrentRollbackDualFaults(t *testing.T) {
	setupSymlinkLayout := func(t *testing.T) (base, oldBin, currentLink string, plan SelfUpdatePlan, origSHA256 string) {
		t.Helper()
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		releases := filepath.Join(base, "releases")
		oldDir := filepath.Join(releases, "v4.10.0")
		stagingDir := filepath.Join(releases, StagingDirPrefix+"sym-df")
		for _, d := range []string{oldDir, stagingDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		oldBin = filepath.Join(oldDir, "mangaalpha")
		stagedBin := filepath.Join(stagingDir, "mangaalpha")
		if err := os.WriteFile(oldBin, []byte("healthy-symlink-v4.10.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(stagedBin, []byte("broken-symlink-v4.11.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		origSHA256, err = sha256File(oldBin)
		if err != nil {
			t.Fatal(err)
		}
		currentLink = filepath.Join(base, "current")
		if err := os.Symlink(filepath.Join("releases", "v4.10.0"), currentLink); err != nil {
			t.Fatal(err)
		}
		plan = SelfUpdatePlan{
			TargetVersion:   "v4.11.0",
			Layout:          LayoutSymlinkCurrent,
			StagedBinPath:   stagedBin,
			StagingDir:      stagingDir,
			BaseDir:         base,
			ReleasesDir:     releases,
			CurrentLinkPath: currentLink,
			BinaryName:      "mangaalpha",
			CurrentRelDir:   oldDir,
		}
		return base, oldBin, currentLink, plan, origSHA256
	}

	t.Run("activation_failure_auto_restores_current_symlink_and_cleans_new_release", func(t *testing.T) {
		base, oldBin, currentLink, plan, origSHA256 := setupSymlinkLayout(t)
		svc := NewService(nil, nil)
		defer svc.Close()
		svc.mu.Lock()
		svc.applyActive = true
		svc.selfUpdateState = SelfUpdateStateRestarting
		svc.mu.Unlock()

		err := svc.ExecutePlanWithRollback(plan, ApplyUnixPlan, func(_ string) error {
			return errors.New("new symlink release crashed")
		})
		if err == nil || errors.Is(err, ErrRollbackFailed) {
			t.Fatalf("expected primary activation error with clean rollback, got: %v", err)
		}
		linkTarget, err := os.Readlink(currentLink)
		if err != nil || linkTarget != filepath.Join("releases", "v4.10.0") {
			t.Fatalf("current symlink after rollback = %q (err=%v), want releases/v4.10.0", linkTarget, err)
		}
		gotSHA256, err := sha256File(oldBin)
		if err != nil || gotSHA256 != origSHA256 {
			t.Fatalf("old release binary SHA-256 = %s (err=%v), want %s", gotSHA256, err, origSHA256)
		}
		if _, err := os.Lstat(filepath.Join(base, "releases", "v4.11.0")); !os.IsNotExist(err) {
			t.Fatalf("expected failed new release dir removed after rollback, err=%v", err)
		}
		if st := svc.Status(context.Background()); st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
		}
	})

	t.Run("rollback_fails_when_previous_release_dir_missing", func(t *testing.T) {
		base, _, _, plan, _ := setupSymlinkLayout(t)
		svc := NewService(nil, nil)
		defer svc.Close()
		svc.mu.Lock()
		svc.applyActive = true
		svc.selfUpdateState = SelfUpdateStateRestarting
		svc.mu.Unlock()

		err := svc.ExecutePlanWithRollback(plan, ApplyUnixPlan, func(_ string) error {
			// Remove previous release directory before rollback runs.
			_ = os.RemoveAll(plan.CurrentRelDir)
			return errors.New("new release failed")
		})
		if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, ErrRollbackBackupMissing) {
			t.Fatalf("expected ErrRollbackFailed + ErrRollbackBackupMissing, got: %v", err)
		}
		st := svc.Status(context.Background())
		if st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
		}
		if !strings.Contains(st.SelfUpdateError, "手动") {
			t.Fatalf("expected manual recovery guidance, got: %q", st.SelfUpdateError)
		}
		assertNoSensitivePathLeak(t, st.SelfUpdateError, base)
	})

	t.Run("rollback_symlink_rename_returns_EIO", func(t *testing.T) {
		base, _, currentLink, plan, _ := setupSymlinkLayout(t)
		renameToCurrentCount := 0
		ops := defaultSwapOps()
		ops.rename = func(oldp, newp string) error {
			if newp == currentLink {
				renameToCurrentCount++
				if renameToCurrentCount == 2 {
					return &os.LinkError{Op: "rename", Old: oldp, New: newp, Err: syscall.EIO}
				}
			}
			return os.Rename(oldp, newp)
		}

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.mu.Lock()
		svc.applyActive = true
		svc.selfUpdateState = SelfUpdateStateRestarting
		svc.mu.Unlock()

		err := svc.ExecutePlanWithRollback(
			plan,
			func(p SelfUpdatePlan) (func() error, string, error) {
				return applyUnixPlanWithOps(p, ops)
			},
			func(_ string) error { return errors.New("new release failed") },
		)
		if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, syscall.EIO) {
			t.Fatalf("expected ErrRollbackFailed wrapping EIO, got: %v", err)
		}
		st := svc.Status(context.Background())
		if st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
		}
		if !strings.Contains(st.SelfUpdateError, "手动") || !strings.Contains(st.SelfUpdateError, "磁盘 I/O 错误") {
			t.Fatalf("SelfUpdateError = %q, want manual recovery guidance + I/O error", st.SelfUpdateError)
		}
		assertNoSensitivePathLeak(t, st.SelfUpdateError, base, currentLink)
	})

	t.Run("rollback_fails_when_previous_binary_missing_and_preserves_new_release", func(t *testing.T) {
		base, oldBin, currentLink, plan, _ := setupSymlinkLayout(t)
		newVerDir := filepath.Join(base, "releases", "v4.11.0")
		newBin := filepath.Join(newVerDir, "mangaalpha")

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.mu.Lock()
		svc.applyActive = true
		svc.selfUpdateState = SelfUpdateStateRestarting
		svc.selfUpdateTarget = "v4.11.0"
		svc.mu.Unlock()

		err := svc.ExecutePlanWithRollback(plan, ApplyUnixPlan, func(_ string) error {
			// Delete only the old binary while leaving the old release directory intact.
			if rErr := os.Remove(oldBin); rErr != nil {
				t.Fatal(rErr)
			}
			return errors.New("new release activation failed")
		})
		if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, ErrRollbackBackupMissing) {
			t.Fatalf("expected ErrRollbackFailed + ErrRollbackBackupMissing when old binary is deleted, got: %v", err)
		}
		// Must NOT switch current symlink back to the broken old release directory.
		linkTarget, lErr := os.Readlink(currentLink)
		if lErr != nil || linkTarget != filepath.Join("releases", "v4.11.0") {
			t.Fatalf("current symlink = %q (err=%v), want preserved releases/v4.11.0", linkTarget, lErr)
		}
		// Must NOT delete the new release directory/binary on rollback failure.
		if gotNew, rErr := os.ReadFile(newBin); rErr != nil || string(gotNew) != "broken-symlink-v4.11.0" {
			t.Fatalf("new release binary should be preserved on failed rollback, got %q (err=%v)", gotNew, rErr)
		}
		st := svc.Status(context.Background())
		if st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
		}
		if !strings.Contains(st.SelfUpdateError, "手动") || !strings.Contains(st.SelfUpdateError, "缺失") {
			t.Fatalf("SelfUpdateError = %q, want manual recovery guidance + missing reason", st.SelfUpdateError)
		}
		assertNoSensitivePathLeak(t, st.SelfUpdateError, base, oldBin, newBin, currentLink)
	})

	t.Run("rollback_fails_when_previous_binary_corrupted_and_preserves_new_release", func(t *testing.T) {
		base, oldBin, currentLink, plan, _ := setupSymlinkLayout(t)
		newVerDir := filepath.Join(base, "releases", "v4.11.0")
		newBin := filepath.Join(newVerDir, "mangaalpha")

		svc := NewService(nil, nil)
		defer svc.Close()
		svc.mu.Lock()
		svc.applyActive = true
		svc.selfUpdateState = SelfUpdateStateRestarting
		svc.selfUpdateTarget = "v4.11.0"
		svc.mu.Unlock()

		err := svc.ExecutePlanWithRollback(plan, ApplyUnixPlan, func(_ string) error {
			// Tamper with the old release binary bytes before rollback runs.
			if wErr := os.WriteFile(oldBin, []byte("tampered-corrupt-v4.10.0"), 0o755); wErr != nil {
				t.Fatal(wErr)
			}
			return errors.New("new release activation failed")
		})
		if !errors.Is(err, ErrRollbackFailed) || !errors.Is(err, ErrRollbackBackupCorrupted) {
			t.Fatalf("expected ErrRollbackFailed + ErrRollbackBackupCorrupted when old binary is tampered, got: %v", err)
		}
		// Must NOT switch current symlink back to the corrupted old release directory.
		linkTarget, lErr := os.Readlink(currentLink)
		if lErr != nil || linkTarget != filepath.Join("releases", "v4.11.0") {
			t.Fatalf("current symlink = %q (err=%v), want preserved releases/v4.11.0", linkTarget, lErr)
		}
		// Must NOT delete the new release directory/binary on rollback failure.
		if gotNew, rErr := os.ReadFile(newBin); rErr != nil || string(gotNew) != "broken-symlink-v4.11.0" {
			t.Fatalf("new release binary should be preserved on failed rollback, got %q (err=%v)", gotNew, rErr)
		}
		st := svc.Status(context.Background())
		if st.SelfUpdateState != SelfUpdateStateFailed {
			t.Fatalf("SelfUpdateState = %q, want failed", st.SelfUpdateState)
		}
		if !strings.Contains(st.SelfUpdateError, "手动") || !strings.Contains(st.SelfUpdateError, "损坏") {
			t.Fatalf("SelfUpdateError = %q, want manual recovery guidance + corrupted reason", st.SelfUpdateError)
		}
		assertNoSensitivePathLeak(t, st.SelfUpdateError, base, oldBin, newBin, currentLink)
	})
}

func TestFormatApplyFailure_PreservesUnixStaticPrecheckMessages(t *testing.T) {
	t.Parallel()
	// 1. Unsupported Unix layout.
	_, _, err := ApplyUnixPlan(SelfUpdatePlan{Layout: "unknown_layout"})
	if got := FormatApplyFailure(err); got != "不支持当前 Unix 自升级布局" {
		t.Fatalf("FormatApplyFailure(unsupported layout) = %q, want %q", got, "不支持当前 Unix 自升级布局")
	}

	makeBase := func(t *testing.T) (base, releases, oldDir, currentLink, stageDir, stagedBin string) {
		t.Helper()
		var e error
		base, e = filepath.EvalSymlinks(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		releases = filepath.Join(base, "releases")
		oldDir = filepath.Join(releases, "v4.10.0")
		stageDir = filepath.Join(releases, StagingDirPrefix+"precheck")
		for _, d := range []string{oldDir, stageDir} {
			if e := os.MkdirAll(d, 0o755); e != nil {
				t.Fatal(e)
			}
		}
		if e := os.WriteFile(filepath.Join(oldDir, "mangaalpha"), []byte("old"), 0o755); e != nil {
			t.Fatal(e)
		}
		stagedBin = filepath.Join(stageDir, "mangaalpha")
		if e := os.WriteFile(stagedBin, []byte("new"), 0o755); e != nil {
			t.Fatal(e)
		}
		currentLink = filepath.Join(base, "current")
		if e := os.Symlink(filepath.Join("releases", "v4.10.0"), currentLink); e != nil {
			t.Fatal(e)
		}
		return
	}

	// 2. Current release directory changed concurrently.
	{
		base, releases, _, currentLink, stageDir, stagedBin := makeBase(t)
		_, _, dirChangedErr := ApplyUnixPlan(SelfUpdatePlan{
			TargetVersion:   "v4.11.0",
			Layout:          LayoutSymlinkCurrent,
			StagedBinPath:   stagedBin,
			StagingDir:      stageDir,
			BaseDir:         base,
			ReleasesDir:     releases,
			CurrentLinkPath: currentLink,
			BinaryName:      "mangaalpha",
			CurrentRelDir:   filepath.Join(releases, "v4.9.0"),
		})
		if got := FormatApplyFailure(dirChangedErr); got != "当前版本目录已被其他进程更改" {
			t.Fatalf("FormatApplyFailure(dir changed) = %q, want %q", got, "当前版本目录已被其他进程更改")
		}
	}

	// 3. Invalid target version / binary name.
	{
		base, releases, oldDir, currentLink, stageDir, stagedBin := makeBase(t)
		_, _, badNameErr := ApplyUnixPlan(SelfUpdatePlan{
			TargetVersion:   "../escape",
			Layout:          LayoutSymlinkCurrent,
			StagedBinPath:   stagedBin,
			StagingDir:      stageDir,
			BaseDir:         base,
			ReleasesDir:     releases,
			CurrentLinkPath: currentLink,
			BinaryName:      "mangaalpha",
			CurrentRelDir:   oldDir,
		})
		if got := FormatApplyFailure(badNameErr); got != "版本目录或程序文件名无效" {
			t.Fatalf("FormatApplyFailure(invalid name) = %q, want %q", got, "版本目录或程序文件名无效")
		}
	}

	// 4. Target version directory already exists.
	{
		base, releases, oldDir, currentLink, stageDir, stagedBin := makeBase(t)
		if e := os.MkdirAll(filepath.Join(releases, "v4.11.0"), 0o755); e != nil {
			t.Fatal(e)
		}
		_, _, existsErr := ApplyUnixPlan(SelfUpdatePlan{
			TargetVersion:   "v4.11.0",
			Layout:          LayoutSymlinkCurrent,
			StagedBinPath:   stagedBin,
			StagingDir:      stageDir,
			BaseDir:         base,
			ReleasesDir:     releases,
			CurrentLinkPath: currentLink,
			BinaryName:      "mangaalpha",
			CurrentRelDir:   oldDir,
		})
		if got := FormatApplyFailure(existsErr); got != "目标版本目录已存在" {
			t.Fatalf("FormatApplyFailure(existing target dir) = %q, want %q", got, "目标版本目录已存在")
		}
	}

	// 5. Current symlink target changed concurrently before atomic rename.
	{
		base, releases, oldDir, currentLink, stageDir, stagedBin := makeBase(t)
		ops := defaultSwapOps()
		readlinkCalls := 0
		ops.readlink = func(name string) (string, error) {
			readlinkCalls++
			if name == currentLink && readlinkCalls == 2 {
				return filepath.Join("releases", "v4.9.9"), nil
			}
			return os.Readlink(name)
		}
		_, _, linkChangedErr := applyUnixPlanWithOps(SelfUpdatePlan{
			TargetVersion:   "v4.11.0",
			Layout:          LayoutSymlinkCurrent,
			StagedBinPath:   stagedBin,
			StagingDir:      stageDir,
			BaseDir:         base,
			ReleasesDir:     releases,
			CurrentLinkPath: currentLink,
			BinaryName:      "mangaalpha",
			CurrentRelDir:   oldDir,
		}, ops)
		if got := FormatApplyFailure(linkChangedErr); got != "当前版本链接已被其他进程更改" {
			t.Fatalf("FormatApplyFailure(link changed) = %q, want %q", got, "当前版本链接已被其他进程更改")
		}
	}
}
