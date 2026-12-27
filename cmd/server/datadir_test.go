package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResolveWindowsDataDir(t *testing.T) {
	cases := []struct {
		name        string
		portable    string
		legacy      string
		exeDir      string
		denied      string
		want        string
		wantProbe   bool
		wantWarning bool
		wantError   bool
	}{
		{name: "portable database", portable: "database", want: "portable", wantProbe: true},
		{name: "both have databases", portable: "database", legacy: "local", want: "portable", wantProbe: true},
		{name: "portable database with unwritable directory", portable: "database", legacy: "local", denied: "probe", wantProbe: true, wantError: true},
		{name: "portable database cannot be opened", portable: "database", legacy: "local", denied: "database", wantError: true},
		{name: "portable contents cannot be listed", portable: "empty", legacy: "local", denied: "read", wantError: true},
		{name: "portable database cannot be identified", portable: "empty", legacy: "local", denied: "stat", wantError: true},
		{name: "portable entry cannot be identified", legacy: "local", denied: "lstat", wantError: true},
		{name: "invalid portable database entry", portable: "invalid database", legacy: "local", wantError: true},
		{name: "old local database with no portable directory", legacy: "local", want: "local"},
		{name: "old config database with empty portable directory", portable: "empty", legacy: "config", want: "config"},
		{name: "old working-directory database", legacy: "cwd", want: "cwd"},
		{name: "local database precedes config database", legacy: "both", want: "local"},
		{name: "first run creates portable directory", want: "portable", wantProbe: true},
		{name: "first run uses existing empty portable directory", portable: "empty", want: "portable", wantProbe: true},
		{name: "failed probe removes newly created directory", denied: "probe", want: "local", wantProbe: true, wantWarning: true},
		{name: "failed probe retains existing empty directory", portable: "empty", denied: "probe", want: "local", wantProbe: true, wantWarning: true},
		{name: "portable is a regular file", portable: "file", want: "local", wantWarning: true},
		{name: "portable is a regular file and old config has data", portable: "file", legacy: "config", want: "config", wantWarning: true},
		{name: "portable cannot be created", denied: "mkdir", want: "local", wantWarning: true},
		{name: "go run skips portable", exeDir: "go-build123", want: "local"},
		{name: "system temp skips portable", exeDir: "temp", want: "local"},
		{name: "TEMP skips portable", exeDir: "env-temp", want: "local"},
		{name: "GOCACHE skips portable", exeDir: "build-cache", want: "local"},
		{name: "GOTMPDIR skips portable", exeDir: "build-temp", want: "local"},
		{name: "default Go cache skips portable", exeDir: "cache/go-build", want: "local"},
		{name: "invalid executable skips portable", exeDir: "invalid", want: "local"},
		{name: "missing local appdata falls back to config", exeDir: "invalid", denied: "local", want: "config"},
		{name: "missing local and config dirs fall back to cwd", exeDir: "invalid", denied: "config", want: "cwd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			exeDir := filepath.Join(root, filepath.FromSlash(tc.exeDir))
			if tc.exeDir == "" {
				exeDir = filepath.Join(root, "install")
			}
			exe := filepath.Join(exeDir, "mangaalpha.exe")
			if err := os.MkdirAll(exeDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.exeDir != "invalid" {
				writeDataDirFixture(t, exe)
			}
			portable := filepath.Join(exeDir, "data")
			db := filepath.Join(portable, mainDatabaseName)
			switch tc.portable {
			case "database":
				writeDataDirFixture(t, db)
			case "empty":
				if err := os.Mkdir(portable, 0o700); err != nil {
					t.Fatal(err)
				}
			case "file":
				writeDataDirFixture(t, portable)
			case "invalid database":
				if err := os.MkdirAll(db, 0o700); err != nil {
					t.Fatal(err)
				}
			}

			local := filepath.Join(root, "local")
			config := filepath.Join(root, "config")
			paths := map[string]string{
				"portable": portable,
				"local":    filepath.Join(local, "fake-komga-115", "data"),
				"config":   filepath.Join(config, "fake-komga-115", "data"),
				"cwd":      filepath.Join(root, "data"),
			}
			switch tc.legacy {
			case "both":
				writeDataDirFixture(t, filepath.Join(paths["local"], mainDatabaseName))
				writeDataDirFixture(t, filepath.Join(paths["config"], mainDatabaseName))
			case "":
			default:
				writeDataDirFixture(t, filepath.Join(paths[tc.legacy], mainDatabaseName))
			}

			deps := systemWindowsDataDirDeps()
			env := map[string]string{
				"LOCALAPPDATA": local,
				"TEMP":         filepath.Join(root, "env-temp"),
				"GOCACHE":      filepath.Join(root, "build-cache"),
				"GOTMPDIR":     filepath.Join(root, "build-temp"),
			}
			if tc.denied == "local" || tc.denied == "config" {
				delete(env, "LOCALAPPDATA")
			}
			deps.getenv = func(name string) string { return env[name] }
			deps.userConfigDir = func() (string, error) {
				if tc.denied == "config" {
					return "", os.ErrNotExist
				}
				return config, nil
			}
			deps.userCacheDir = func() (string, error) { return filepath.Join(root, "cache"), nil }
			deps.tempDir = func() string { return filepath.Join(root, "temp") }
			deps.executable = func() (string, error) { return exe, nil }
			deps.lstat = func(path string) (os.FileInfo, error) {
				if tc.denied == "lstat" && path == portable {
					return nil, os.ErrPermission
				}
				return os.Lstat(path)
			}
			deps.stat = func(path string) (os.FileInfo, error) {
				if tc.denied == "stat" && path == db {
					return nil, os.ErrPermission
				}
				return os.Stat(path)
			}
			deps.mkdir = func(path string, mode os.FileMode) error {
				if tc.denied == "mkdir" {
					return os.ErrPermission
				}
				return os.Mkdir(path, mode)
			}
			deps.checkReadDir = func(path string) error {
				if tc.denied == "read" {
					return os.ErrPermission
				}
				return checkDirectoryReadable(path)
			}
			deps.checkDatabase = func(path string) error {
				if tc.denied == "database" {
					return os.ErrPermission
				}
				return checkDatabaseAccess(path)
			}
			probes := 0
			deps.probeWrite = func(path string) error {
				probes++
				if path != portable {
					t.Fatalf("unexpected probe path %q", path)
				}
				if tc.denied == "probe" {
					return os.ErrPermission
				}
				return probeDirectoryWrite(path)
			}

			got, warning, err := resolveStartupDataDir("windows", "", false, deps)
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "--data-dir") || warning != nil || got != "" {
					t.Fatalf("expected startup error with override hint, got (%q, %v, %v)", got, warning, err)
				}
			} else if err != nil || got != paths[tc.want] || (warning != nil) != tc.wantWarning {
				t.Fatalf("want %q with warning=%v, got (%q, %v, %v)", paths[tc.want], tc.wantWarning, got, warning, err)
			}
			if probes > 1 || (probes == 1) != tc.wantProbe {
				t.Fatalf("unexpected probe count %d", probes)
			}
			if tc.portable == "" && tc.want != "portable" {
				if _, err := os.Lstat(portable); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected portable path after fallback: %v", err)
				}
			}
			if tc.portable == "empty" || tc.want == "portable" {
				entries, err := os.ReadDir(portable)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if entry.Name() != mainDatabaseName {
						t.Fatalf("unexpected leftover file in portable directory: %s", entry.Name())
					}
				}
			}
			if tc.portable == "file" {
				if info, err := os.Lstat(portable); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("portable file was changed: %v, %v", info, err)
				}
			}
		})
	}
}

func writeDataDirFixture(t *testing.T, file string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStartupDataDirOverrides(t *testing.T) {
	for _, tc := range []struct {
		name, goos, env, want string
		args                  []string
	}{
		{name: "CLI wins", goos: "windows", env: "env", args: []string{"--data-dir", "cli"}, want: "cli"},
		{name: "CLI empty value wins", goos: "windows", env: "env", args: []string{"--data-dir="}, want: "."},
		{name: "environment wins", goos: "windows", env: "env", want: "env"},
		{name: "Linux default", goos: "linux", want: "data"},
		{name: "macOS default", goos: "darwin", want: "data"},
		{name: "container environment", goos: "linux", env: "/data", want: "/data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := flag.NewFlagSet(t.Name(), flag.ContinueOnError)
			dir := flags.String("data-dir", "", "")
			if err := flags.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			explicit := false
			flags.Visit(func(*flag.Flag) { explicit = true })
			deps := windowsDataDirDeps{getenv: func(name string) string {
				if name != "FK115_DATA_DIR" || explicit {
					t.Fatalf("unexpected environment lookup: %s", name)
				}
				return tc.env
			}}
			want, err := filepath.Abs(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			got, warning, err := resolveStartupDataDir(tc.goos, *dir, explicit, deps)
			if err != nil || warning != nil || got != want {
				t.Fatalf("want %q, got (%q, %v, %v)", want, got, warning, err)
			}
		})
	}
}

func TestPrepareStartupDataDir(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "version early return", args: []string{"--version", "--wait-pid=42"}, want: []string{"version"}},
		{name: "wait before directory resolution", args: []string{"--wait-pid=42"}, want: []string{"wait", "resolve"}},
		{name: "direct startup", want: []string{"resolve"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flags := flag.NewFlagSet(t.Name(), flag.ContinueOnError)
			version := flags.Bool("version", false, "")
			pid := flags.Int("wait-pid", 0, "")
			if err := flags.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			var calls []string
			_, _, _ = prepareStartupDataDir(*version, *pid,
				func() { calls = append(calls, "version") },
				func(pid int, timeout time.Duration) {
					if pid != 42 || timeout != 30*time.Second {
						t.Fatalf("unexpected wait arguments %d, %s", pid, timeout)
					}
					calls = append(calls, "wait")
				},
				func() (string, error, error) {
					calls = append(calls, "resolve")
					return "", nil, nil
				})
			if !reflect.DeepEqual(calls, tc.want) {
				t.Fatalf("startup calls = %v, want %v", calls, tc.want)
			}
		})
	}
}

func TestAcquireDataDirLockExclusiveAndRelease(t *testing.T) {
	dir := t.TempDir()
	lock1, err := acquireDataDirLock(dir)
	if err != nil {
		t.Fatalf("first acquireDataDirLock: %v", err)
	}
	defer lock1.Release()

	if lock2, err := acquireDataDirLock(dir); !errors.Is(err, ErrDataDirLocked) {
		if lock2 != nil {
			lock2.Release()
		}
		t.Fatalf("second acquireDataDirLock err = %v, want ErrDataDirLocked", err)
	}

	lock1.Release()
	// Idempotent double release must not fail or panic.
	lock1.Release()

	lock3, err := acquireDataDirLock(dir)
	if err != nil {
		t.Fatalf("re-acquire after Release: %v", err)
	}
	lock3.Release()
}

type fakeSymlinkInfo struct{ name string }

func (f fakeSymlinkInfo) Name() string       { return f.name }
func (f fakeSymlinkInfo) Size() int64        { return 0 }
func (f fakeSymlinkInfo) Mode() os.FileMode  { return os.ModeSymlink | 0o777 }
func (f fakeSymlinkInfo) ModTime() time.Time { return time.Time{} }
func (f fakeSymlinkInfo) IsDir() bool        { return false }
func (f fakeSymlinkInfo) Sys() any           { return nil }

func TestResolveWindowsDataDirDanglingSymlinkFailsClosed(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	exeDir := filepath.Join(root, "install")
	exe := filepath.Join(exeDir, "mangaalpha.exe")
	writeDataDirFixture(t, exe)

	portable := filepath.Join(exeDir, "data")

	deps := systemWindowsDataDirDeps()
	local := filepath.Join(root, "local")
	deps.getenv = func(name string) string {
		if name == "LOCALAPPDATA" {
			return local
		}
		return ""
	}
	deps.executable = func() (string, error) { return exe, nil }
	deps.userConfigDir = func() (string, error) { return filepath.Join(root, "config"), nil }
	deps.userCacheDir = func() (string, error) { return filepath.Join(root, "cache"), nil }
	deps.tempDir = func() string { return filepath.Join(root, "temp") }
	deps.lstat = func(path string) (os.FileInfo, error) {
		if path == portable {
			return fakeSymlinkInfo{name: "data"}, nil
		}
		return os.Lstat(path)
	}
	deps.stat = func(path string) (os.FileInfo, error) {
		if path == portable {
			return nil, os.ErrNotExist
		}
		return os.Stat(path)
	}

	got, warn, err := resolveStartupDataDir("windows", "", false, deps)
	if err == nil || got != "" || warn != nil || !strings.Contains(err.Error(), "--data-dir") {
		t.Fatalf("dangling portable symlink must fail closed, got (%q, %v, %v)", got, warn, err)
	}
}

func TestRollingLogWriterPreservesBackupAndRecovers(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "server.log")
	w, err := newRollingLogWriter(logPath, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if _, err := w.Write([]byte("0123456789abcdef")); err != nil {
		t.Fatal(err)
	}
	// Second write exceeds maxBytes=16 and rotates first chunk into .1 cleanly.
	if _, err := w.Write([]byte("second-entry")); err != nil {
		t.Fatal(err)
	}
	b1, err := os.ReadFile(logPath + ".1")
	if err != nil || string(b1) != "0123456789abcdef" {
		t.Fatalf(".1 backup = (%q, %v), want first chunk", string(b1), err)
	}
	cur, err := os.ReadFile(logPath)
	if err != nil || string(cur) != "second-entry" {
		t.Fatalf("current log = (%q, %v), want second-entry", string(cur), err)
	}

	// Simulate transient nil file handle (e.g. previous open failed): next Write must reopen instead of dropping logs.
	w.mu.Lock()
	_ = w.file.Close()
	w.file = nil
	w.mu.Unlock()
	if _, err := w.Write([]byte("-ok")); err != nil {
		t.Fatalf("recovery write failed: %v", err)
	}
	curAfter, err := os.ReadFile(logPath)
	if err != nil || string(curAfter) != "second-entry-ok" {
		t.Fatalf("recovered log = (%q, %v), want second-entry-ok", string(curAfter), err)
	}
}
