package updater

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyWindowsSwapAndRollback(t *testing.T) {
	t.Run("swap_and_explicit_rollback", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha.exe")
		stagingDir := filepath.Join(dir, StagingDirPrefix+"swap-ok")
		staged := filepath.Join(stagingDir, "mangaalpha.exe")

		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("old-binary-v1"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, []byte("new-binary-v2"), 0o700); err != nil {
			t.Fatal(err)
		}

		plan := SelfUpdatePlan{
			TargetBinPath: target,
			StagedBinPath: staged,
			StagingDir:    stagingDir,
		}
		rollback, err := applyExecutableSwapWithOldBackup(plan)
		if err != nil {
			t.Fatalf("applyExecutableSwapWithOldBackup: %v", err)
		}
		if rollback == nil {
			t.Fatal("expected non-nil rollback function")
		}

		// 1. New binary is installed at target, previous binary is retained as .old, staging cleaned.
		gotTarget, err := os.ReadFile(target)
		if err != nil || string(gotTarget) != "new-binary-v2" {
			t.Fatalf("target after swap = %q (err=%v), want new-binary-v2", gotTarget, err)
		}
		gotOld, err := os.ReadFile(target + ".old")
		if err != nil || string(gotOld) != "old-binary-v1" {
			t.Fatalf(".old after swap = %q (err=%v), want old-binary-v1", gotOld, err)
		}
		if _, err := os.Stat(stagingDir); !os.IsNotExist(err) {
			t.Fatalf("expected staging dir %q to be cleaned up, stat err=%v", stagingDir, err)
		}

		// 2. Calling rollback() restores the old binary and clears the .old backup.
		if err := rollback(); err != nil {
			t.Fatalf("rollback(): %v", err)
		}
		restored, err := os.ReadFile(target)
		if err != nil || string(restored) != "old-binary-v1" {
			t.Fatalf("target after rollback = %q (err=%v), want old-binary-v1", restored, err)
		}
		if _, err := os.Lstat(target + ".old"); !os.IsNotExist(err) {
			t.Fatalf("expected .old to be removed after rollback, lstat err=%v", err)
		}
	})

	t.Run("rejects_existing_old_backup", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha.exe")
		oldPath := target + ".old"
		stagingDir := filepath.Join(dir, StagingDirPrefix+"existing-old")
		staged := filepath.Join(stagingDir, "mangaalpha.exe")

		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("running-binary-v1"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(oldPath, []byte("preexisting-old-sentinel"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(staged, []byte("new-binary-v2"), 0o700); err != nil {
			t.Fatal(err)
		}

		plan := SelfUpdatePlan{
			TargetBinPath: target,
			StagedBinPath: staged,
			StagingDir:    stagingDir,
		}
		rollback, err := applyExecutableSwapWithOldBackup(plan)
		if err == nil {
			t.Fatal("expected error when .old already exists")
		}
		if rollback != nil {
			t.Fatal("expected nil rollback when swap is rejected")
		}
		if !strings.Contains(err.Error(), "旧程序文件仍然存在") {
			t.Fatalf("unexpected error message: %v", err)
		}

		// Neither target nor existing .old may be overwritten.
		if got, err := os.ReadFile(target); err != nil || string(got) != "running-binary-v1" {
			t.Fatalf("target mutated on rejection: %q err=%v", got, err)
		}
		if got, err := os.ReadFile(oldPath); err != nil || string(got) != "preexisting-old-sentinel" {
			t.Fatalf(".old overwritten on rejection: %q err=%v", got, err)
		}
	})

	t.Run("missing_staged_auto_rolls_back_target", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "mangaalpha.exe")
		stagingDir := filepath.Join(dir, StagingDirPrefix+"missing-staged")
		missingStaged := filepath.Join(stagingDir, "does-not-exist.exe")

		if err := os.MkdirAll(stagingDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("original-binary-v1"), 0o700); err != nil {
			t.Fatal(err)
		}

		plan := SelfUpdatePlan{
			TargetBinPath: target,
			StagedBinPath: missingStaged,
			StagingDir:    stagingDir,
		}
		rollback, err := applyExecutableSwapWithOldBackup(plan)
		if err == nil {
			t.Fatal("expected error when staged binary is missing")
		}
		if rollback != nil {
			t.Fatal("expected nil rollback when swap failed and already rolled back")
		}

		// Target must be automatically restored from .old and .old must be gone.
		if got, err := os.ReadFile(target); err != nil || string(got) != "original-binary-v1" {
			t.Fatalf("target not auto-restored after missing staged binary: %q err=%v", got, err)
		}
		if _, err := os.Lstat(target + ".old"); !os.IsNotExist(err) {
			t.Fatalf("expected .old to be cleaned by auto-rollback, lstat err=%v", err)
		}
		if _, err := os.Stat(stagingDir); !os.IsNotExist(err) {
			t.Fatalf("expected staging dir to be cleaned up, stat err=%v", err)
		}
	})
}
