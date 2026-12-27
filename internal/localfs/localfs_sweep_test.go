package localfs

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestResolveSafePathAndListDirectoryPreservesEdgeWhitespace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dirName := " [Circle] EdgeSpace "
	fileName := " 01.cbz "
	if runtime.GOOS == "windows" {
		// Windows strips trailing spaces on NTFS; test leading whitespace on Windows.
		dirName = " [Circle] EdgeSpace"
		fileName = " 01.cbz"
	}
	dirPath := filepath.Join(root, dirName)
	if err := os.MkdirAll(dirPath, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("whitespace-archive-payload")
	if err := os.WriteFile(filepath.Join(dirPath, fileName), payload, 0o600); err != nil {
		t.Fatal(err)
	}

	top, err := ListDirectory(root, ".")
	if err != nil {
		t.Fatalf("ListDirectory root: %v", err)
	}
	if len(top) != 1 || top[0].Name != dirName || top[0].RelPath != dirName || !top[0].IsDir {
		t.Fatalf("top entries = %+v, want dir %q", top, dirName)
	}

	sub, err := ListDirectory(root, top[0].RelPath)
	if err != nil {
		t.Fatalf("ListDirectory edge-whitespace dir %q: %v", top[0].RelPath, err)
	}
	if len(sub) != 1 || sub[0].Name != fileName {
		t.Fatalf("sub entries = %+v, want file %q", sub, fileName)
	}

	f, err := OpenBook(root, sub[0].RelPath)
	if err != nil {
		t.Fatalf("OpenBook(%q): %v", sub[0].RelPath, err)
	}
	defer f.Close()
	got, err := io.ReadAll(f)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("OpenBook content = %q (err=%v), want %q", got, err, payload)
	}
}

func TestParseLinuxMountInfoPreservesEmptyMountSource(t *testing.T) {
	t.Parallel()
	sample := "50 23 0:50 / /mnt/ovl rw,relatime - overlay  rw,lowerdir=/a,upperdir=/b\n"
	entries := parseLinuxMountInfo(sample)
	if len(entries) != 1 {
		t.Fatalf("parsed %d entries, want 1", len(entries))
	}
	if entries[0].MountPoint != "/mnt/ovl" || entries[0].FSType != "overlay" {
		t.Fatalf("entry = %+v, want mountPoint=/mnt/ovl fsType=overlay", entries[0])
	}
	if entries[0].MountSource != "" {
		t.Fatalf("MountSource = %q, want empty (super_options must not shift into MountSource)", entries[0].MountSource)
	}
}

func TestListDirectorySkipsCyclicSymlink(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		return
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "SeriesOK"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "self-loop"), filepath.Join(root, "self-loop")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "cycle-b"), filepath.Join(root, "cycle-a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "cycle-a"), filepath.Join(root, "cycle-b")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "regular-file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "regular-file", "child"), filepath.Join(root, "notdir-link")); err != nil {
		t.Fatal(err)
	}

	entries, err := ListDirectory(root, "")
	if err != nil {
		t.Fatalf("ListDirectory failed on cyclic/ENOTDIR symlinks: %v", err)
	}
	foundOK := false
	for _, e := range entries {
		if e.Name == "SeriesOK" && e.IsDir {
			foundOK = true
		}
		if e.Name == "self-loop" || e.Name == "cycle-a" || e.Name == "cycle-b" || e.Name == "notdir-link" {
			t.Fatalf("broken symlink %q should have been skipped", e.Name)
		}
	}
	if !foundOK {
		t.Fatalf("expected SeriesOK in %+v", entries)
	}
}

func TestListDocumentsAcceptsEmptyAndRootRel(t *testing.T) {
	root := "content://test.invalid/tree/fixture"
	d := &fixtureDocuments{}
	SetDocumentBackend(d)
	t.Cleanup(func() { SetDocumentBackend(nil) })

	for _, rel := range []string{"", ".", "/"} {
		entries, err := ListDirectory(root, rel)
		if err != nil || len(entries) != 2 {
			t.Fatalf("ListDirectory(root, %q) = (%d entries, %v), want (2, nil)", rel, len(entries), err)
		}
		if entries[0].RelPath != "Series" || entries[1].RelPath != "Volume.cbz" {
			t.Fatalf("ListDirectory(root, %q) relPaths = %+v", rel, entries)
		}
	}
}
