package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/updater"
)

func TestBuildWindowsRestartArgs(t *testing.T) {
	cases := []struct {
		name string
		orig []string
		pid  int
		want []string
	}{
		{
			name: "empty args adds wait-pid and open-browser=false",
			orig: nil,
			pid:  4321,
			want: []string{"--wait-pid", "4321", "--open-browser=false"},
		},
		{
			name: "preserves server flags and overrides open-browser and prior wait-pid",
			orig: []string{
				"--host", "127.0.0.1",
				"--port=25601",
				"--open-browser=true",
				"--wait-pid", "999",
				"--no-tray",
				"--data-dir", `C:\MangaAlpha\data`,
			},
			pid: 8888,
			want: []string{
				"--host", "127.0.0.1",
				"--port=25601",
				"--no-tray",
				"--data-dir", `C:\MangaAlpha\data`,
				"--wait-pid", "8888",
				"--open-browser=false",
			},
		},
		{
			name: "inserts restart flags ahead of the terminator",
			orig: []string{"--no-tray", "--", "--open-browser=true", "--wait-pid", "123"},
			pid:  777,
			want: []string{"--no-tray", "--wait-pid", "777", "--open-browser=false", "--", "--open-browser=true", "--wait-pid", "123"},
		},
		{
			name: "handles single-dash bool and equals variants",
			orig: []string{"-open-browser", "-wait-pid=123", "--open-browser", "false", "--port", "26000"},
			pid:  777,
			want: []string{"--port", "26000", "--wait-pid", "777", "--open-browser=false"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := buildWindowsRestartArgs(tc.orig, tc.pid)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("buildWindowsRestartArgs(%#v, %d) = %#v, want %#v", tc.orig, tc.pid, got, tc.want)
			}
		})
	}
}

func TestCleanupStaleUpdateDirs(t *testing.T) {
	dir := t.TempDir()
	oldExe := filepath.Join(dir, "mangaalpha.exe.old")
	staleDir := filepath.Join(dir, ".mangaalpha-update-stale")
	activeDir := filepath.Join(dir, ".mangaalpha-update-active")
	dataDir := filepath.Join(dir, "data")
	for _, path := range []string{staleDir, activeDir, dataDir} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(oldExe, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	oldTime := now.Add(-2 * time.Hour)
	if err := os.Chtimes(staleDir, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	cleanupStaleUpdateDirs(dir, now)
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Fatalf("expected stale directory removed, err=%v", err)
	}
	for _, path := range []string{oldExe, activeDir, dataDir} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("expected file or directory retained: %v", err)
		}
	}
}

func TestWaitForPIDExitNonExistent(t *testing.T) {
	start := time.Now()
	waitForPIDExit(0, 5*time.Second)
	waitForPIDExit(-1, 5*time.Second)
	if time.Since(start) > time.Second {
		t.Fatalf("expected immediate return for invalid PID")
	}
}

func TestPinWindowsRestartDataDir(t *testing.T) {
	resolved := filepath.Join(t.TempDir(), "data with spaces")
	for _, tc := range []struct {
		name, dataDir string
		args, want    []string
	}{
		{
			name:    "implicit directory comes before separator",
			dataDir: resolved,
			args:    []string{"mangaalpha.exe", "--no-tray", "--", "--data-dir=ignored"},
			want:    []string{"--data-dir=" + resolved, "--no-tray", "--wait-pid", "42", "--open-browser=false", "--", "--data-dir=ignored"},
		},
		{
			name: "explicit directory is preserved",
			args: []string{"mangaalpha.exe", "-data-dir", "custom", "--no-tray"},
			want: []string{"-data-dir", "custom", "--no-tray", "--wait-pid", "42", "--open-browser=false"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := pinRestartDataDir(tc.args, tc.dataDir)
			got := buildWindowsRestartArgs(args[1:], 42)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("restart args = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestApplyWindowsSelfUpdateRelaunchesPreviousOnPreSwapOrRollbackRecovery(t *testing.T) {
	t.Run("pre-swap failure relaunches intact previous exe", func(t *testing.T) {
		var launched []string
		err := applyWindowsSelfUpdateWithOps(
			updater.SelfUpdatePlan{TargetBinPath: `C:\app\mangaalpha.exe`},
			`C:\app\mangaalpha.exe`,
			[]string{`C:\app\mangaalpha.exe`, "--no-tray"},
			`C:\app\data`,
			42,
			func(updater.SelfUpdatePlan) (func() error, string, error) {
				return nil, "", updater.UpdateError("保留旧程序失败", errors.New("busy"))
			},
			func(exe string, args []string) error {
				launched = append(launched, exe)
				return nil
			},
			nil,
		)
		if err == nil {
			t.Fatal("expected pre-swap error to be returned")
		}
		if len(launched) != 1 || launched[0] != `C:\app\mangaalpha.exe` {
			t.Fatalf("expected intact previous exe relaunch, got %v", launched)
		}
	})

	t.Run("new exe start failure rolls back and relaunches restored old exe", func(t *testing.T) {
		var launched []string
		rolledBack := false
		startCalls := 0
		err := applyWindowsSelfUpdateWithOps(
			updater.SelfUpdatePlan{TargetBinPath: `C:\app\mangaalpha.exe`},
			`C:\app\mangaalpha.exe`,
			[]string{`C:\app\mangaalpha.exe`, "--no-tray"},
			`C:\app\data`,
			42,
			func(updater.SelfUpdatePlan) (func() error, string, error) {
				return func() error {
					rolledBack = true
					return nil
				}, `C:\app\mangaalpha.exe`, nil
			},
			func(exe string, args []string) error {
				startCalls++
				launched = append(launched, exe)
				if startCalls == 1 {
					return errors.New("corrupt new binary")
				}
				return nil
			},
			nil,
		)
		if err == nil || !rolledBack {
			t.Fatalf("expected error + rollback, got err=%v rolledBack=%v", err, rolledBack)
		}
		if len(launched) != 2 {
			t.Fatalf("expected failed start + restored old exe relaunch (2 calls), got %v", launched)
		}
	})

	t.Run("double fault rollback failure must NOT relaunch", func(t *testing.T) {
		startCalls := 0
		err := applyWindowsSelfUpdateWithOps(
			updater.SelfUpdatePlan{TargetBinPath: `C:\app\mangaalpha.exe`},
			`C:\app\mangaalpha.exe`,
			[]string{`C:\app\mangaalpha.exe`},
			`C:\app\data`,
			42,
			func(updater.SelfUpdatePlan) (func() error, string, error) {
				return func() error { return updater.ErrRollbackFailed }, `C:\app\mangaalpha.exe`, nil
			},
			func(exe string, args []string) error {
				startCalls++
				return errors.New("boom")
			},
			nil,
		)
		if !errors.Is(err, updater.ErrRollbackFailed) {
			t.Fatalf("expected ErrRollbackFailed, got %v", err)
		}
		if startCalls != 1 {
			t.Fatalf("double fault must not attempt second launch, got %d start calls", startCalls)
		}
	})

	containsWaitPID := func(args []string) bool {
		for _, a := range args {
			if a == "--wait-pid" {
				return true
			}
		}
		return false
	}

	t.Run("headless mode preserves --wait-pid on pre-swap and rollback relaunch", func(t *testing.T) {
		var preSwapArgs []string
		_ = applyWindowsSelfUpdateWithOps(
			updater.SelfUpdatePlan{TargetBinPath: `C:\app\mangaalpha.exe`},
			`C:\app\mangaalpha.exe`,
			[]string{`C:\app\mangaalpha.exe`, "--no-tray"},
			`C:\app\data`,
			42,
			func(updater.SelfUpdatePlan) (func() error, string, error) {
				return nil, "", updater.UpdateError("保留旧程序失败", errors.New("busy"))
			},
			func(_ string, args []string) error {
				preSwapArgs = append([]string(nil), args...)
				return nil
			},
			nil,
		)
		if !containsWaitPID(preSwapArgs) {
			t.Fatalf("headless pre-swap relaunch args = %v, want --wait-pid", preSwapArgs)
		}

		var startArgs [][]string
		_ = applyWindowsSelfUpdateWithOps(
			updater.SelfUpdatePlan{TargetBinPath: `C:\app\mangaalpha.exe`},
			`C:\app\mangaalpha.exe`,
			[]string{`C:\app\mangaalpha.exe`, "--no-tray"},
			`C:\app\data`,
			42,
			func(updater.SelfUpdatePlan) (func() error, string, error) {
				return func() error { return nil }, `C:\app\mangaalpha.exe`, nil
			},
			func(_ string, args []string) error {
				startArgs = append(startArgs, append([]string(nil), args...))
				if len(startArgs) == 1 {
					return errors.New("corrupt")
				}
				return nil
			},
			nil,
		)
		if len(startArgs) != 2 || !containsWaitPID(startArgs[0]) || !containsWaitPID(startArgs[1]) {
			t.Fatalf("headless rollback args = %v, want --wait-pid on both attempts", startArgs)
		}
	})

	t.Run("tray mode omits --wait-pid on pre-swap and rollback relaunch to avoid 30s dialog hang", func(t *testing.T) {
		var dialogCalls int
		dialog := func(_, _ string) { dialogCalls++ }

		var preSwapArgs []string
		_ = applyWindowsSelfUpdateWithOps(
			updater.SelfUpdatePlan{TargetBinPath: `C:\app\mangaalpha.exe`},
			`C:\app\mangaalpha.exe`,
			[]string{`C:\app\mangaalpha.exe`},
			`C:\app\data`,
			42,
			func(updater.SelfUpdatePlan) (func() error, string, error) {
				return nil, "", updater.UpdateError("保留旧程序失败", errors.New("busy"))
			},
			func(_ string, args []string) error {
				preSwapArgs = append([]string(nil), args...)
				return nil
			},
			dialog,
		)
		if containsWaitPID(preSwapArgs) {
			t.Fatalf("tray pre-swap relaunch args = %v, must omit --wait-pid", preSwapArgs)
		}
		if dialogCalls != 1 {
			t.Fatalf("expected 1 tray dialog on pre-swap failure, got %d", dialogCalls)
		}

		var startArgs [][]string
		_ = applyWindowsSelfUpdateWithOps(
			updater.SelfUpdatePlan{TargetBinPath: `C:\app\mangaalpha.exe`},
			`C:\app\mangaalpha.exe`,
			[]string{`C:\app\mangaalpha.exe`},
			`C:\app\data`,
			42,
			func(updater.SelfUpdatePlan) (func() error, string, error) {
				return func() error { return nil }, `C:\app\mangaalpha.exe`, nil
			},
			func(_ string, args []string) error {
				startArgs = append(startArgs, append([]string(nil), args...))
				if len(startArgs) == 1 {
					return errors.New("corrupt")
				}
				return nil
			},
			dialog,
		)
		if len(startArgs) != 2 {
			t.Fatalf("expected 2 start attempts in tray rollback, got %v", startArgs)
		}
		if !containsWaitPID(startArgs[0]) {
			t.Fatalf("tray initial new-binary launch args = %v, want --wait-pid", startArgs[0])
		}
		if containsWaitPID(startArgs[1]) {
			t.Fatalf("tray rollback relaunch args = %v, must omit --wait-pid", startArgs[1])
		}
		if dialogCalls != 2 {
			t.Fatalf("expected 2 tray dialogs total, got %d", dialogCalls)
		}
	})
}
