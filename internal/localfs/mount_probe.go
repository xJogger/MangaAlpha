package localfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	MountKindLocalNative        = "local_native"
	MountKindLocalAggregateFUSE = "local_aggregate_fuse"
	MountKindNetworkSMB         = "network_smb"
	MountKindNetworkOther       = "network_other"
	MountKindCloudOrVMFUSE      = "cloud_or_vm_fuse"
	MountKindMacOSUnsupported   = "macos_unsupported"
	MountKindAndroidSAF         = "android_saf"
	MountKindUnknown            = "unknown"
)

// Linux statfs(2) filesystem magic constants (unsigned 32-bit values promoted to uint64).
const (
	linuxMagicCIFS    uint64 = 0xFF534D42
	linuxMagicSMB2    uint64 = 0xFE534D42
	linuxMagicSMB     uint64 = 0x517B
	linuxMagicNFS     uint64 = 0x6969
	linuxMagicV9FS    uint64 = 0x01021997
	linuxMagicFUSE    uint64 = 0x65735546
	linuxMagicEXT     uint64 = 0xEF53
	linuxMagicXFS     uint64 = 0x58465342
	linuxMagicBTRFS   uint64 = 0x9123683E
	linuxMagicZFS     uint64 = 0x2FC12FC1
	linuxMagicF2FS    uint64 = 0xF2F52010
	linuxMagicNTFS3   uint64 = 0x7366746E
	linuxMagicNTFS    uint64 = 0x5346544E
	linuxMagicMSDOS   uint64 = 0x4D44
	linuxMagicEXFAT   uint64 = 0x2011BAB0
	linuxMagicTMPFS   uint64 = 0x01021994
	linuxMagicOverlay uint64 = 0x794C7630
)

// MountProbeResult describes the detected filesystem/mount class for a local library root
// and whether real-time OS filesystem watching is supported on it.
type MountProbeResult struct {
	Kind           string `json:"kind"`
	FSType         string `json:"fsType"`
	MountSource    string `json:"mountSource,omitempty"`
	ResolvedRoot   string `json:"resolvedRoot,omitempty"`
	WatchSupported bool   `json:"watchSupported"`
	WatchCaveat    string `json:"watchCaveat,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// ProbeMount inspects rootPath using zero-CGO OS primitives to reject SMB/NFS/cloud-FUSE
// pseudo-local mounts from unreliable real-time local filesystem watching. INVARIANT(§2.6)
func ProbeMount(rootPath string) MountProbeResult {
	raw := strings.TrimSpace(rootPath)
	if raw == "" {
		return MountProbeResult{
			Kind:           MountKindUnknown,
			WatchSupported: false,
			Reason:         "目录路径不能为空。",
		}
	}
	if IsDocumentRoot(raw) {
		return MountProbeResult{
			Kind:           MountKindAndroidSAF,
			FSType:         "android_saf",
			ResolvedRoot:   raw,
			WatchSupported: false,
			Reason:         "Android SAF 授权目录不支持底层本地文件系统实时监听，请使用手动或定时扫描。",
		}
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return MountProbeResult{
			Kind:           MountKindUnknown,
			WatchSupported: false,
			Reason:         fmt.Sprintf("无法解析目录路径：%v", err),
		}
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return MountProbeResult{
				Kind:           MountKindUnknown,
				ResolvedRoot:   abs,
				WatchSupported: false,
				Reason:         "目标目录不存在或当前未挂载。",
			}
		}
		return MountProbeResult{
			Kind:           MountKindUnknown,
			ResolvedRoot:   abs,
			WatchSupported: false,
			Reason:         fmt.Sprintf("无法访问目标目录：%v", err),
		}
	}
	if !info.IsDir() {
		return MountProbeResult{
			Kind:           MountKindUnknown,
			ResolvedRoot:   abs,
			WatchSupported: false,
			Reason:         "目标路径不是目录。",
		}
	}

	resolved := abs
	if eval, evalErr := filepath.EvalSymlinks(abs); evalErr == nil && strings.TrimSpace(eval) != "" {
		resolved = filepath.Clean(eval)
	}
	return probeMountPlatform(abs, resolved)
}

type linuxMountInfoEntry struct {
	MountPoint  string
	FSType      string
	MountSource string
}

// unescapeMountInfoField decodes octal escapes (such as \040 for space or \134 for backslash)
// produced by Linux /proc/self/mountinfo.
func unescapeMountInfoField(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) &&
			isOctalDigit(s[i+1]) && isOctalDigit(s[i+2]) && isOctalDigit(s[i+3]) {
			v, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
			if err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctalDigit(c byte) bool {
	return c >= '0' && c <= '7'
}

func parseLinuxMountInfo(content string) []linuxMountInfoEntry {
	lines := strings.Split(content, "\n")
	entries := make([]linuxMountInfoEntry, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		before, after, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		beforeFields := strings.Fields(before)
		if len(beforeFields) < 6 {
			continue
		}
		afterFields := strings.Split(after, " ")
		if len(afterFields) < 2 || afterFields[0] == "" {
			continue
		}
		entries = append(entries, linuxMountInfoEntry{
			MountPoint:  unescapeMountInfoField(beforeFields[4]),
			FSType:      unescapeMountInfoField(afterFields[0]),
			MountSource: unescapeMountInfoField(afterFields[1]),
		})
	}
	return entries
}

func matchLinuxMountInfo(resolvedPath string, entries []linuxMountInfoEntry) (linuxMountInfoEntry, bool) {
	target := strings.TrimRight(resolvedPath, "/")
	if target == "" {
		target = "/"
	}
	var best linuxMountInfoEntry
	bestLen := -1
	for _, entry := range entries {
		mp := strings.TrimRight(entry.MountPoint, "/")
		if mp == "" {
			mp = "/"
		}
		matched := false
		if mp == "/" {
			matched = strings.HasPrefix(target, "/")
		} else if target == mp || strings.HasPrefix(target, mp+"/") {
			matched = true
		}
		if !matched {
			continue
		}
		// Prefer the longest matching mount point; for stacked mounts at the exact same
		// mount point, later lines in /proc/self/mountinfo represent the active top mount.
		if len(mp) >= bestLen {
			bestLen = len(mp)
			best = entry
		}
	}
	return best, bestLen >= 0
}

// classifyLinuxMount combines statfs magic (already normalized via uint64(uint32(st.Type)))
// and /proc/self/mountinfo entry to classify Linux mounts cleanly.
func classifyLinuxMount(resolvedPath string, magic uint64, mi linuxMountInfoEntry, hasMI bool) MountProbeResult {
	fsType := ""
	mountSource := ""
	if hasMI {
		fsType = strings.TrimSpace(mi.FSType)
		mountSource = strings.TrimSpace(mi.MountSource)
	}
	lowerFS := strings.ToLower(fsType)
	if fsType == "" {
		fsType = linuxMagicName(magic)
		lowerFS = strings.ToLower(fsType)
	}

	res := MountProbeResult{
		FSType:       fsType,
		MountSource:  mountSource,
		ResolvedRoot: resolvedPath,
	}

	// 1. Network SMB / CIFS
	if magic == linuxMagicCIFS || magic == linuxMagicSMB2 || magic == linuxMagicSMB ||
		lowerFS == "cifs" || lowerFS == "smb" || lowerFS == "smb2" || lowerFS == "smb3" || lowerFS == "smbfs" || lowerFS == "fuse.smbnetfs" {
		res.Kind = MountKindNetworkSMB
		res.WatchSupported = false
		res.Reason = "检测到 SMB/CIFS 网络共享挂载，Linux inotify 无法接收远端存储的文件变更事件；请在 NAS/存储宿主机部署 watch-agent 或使用定时扫描。"
		return res
	}

	// 2. Network Other (NFS, WSL2 9p, distributed network filesystems)
	if magic == linuxMagicNFS || magic == linuxMagicV9FS ||
		lowerFS == "nfs" || lowerFS == "nfs4" || lowerFS == "9p" || lowerFS == "v9fs" ||
		lowerFS == "afs" || lowerFS == "ceph" || lowerFS == "glusterfs" || lowerFS == "lustre" || lowerFS == "davfs" {
		res.Kind = MountKindNetworkOther
		res.WatchSupported = false
		if magic == linuxMagicV9FS || lowerFS == "9p" || lowerFS == "v9fs" {
			res.Reason = "检测到 9p（如 WSL2 跨宿主机挂载）虚拟网络文件系统，无法稳定推送 inotify 变更事件；建议在宿主机运行 watch-agent 或改用定时扫描。"
		} else {
			res.Reason = fmt.Sprintf("检测到 %s 网络文件系统，无法稳定接收远端文件的 inotify 变更事件；建议在存储宿主机运行 watch-agent 或使用定时扫描。", nonEmptyOr(res.FSType, "网络"))
		}
		return res
	}

	// 3. Local Aggregate FUSE (Unraid shfs, mergerfs, unionfs)
	switch lowerFS {
	case "fuse.shfs", "fuse.mergerfs", "fuse.unionfs", "fuse.unionfs-fuse":
		res.Kind = MountKindLocalAggregateFUSE
		res.WatchSupported = true
		res.WatchCaveat = "检测到本地聚合 FUSE 挂载（" + res.FSType + "）：请确保下载器与 MangaAlpha 统一经同一聚合挂载点写入，绕过聚合层直写底层盘时不会触发实时监听。"
		return res
	}

	// 4. Block-device FUSE (e.g. ntfs-3g / exfat-fuse mounted from /dev/*) vs cloud/VM FUSE
	if lowerFS == "fuseblk" {
		if strings.HasPrefix(mountSource, "/dev/") {
			res.Kind = MountKindLocalNative
			res.WatchSupported = true
			return res
		}
		res.Kind = MountKindCloudOrVMFUSE
		res.WatchSupported = false
		res.Reason = "检测到非本地块设备的 fuseblk 虚拟挂载，无法保证实时接收底层文件变更事件，已禁用本地监听。"
		return res
	}

	// 5. Known Cloud / VM / Remote FUSE filesystems
	if isLinuxCloudOrVMFS(lowerFS) || magic == linuxMagicFUSE || lowerFS == "fuse" || strings.HasPrefix(lowerFS, "fuse.") {
		res.Kind = MountKindCloudOrVMFUSE
		res.WatchSupported = false
		res.Reason = fmt.Sprintf("检测到云盘/虚拟机 FUSE 挂载（%s），不支持可靠的本地 inotify 实时监听；若是 CloudDrive2 请使用 CD2 实时推送，否则请使用定时扫描。", nonEmptyOr(res.FSType, "fuse"))
		return res
	}

	// 6. Container OverlayFS
	if magic == linuxMagicOverlay || lowerFS == "overlay" || lowerFS == "overlayfs" {
		res.Kind = MountKindLocalNative
		res.WatchSupported = true
		res.WatchCaveat = "检测到容器 Overlay 文件系统；若书库实际位于网络挂载或宿主机共享卷，请确认宿主机与容器走同一本地盘路径写入。"
		return res
	}

	// 7. Native local Linux filesystems
	if isLinuxNativeLocalFS(lowerFS, magic) {
		res.Kind = MountKindLocalNative
		res.WatchSupported = true
		return res
	}

	res.Kind = MountKindUnknown
	res.WatchSupported = false
	res.Reason = fmt.Sprintf("未识别的文件系统类型（%s），为避免静默漏扫已禁用本地目录实时监听。", nonEmptyOr(res.FSType, "unknown"))
	return res
}

func isLinuxCloudOrVMFS(lowerFS string) bool {
	switch lowerFS {
	case "virtiofs", "fuse.virtiofs", "fuse.grpcfuse", "fuse.osxfs", "osxfs",
		"fuse.rclone", "fuse.sshfs", "fuse.alist", "fuse.s3fs", "fuse.davfs", "fuse.davfs2",
		"fuse.gcsfuse", "fuse.ossfs", "fuse.cosfs", "fuse.goofys", "fuse.webdav",
		"prl_fs", "vboxsf", "vmhgfs", "fuse.vmhgfs-fuse", "fuse.portal":
		return true
	}
	if strings.HasPrefix(lowerFS, "fuse.clouddrive") || strings.Contains(lowerFS, "clouddrive") {
		return true
	}
	return false
}

func isLinuxNativeLocalFS(lowerFS string, magic uint64) bool {
	switch magic {
	case linuxMagicEXT, linuxMagicXFS, linuxMagicBTRFS, linuxMagicZFS,
		linuxMagicF2FS, linuxMagicNTFS3, linuxMagicNTFS, linuxMagicMSDOS,
		linuxMagicEXFAT, linuxMagicTMPFS:
		return true
	}
	switch lowerFS {
	case "ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "f2fs",
		"ntfs3", "ntfs", "vfat", "msdos", "fat", "exfat", "tmpfs",
		"ramfs", "jfs", "reiserfs", "bcachefs", "apfs", "hfsplus", "ufs":
		return true
	}
	return false
}

func linuxMagicName(magic uint64) string {
	switch magic {
	case linuxMagicCIFS:
		return "cifs"
	case linuxMagicSMB2:
		return "smb2"
	case linuxMagicSMB:
		return "smbfs"
	case linuxMagicNFS:
		return "nfs"
	case linuxMagicV9FS:
		return "9p"
	case linuxMagicFUSE:
		return "fuse"
	case linuxMagicEXT:
		return "ext4"
	case linuxMagicXFS:
		return "xfs"
	case linuxMagicBTRFS:
		return "btrfs"
	case linuxMagicZFS:
		return "zfs"
	case linuxMagicF2FS:
		return "f2fs"
	case linuxMagicNTFS3:
		return "ntfs3"
	case linuxMagicNTFS:
		return "ntfs"
	case linuxMagicMSDOS:
		return "vfat"
	case linuxMagicEXFAT:
		return "exfat"
	case linuxMagicTMPFS:
		return "tmpfs"
	case linuxMagicOverlay:
		return "overlay"
	default:
		if magic == 0 {
			return ""
		}
		return fmt.Sprintf("0x%x", magic)
	}
}

// Windows drive type constants mirrored here so classifyWindowsMount is unit-testable on all OSes.
const (
	winDriveUnknown   uint32 = 0
	winDriveNoRootDir uint32 = 1
	winDriveRemovable uint32 = 2
	winDriveFixed     uint32 = 3
	winDriveRemote    uint32 = 4
	winDriveCDROM     uint32 = 5
	winDriveRAMDisk   uint32 = 6
)

func classifyWindowsMount(finalPath, fsName string, driveType uint32) MountProbeResult {
	cleanFinal := strings.TrimSpace(finalPath)
	fsTrim := strings.TrimSpace(fsName)
	lowerFS := strings.ToLower(fsTrim)
	displayRoot := cleanFinal
	if strings.HasPrefix(displayRoot, `\\?\UNC\`) {
		displayRoot = `\\` + strings.TrimPrefix(displayRoot, `\\?\UNC\`)
	} else if strings.HasPrefix(displayRoot, `\\?\`) {
		displayRoot = strings.TrimPrefix(displayRoot, `\\?\`)
	}

	res := MountProbeResult{
		FSType:       fsTrim,
		ResolvedRoot: displayRoot,
	}

	// 1. UNC path or mapped network drive resolved to UNC (\\?\UNC\server\share or \\server\share)
	upperFinal := strings.ToUpper(cleanFinal)
	if strings.HasPrefix(upperFinal, `\\?\UNC\`) ||
		(strings.HasPrefix(cleanFinal, `\\`) && !strings.HasPrefix(cleanFinal, `\\?\`)) ||
		driveType == winDriveRemote {
		res.Kind = MountKindNetworkSMB
		res.WatchSupported = false
		res.Reason = "检测到 SMB/UNC 网络共享或映射网络驱动器，Windows ReadDirectoryChanges 无法稳定监听远端文件变更；请在存储宿主机运行 watch-agent 或使用定时扫描。"
		return res
	}

	// 2. Virtual / cloud / FUSE filesystems on Windows (WinFsp, Dokan, CloudDrive, rclone, FUSE, WebDAV)
	for _, needle := range []string{
		"winfsp", "dokan", "clouddrive", "rclone", "fuse", "webdav",
		"sshfs", "virtiofs", "vboxsharedfolder", "hgfs", "prlfs",
	} {
		if strings.Contains(lowerFS, needle) {
			res.Kind = MountKindCloudOrVMFUSE
			res.WatchSupported = false
			res.Reason = fmt.Sprintf("检测到虚拟/云盘文件系统（%s），不支持可靠的本地实时监听；若是 CloudDrive2 请改用 CD2 实时推送，否则请使用定时扫描。", fsTrim)
			return res
		}
	}

	// 3. Genuine fixed or removable local drives
	if driveType == winDriveFixed || driveType == winDriveRemovable {
		res.Kind = MountKindLocalNative
		res.WatchSupported = true
		return res
	}

	res.Kind = MountKindUnknown
	res.WatchSupported = false
	res.Reason = fmt.Sprintf("该卷类型（%s）不支持可靠的本地目录实时监听，请改用定时扫描。", nonEmptyOr(fsTrim, "unknown"))
	return res
}

func nonEmptyOr(s, fallback string) string {
	if strings.TrimSpace(s) != "" {
		return s
	}
	return fallback
}
