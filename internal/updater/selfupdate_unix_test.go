//go:build !windows

package updater

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApplyUnixPlan_StandaloneAndRollback(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "mangaalpha")
	if err := os.WriteFile(target, []byte("old-v3.4.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	stagingDir := filepath.Join(dir, ".mangaalpha-update-test")
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(stagingDir, "mangaalpha")
	if err := os.WriteFile(staged, []byte("new-v3.5.0"), 0o755); err != nil {
		t.Fatal(err)
	}

	plan := SelfUpdatePlan{
		TargetVersion: "v3.5.0",
		Layout:        LayoutStandalone,
		StagedBinPath: staged,
		StagingDir:    stagingDir,
		TargetBinPath: target,
		BinaryName:    "mangaalpha",
	}

	rollback, execTarget, err := ApplyUnixPlan(plan)
	if err != nil {
		t.Fatalf("ApplyUnixPlan standalone: %v", err)
	}
	if execTarget != target {
		t.Fatalf("execTarget = %q, want %q", execTarget, target)
	}
	if got, _ := os.ReadFile(target); string(got) != "new-v3.5.0" {
		t.Fatalf("target binary = %q, want new-v3.5.0", got)
	}
	if gotPrev, _ := os.ReadFile(target + ".prev"); string(gotPrev) != "old-v3.4.0" {
		t.Fatalf(".prev backup = %q, want old-v3.4.0", gotPrev)
	}
	if _, err := os.Stat(stagingDir); !os.IsNotExist(err) {
		t.Fatalf("expected stagingDir removed, stat err=%v", err)
	}

	if err := rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "old-v3.4.0" {
		t.Fatalf("rolled back binary = %q, want old-v3.4.0", got)
	}
}

func TestApplyUnixPlan_SymlinkCurrentRelativeAndAbsolute(t *testing.T) {
	for _, absStyle := range []bool{false, true} {
		name := "relative"
		if absStyle {
			name = "absolute"
		}
		t.Run(name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			oldRelDir := filepath.Join(base, "releases", "v3.4.0")
			if err := os.MkdirAll(oldRelDir, 0o755); err != nil {
				t.Fatal(err)
			}
			oldBin := filepath.Join(oldRelDir, "fake-komga-115")
			if err := os.WriteFile(oldBin, []byte("old-v3.4.0"), 0o755); err != nil {
				t.Fatal(err)
			}
			currentLink := filepath.Join(base, "current")
			var origTarget string
			if absStyle {
				origTarget = oldRelDir
			} else {
				// An extra link can hide the physical version name in argv[0].
				alias := filepath.Join(base, "releases", "previous")
				if err := os.Symlink("v3.4.0", alias); err != nil {
					t.Fatal(err)
				}
				origTarget = filepath.Join("releases", "previous")
			}
			if err := os.Symlink(origTarget, currentLink); err != nil {
				t.Fatal(err)
			}

			capRes := DetectSelfUpdateCapability(EnvProbe{
				GOOS:           "linux",
				GOARCH:         "amd64",
				CurrentVersion: "v3.4.0",
				ExecutablePath: oldBin, // simulates Linux /proc/self/exe symlink resolution
				Args0:          filepath.Join(currentLink, "fake-komga-115"),
				TempDir:        "/nonexistent-tmp",
			})
			if !capRes.Supported || capRes.Layout != LayoutSymlinkCurrent || capRes.SymlinkIsAbs != absStyle {
				t.Fatalf("unexpected capability: %+v", capRes)
			}

			insideCurrent := DetectSelfUpdateCapability(EnvProbe{
				GOOS: "linux", GOARCH: "amd64", CurrentVersion: "v3.4.0",
				ExecutablePath: oldBin, Args0: "./fake-komga-115", WorkingDir: oldRelDir,
			})
			baseDir, releasesDir := CurrentReleaseDirs(oldBin)
			if !insideCurrent.Supported || insideCurrent.Layout != LayoutSymlinkCurrent ||
				insideCurrent.CurrentLinkPath != currentLink || baseDir != base || releasesDir != filepath.Join(base, "releases") {
				t.Fatalf("physical working directory did not preserve the current layout: %+v", insideCurrent)
			}

			stagingDir := filepath.Join(releasesDir, ".mangaalpha-update-sym")
			_ = os.MkdirAll(stagingDir, 0o700)
			staged := filepath.Join(stagingDir, "mangaalpha")
			if err := os.WriteFile(staged, []byte("new-v3.5.0"), 0o755); err != nil {
				t.Fatal(err)
			}

			plan := SelfUpdatePlan{
				TargetVersion:   "v3.5.0",
				Layout:          capRes.Layout,
				StagedBinPath:   staged,
				StagingDir:      stagingDir,
				BaseDir:         capRes.BaseDir,
				ReleasesDir:     capRes.ReleasesDir,
				CurrentLinkPath: capRes.CurrentLinkPath,
				BinaryName:      capRes.BinaryName,
				CurrentRelDir:   capRes.CurrentRelDir,
			}

			rollback, execTarget, err := ApplyUnixPlan(plan)
			if err != nil {
				t.Fatalf("ApplyUnixPlan symlink_current: %v", err)
			}
			wantExec := filepath.Join(currentLink, "fake-komga-115")
			if execTarget != wantExec {
				t.Fatalf("execTarget = %q, want %q", execTarget, wantExec)
			}

			gotLinkTarget, err := os.Readlink(currentLink)
			if err != nil {
				t.Fatal(err)
			}
			wantLinkTarget := filepath.Join("releases", "v3.5.0")
			if absStyle {
				wantLinkTarget = filepath.Join(base, "releases", "v3.5.0")
			}
			if gotLinkTarget != wantLinkTarget {
				t.Fatalf("current link target = %q, want %q", gotLinkTarget, wantLinkTarget)
			}

			if gotNew, _ := os.ReadFile(execTarget); string(gotNew) != "new-v3.5.0" {
				t.Fatalf("new binary through current link = %q, want new-v3.5.0", gotNew)
			}
			// Old release directory MUST remain intact for rollback.
			if gotOld, _ := os.ReadFile(oldBin); string(gotOld) != "old-v3.4.0" {
				t.Fatalf("old release binary altered: %q", gotOld)
			}

			if err := rollback(); err != nil {
				t.Fatalf("rollback symlink: %v", err)
			}
			afterRollback, _ := os.Readlink(currentLink)
			if afterRollback != origTarget {
				t.Fatalf("after rollback link = %q, want %q", afterRollback, origTarget)
			}
		})
	}
}

func TestApplyUnixPlanPreservesExistingRelease(t *testing.T) {
	for _, scenario := range []string{"existing directory", "symlink to active release", "unreadable current link"} {
		t.Run(scenario, func(t *testing.T) {
			base := t.TempDir()
			releases := filepath.Join(base, "releases")
			active := filepath.Join(releases, "v3.4.0")
			target := filepath.Join(releases, "v3.5.0")
			stage := filepath.Join(releases, StagingDirPrefix+"test")
			for _, dir := range []string{active, stage} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			activeBin := filepath.Join(active, "mangaalpha")
			stagedBin := filepath.Join(stage, "mangaalpha")
			if err := os.WriteFile(activeBin, []byte("old"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stagedBin, []byte("new"), 0o755); err != nil {
				t.Fatal(err)
			}
			current := filepath.Join(base, "current")
			if scenario != "unreadable current link" {
				if err := os.Symlink(active, current); err != nil {
					t.Fatal(err)
				}
			}
			switch scenario {
			case "existing directory":
				if err := os.Mkdir(target, 0o755); err != nil {
					t.Fatal(err)
				}
			case "symlink to active release":
				if err := os.Symlink(active, target); err != nil {
					t.Fatal(err)
				}
			}
			plan := SelfUpdatePlan{
				Layout: LayoutSymlinkCurrent, TargetVersion: "v3.5.0", BinaryName: "mangaalpha",
				ReleasesDir: releases, BaseDir: base, CurrentLinkPath: current,
				StagingDir: stage, StagedBinPath: stagedBin,
			}
			if _, _, err := ApplyUnixPlan(plan); err == nil {
				t.Fatal("unsafe upgrade was accepted")
			}
			if content, err := os.ReadFile(activeBin); err != nil || string(content) != "old" {
				t.Fatalf("active executable changed: %q %v", content, err)
			}
			if _, err := os.Stat(stage); !os.IsNotExist(err) {
				t.Fatalf("staging directory was not removed: %v", err)
			}
			if scenario == "unreadable current link" {
				if _, err := os.Lstat(target); !os.IsNotExist(err) {
					t.Fatalf("target directory was created without a previous link: %v", err)
				}
			} else if link, err := os.Readlink(current); err != nil || link != active {
				t.Fatalf("current link changed: %q %v", link, err)
			}
		})
	}
}
