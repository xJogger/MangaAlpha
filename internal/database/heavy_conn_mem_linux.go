//go:build linux

package database

import (
	"os"
	"path"
	"strconv"
	"strings"
)

const (
	// Cgroup v1 reports ~8 EiB (math.MaxInt64 rounded to page size) when unlimited.
	cgroupV1UnlimitedThreshold = int64(1) << 50
)

func availableSystemMemoryBytes() int64 {
	var hostAvail int64
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		hostAvail = parseLinuxProcMeminfoAvailableBytes(string(raw))
	}
	cgAvail, hasCG := readLinuxCgroupAvailBytes(os.ReadFile)
	return combineHostAndCgroupAvailableBytes(hostAvail, cgAvail, hasCG)
}

func combineHostAndCgroupAvailableBytes(hostAvail, cgroupAvail int64, hasCgroup bool) int64 {
	if !hasCgroup {
		return hostAvail
	}
	if hostAvail <= 0 {
		return cgroupAvail
	}
	if cgroupAvail < hostAvail {
		return cgroupAvail
	}
	return hostAvail
}

func parseLinuxProcMeminfoAvailableBytes(content string) int64 {
	var memAvailKB, memFreeKB, buffersKB, cachedKB int64
	var hasAvail, hasFree bool

	for _, line := range strings.Split(content, "\n") {
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		fields := strings.Fields(line[colon+1:])
		if len(fields) == 0 {
			continue
		}
		val, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || val < 0 {
			continue
		}
		switch key {
		case "MemAvailable":
			memAvailKB = val
			hasAvail = true
		case "MemFree":
			memFreeKB = val
			hasFree = true
		case "Buffers":
			buffersKB = val
		case "Cached":
			cachedKB = val
		}
	}

	if hasAvail {
		return memAvailKB * 1024
	}
	if hasFree {
		return (memFreeKB + buffersKB + cachedKB) * 1024
	}
	return 0
}

func readLinuxCgroupAvailBytes(readFile func(string) ([]byte, error)) (int64, bool) {
	// 1. Try cgroup v2 root first (standard inside container cgroup namespaces).
	var best int64
	found := false
	recordLimit := func(avail int64) {
		if avail < 0 {
			avail = 0
		}
		if !found || avail < best {
			best = avail
			found = true
		}
	}

	if avail, ok := readCgroupV2DirAvail(readFile, "/sys/fs/cgroup"); ok {
		recordLimit(avail)
	}

	// Also walk /proc/self/cgroup unified (0::) hierarchy in case the process sits
	// inside a non-namespaced systemd slice or nested cgroup v2 directory.
	if raw, err := readFile("/proc/self/cgroup"); err == nil {
		if relPath, ok := parseCgroupV2SelfPath(string(raw)); ok && relPath != "" && relPath != "/" {
			cur := path.Clean("/" + relPath)
			for cur != "/" && cur != "." {
				if avail, ok := readCgroupV2DirAvail(readFile, "/sys/fs/cgroup"+cur); ok {
					recordLimit(avail)
				}
				parent := path.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
		}
	}
	if found {
		return best, true
	}

	// 2. Fallback to cgroup v1 memory controller.
	limitRaw, err := readFile("/sys/fs/cgroup/memory/memory.limit_in_bytes")
	if err != nil {
		return 0, false
	}
	limit, err := strconv.ParseInt(strings.TrimSpace(string(limitRaw)), 10, 64)
	if err != nil || limit <= 0 || limit >= cgroupV1UnlimitedThreshold {
		return 0, false
	}
	usageRaw, err := readFile("/sys/fs/cgroup/memory/memory.usage_in_bytes")
	if err != nil {
		return 0, false
	}
	usage, err := strconv.ParseInt(strings.TrimSpace(string(usageRaw)), 10, 64)
	if err != nil || usage < 0 {
		return 0, false
	}
	if usage >= limit {
		return 0, true
	}
	return limit - usage, true
}

func readCgroupV2DirAvail(readFile func(string) ([]byte, error), dir string) (int64, bool) {
	maxRaw, err := readFile(dir + "/memory.max")
	if err != nil {
		return 0, false
	}
	maxText := strings.TrimSpace(string(maxRaw))
	if maxText == "" || maxText == "max" {
		return 0, false
	}
	limit, err := strconv.ParseInt(maxText, 10, 64)
	if err != nil || limit <= 0 || limit >= cgroupV1UnlimitedThreshold {
		return 0, false
	}
	curRaw, err := readFile(dir + "/memory.current")
	if err != nil {
		return 0, false
	}
	usage, err := strconv.ParseInt(strings.TrimSpace(string(curRaw)), 10, 64)
	if err != nil || usage < 0 {
		return 0, false
	}
	if usage >= limit {
		return 0, true
	}
	return limit - usage, true
}

func parseCgroupV2SelfPath(content string) (string, bool) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "0::") {
			return strings.TrimSpace(line[3:]), true
		}
	}
	return "", false
}

// systemMaxMapCount reads Linux /proc/sys/vm/max_map_count to bound
// modernc.org/memory VMA consumption during heavy SQLite tasks. Returns 0 when
// unavailable or unreadable. INVARIANT(§2.5)
func systemMaxMapCount() int64 {
	raw, err := os.ReadFile("/proc/sys/vm/max_map_count")
	if err != nil {
		return 0
	}
	return parseLinuxMaxMapCount(string(raw))
}

func parseLinuxMaxMapCount(content string) int64 {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return 0
	}
	val, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || val <= 0 {
		return 0
	}
	return val
}
