package localfs

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestIsIgnoredSystemNameIncludesRecycle(t *testing.T) {
	t.Parallel()
	ignored := []string{
		"", ".", ".hidden", "@eaDir", "@EADIR", "@recycle", "@RECYCLE", "@Recycle",
		"#recycle", "$RECYCLE.BIN", "System Volume Information", "__MACOSX",
		"Thumbs.db", "ehthumbs.db", "desktop.ini",
	}
	for _, name := range ignored {
		if !IsIgnoredSystemName(name) {
			t.Fatalf("IsIgnoredSystemName(%q) = false, want true", name)
		}
	}
	allowed := []string{"One Piece", "recycle", "recycle_bin", "Vol 01.cbz", "@manga"}
	for _, name := range allowed {
		if IsIgnoredSystemName(name) {
			t.Fatalf("IsIgnoredSystemName(%q) = true, want false", name)
		}
	}

	// Verify ListDirectory actually filters @recycle.
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "@recycle"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "SeriesA"), 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := ListDirectory(root, ".")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name != "SeriesA" {
		t.Fatalf("ListDirectory returned %+v, want only SeriesA", entries)
	}
}

func TestParseAndMatchLinuxMountInfo(t *testing.T) {
	t.Parallel()
	sample := strings.Join([]string{
		`23 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw`,
		`45 23 0:41 / /mnt/my\040manga rw,relatime shared:10 - fuse.mergerfs /mnt/disk1:/mnt/disk2 rw`,
		`46 45 0:42 / /mnt/my\040manga/cloud\040drive rw,relatime shared:11 - fuse.clouddrive2 CloudDrive rw`,
		`47 23 0:43 / /mnt/usb\040ntfs rw,relatime shared:12 - fuseblk /dev/sdb1 rw`,
		`48 23 0:44 / /mnt/stacked rw,relatime - ext4 /dev/sda2 rw`,
		`49 48 0:45 / /mnt/stacked rw,relatime - cifs //nas.local/comics rw`,
	}, "\n")

	entries := parseLinuxMountInfo(sample)
	if len(entries) != 6 {
		t.Fatalf("parsed %d entries, want 6", len(entries))
	}
	if entries[1].MountPoint != "/mnt/my manga" {
		t.Fatalf("unescaped mountpoint = %q, want %q", entries[1].MountPoint, "/mnt/my manga")
	}

	// Longest prefix match selects cloud drive over parent mergerfs.
	got, ok := matchLinuxMountInfo("/mnt/my manga/cloud drive/Series 1", entries)
	if !ok || got.FSType != "fuse.clouddrive2" {
		t.Fatalf("match cloud drive = %+v (ok=%v), want fuse.clouddrive2", got, ok)
	}
	// Sibling path under mergerfs.
	got, ok = matchLinuxMountInfo("/mnt/my manga/LocalSeries", entries)
	if !ok || got.FSType != "fuse.mergerfs" {
		t.Fatalf("match mergerfs = %+v (ok=%v), want fuse.mergerfs", got, ok)
	}
	// Stacked mount at identical path selects later (topmost) mount.
	got, ok = matchLinuxMountInfo("/mnt/stacked/sub", entries)
	if !ok || got.FSType != "cifs" {
		t.Fatalf("match stacked = %+v (ok=%v), want cifs", got, ok)
	}
}

func TestClassifyLinuxMount(t *testing.T) {
	t.Parallel()
	// Verify uint64(uint32(signedInt32)) avoids 32-bit ARM sign-extension bug.
	rawCIFS := uint32(linuxMagicCIFS)
	signedCIFS := int32(rawCIFS)
	if signedCIFS >= 0 {
		t.Fatalf("expected negative int32 for 0xFF534D42, got %d", signedCIFS)
	}
	if uint64(signedCIFS) == linuxMagicCIFS {
		t.Fatalf("expected direct int32->uint64 sign-extension mismatch")
	}
	if got := uint64(uint32(signedCIFS)); got != linuxMagicCIFS {
		t.Fatalf("uint64(uint32(signedCIFS)) = 0x%x, want 0x%x", got, linuxMagicCIFS)
	}
	rawSMB2 := uint32(linuxMagicSMB2)
	signedSMB2 := int32(rawSMB2)
	if got := uint64(uint32(signedSMB2)); got != linuxMagicSMB2 {
		t.Fatalf("uint64(uint32(signedSMB2)) = 0x%x, want 0x%x", got, linuxMagicSMB2)
	}

	cases := []struct {
		name        string
		magic       uint64
		mi          linuxMountInfoEntry
		hasMI       bool
		wantKind    string
		wantSupport bool
		wantCaveat  bool
	}{
		{"ext4", linuxMagicEXT, linuxMountInfoEntry{FSType: "ext4", MountSource: "/dev/sda1"}, true, MountKindLocalNative, true, false},
		{"xfs", linuxMagicXFS, linuxMountInfoEntry{FSType: "xfs", MountSource: "/dev/nvme0n1p1"}, true, MountKindLocalNative, true, false},
		{"btrfs", linuxMagicBTRFS, linuxMountInfoEntry{FSType: "btrfs", MountSource: "/dev/md0"}, true, MountKindLocalNative, true, false},
		{"zfs", linuxMagicZFS, linuxMountInfoEntry{FSType: "zfs", MountSource: "tank/manga"}, true, MountKindLocalNative, true, false},
		{"f2fs", linuxMagicF2FS, linuxMountInfoEntry{FSType: "f2fs", MountSource: "/dev/mmcblk0p2"}, true, MountKindLocalNative, true, false},
		{"ntfs3", linuxMagicNTFS3, linuxMountInfoEntry{FSType: "ntfs3", MountSource: "/dev/sdc1"}, true, MountKindLocalNative, true, false},
		{"vfat", linuxMagicMSDOS, linuxMountInfoEntry{FSType: "vfat", MountSource: "/dev/sdd1"}, true, MountKindLocalNative, true, false},
		{"exfat", linuxMagicEXFAT, linuxMountInfoEntry{FSType: "exfat", MountSource: "/dev/sde1"}, true, MountKindLocalNative, true, false},
		{"tmpfs", linuxMagicTMPFS, linuxMountInfoEntry{FSType: "tmpfs", MountSource: "tmpfs"}, true, MountKindLocalNative, true, false},
		{"overlay container", linuxMagicOverlay, linuxMountInfoEntry{FSType: "overlay", MountSource: "overlay"}, true, MountKindLocalNative, true, true},
		{"external usb ntfs fuseblk /dev/*", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuseblk", MountSource: "/dev/sdb1"}, true, MountKindLocalNative, true, false},
		{"non-dev fuseblk rejected", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuseblk", MountSource: "remote-fuse"}, true, MountKindCloudOrVMFUSE, false, false},
		{"unraid fuse.shfs", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.shfs", MountSource: "shfs"}, true, MountKindLocalAggregateFUSE, true, true},
		{"mergerfs", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.mergerfs", MountSource: "/d1:/d2"}, true, MountKindLocalAggregateFUSE, true, true},
		{"unionfs", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.unionfs", MountSource: "unionfs"}, true, MountKindLocalAggregateFUSE, true, true},
		{"cifs magic only", linuxMagicCIFS, linuxMountInfoEntry{}, false, MountKindNetworkSMB, false, false},
		{"smb2 magic only", linuxMagicSMB2, linuxMountInfoEntry{}, false, MountKindNetworkSMB, false, false},
		{"smb magic only", linuxMagicSMB, linuxMountInfoEntry{}, false, MountKindNetworkSMB, false, false},
		{"nfs", linuxMagicNFS, linuxMountInfoEntry{FSType: "nfs4", MountSource: "nas:/manga"}, true, MountKindNetworkOther, false, false},
		{"wsl2 9p", linuxMagicV9FS, linuxMountInfoEntry{FSType: "9p", MountSource: `C:\`}, true, MountKindNetworkOther, false, false},
		{"virtiofs", linuxMagicFUSE, linuxMountInfoEntry{FSType: "virtiofs", MountSource: "manga"}, true, MountKindCloudOrVMFUSE, false, false},
		{"grpcfuse", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.grpcfuse", MountSource: "grpcfuse"}, true, MountKindCloudOrVMFUSE, false, false},
		{"osxfs", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.osxfs", MountSource: "osxfs"}, true, MountKindCloudOrVMFUSE, false, false},
		{"clouddrive2", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.clouddrive2", MountSource: "CloudDrive"}, true, MountKindCloudOrVMFUSE, false, false},
		{"rclone", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.rclone", MountSource: "115:"}, true, MountKindCloudOrVMFUSE, false, false},
		{"sshfs", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.sshfs", MountSource: "host:/manga"}, true, MountKindCloudOrVMFUSE, false, false},
		{"alist", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.alist", MountSource: "alist"}, true, MountKindCloudOrVMFUSE, false, false},
		{"s3fs", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.s3fs", MountSource: "s3fs"}, true, MountKindCloudOrVMFUSE, false, false},
		{"davfs", linuxMagicFUSE, linuxMountInfoEntry{FSType: "fuse.davfs", MountSource: "https://dav.example"}, true, MountKindCloudOrVMFUSE, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyLinuxMount("/mnt/test", tc.magic, tc.mi, tc.hasMI)
			if got.Kind != tc.wantKind || got.WatchSupported != tc.wantSupport {
				t.Fatalf("classifyLinuxMount = %+v, want kind=%s supported=%v", got, tc.wantKind, tc.wantSupport)
			}
			if tc.wantCaveat && got.WatchCaveat == "" {
				t.Fatalf("expected non-empty WatchCaveat for %s", tc.name)
			}
			if !tc.wantSupport && got.Reason == "" {
				t.Fatalf("expected non-empty Chinese Reason when WatchSupported=false for %s", tc.name)
			}
		})
	}
}

func TestClassifyWindowsMount(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		finalPath   string
		fsName      string
		driveType   uint32
		wantKind    string
		wantSupport bool
	}{
		{"fixed NTFS", `\\?\D:\Manga`, "NTFS", winDriveFixed, MountKindLocalNative, true},
		{"removable exFAT", `\\?\E:\Comics`, "exFAT", winDriveRemovable, MountKindLocalNative, true},
		{"mapped drive resolved to UNC", `\\?\UNC\nas\manga`, "NTFS", winDriveRemote, MountKindNetworkSMB, false},
		{"raw UNC share", `\\nas\manga`, "NTFS", winDriveUnknown, MountKindNetworkSMB, false},
		{"drive remote", `\\?\Z:\Manga`, "NTFS", winDriveRemote, MountKindNetworkSMB, false},
		{"WinFsp rclone", `\\?\M:\115`, "WinFsp.rclone", winDriveFixed, MountKindCloudOrVMFUSE, false},
		{"Dokan CloudDrive", `\\?\C:\CloudNAS`, "DokanCloudDrive", winDriveFixed, MountKindCloudOrVMFUSE, false},
		{"FUSE virtual", `\\?\F:\Share`, "FUSE", winDriveFixed, MountKindCloudOrVMFUSE, false},
		{"WebDAV", `\\?\W:\Web`, "WebDAV", winDriveFixed, MountKindCloudOrVMFUSE, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyWindowsMount(tc.finalPath, tc.fsName, tc.driveType)
			if got.Kind != tc.wantKind || got.WatchSupported != tc.wantSupport {
				t.Fatalf("classifyWindowsMount = %+v, want kind=%s supported=%v", got, tc.wantKind, tc.wantSupport)
			}
			if !tc.wantSupport && got.Reason == "" {
				t.Fatalf("expected non-empty Reason for %s", tc.name)
			}
		})
	}
}

func TestProbeMountSpecialAndLocalDir(t *testing.T) {
	t.Parallel()
	saf := ProbeMount("content://com.android.externalstorage.documents/tree/primary%3AManga")
	if saf.Kind != MountKindAndroidSAF || saf.WatchSupported {
		t.Fatalf("SAF probe = %+v", saf)
	}
	empty := ProbeMount("   ")
	if empty.Kind != MountKindUnknown || empty.WatchSupported {
		t.Fatalf("empty probe = %+v", empty)
	}
	missing := ProbeMount(filepath.Join(t.TempDir(), "does-not-exist"))
	if missing.Kind != MountKindUnknown || missing.WatchSupported {
		t.Fatalf("missing probe = %+v", missing)
	}

	tmp := t.TempDir()
	res := ProbeMount(tmp)
	if res.ResolvedRoot == "" {
		t.Fatalf("expected ResolvedRoot on existing temp dir, got %+v", res)
	}
	if runtime.GOOS == "darwin" {
		if res.Kind != MountKindMacOSUnsupported || res.WatchSupported {
			t.Fatalf("darwin probe = %+v, want macos_unsupported", res)
		}
	}
}
