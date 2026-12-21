//go:build linux

package database

import (
	"os"
	"testing"
)

func TestLinuxProcMeminfoAndCgroupBudgetParsing(t *testing.T) {
	t.Parallel()

	const (
		MiB = int64(1 << 20)
		GiB = int64(1 << 30)
	)

	// 1. /proc/meminfo with MemAvailable.
	meminfoWithAvail := `MemTotal:       16384000 kB
MemFree:         1000000 kB
MemAvailable:    8388608 kB
Buffers:          500000 kB
Cached:          2000000 kB
`
	if got := parseLinuxProcMeminfoAvailableBytes(meminfoWithAvail); got != 8*GiB {
		t.Fatalf("parseLinuxProcMeminfoAvailableBytes(MemAvailable) = %d, want %d", got, 8*GiB)
	}

	// 2. /proc/meminfo without MemAvailable -> fallback to MemFree + Buffers + Cached.
	meminfoFallback := `MemTotal:       4194304 kB
MemFree:         262144 kB
Buffers:         131072 kB
Cached:          131072 kB
`
	if got := parseLinuxProcMeminfoAvailableBytes(meminfoFallback); got != 512*MiB {
		t.Fatalf("parseLinuxProcMeminfoAvailableBytes(fallback) = %d, want %d", got, 512*MiB)
	}

	// 3. cgroup v2 root limit (512 MiB remaining) combined with 8 GiB host -> min = 512 MiB -> ~76.8 MiB cache.
	readV2 := func(files map[string]string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			if v, ok := files[p]; ok {
				return []byte(v), nil
			}
			return nil, os.ErrNotExist
		}
	}
	cgAvail, ok := readLinuxCgroupAvailBytes(readV2(map[string]string{
		"/sys/fs/cgroup/memory.max":     "671088640\n", // 640 MiB
		"/sys/fs/cgroup/memory.current": "134217728\n", // 128 MiB used -> 512 MiB remaining
	}))
	if !ok || cgAvail != 512*MiB {
		t.Fatalf("cgroup v2 avail = (%d, %v), want (%d, true)", cgAvail, ok, 512*MiB)
	}
	combined := combineHostAndCgroupAvailableBytes(8*GiB, cgAvail, ok)
	if combined != 512*MiB {
		t.Fatalf("combined host 8GiB + cgroup 512MiB = %d, want %d", combined, 512*MiB)
	}
	if cacheKB := computeHeavySQLiteCacheKBFromBudget(combined, false); cacheKB != -78643 {
		t.Fatalf("512MiB cgroup cacheKB = %d, want -78643", cacheKB)
	}

	// 4. cgroup v2 root "max" + nested /proc/self/cgroup sub-slice limit.
	cgSubAvail, okSub := readLinuxCgroupAvailBytes(readV2(map[string]string{
		"/sys/fs/cgroup/memory.max": "max\n",
		"/proc/self/cgroup":         "0::/system.slice/mangaalpha.service\n",
		"/sys/fs/cgroup/system.slice/mangaalpha.service/memory.max":     "536870912\n", // 512 MiB
		"/sys/fs/cgroup/system.slice/mangaalpha.service/memory.current": "0\n",
	}))
	if !okSub || cgSubAvail != 512*MiB {
		t.Fatalf("cgroup v2 sub-slice avail = (%d, %v), want (%d, true)", cgSubAvail, okSub, 512*MiB)
	}

	// 5. cgroup v1 finite limit.
	cgV1Avail, okV1 := readLinuxCgroupAvailBytes(readV2(map[string]string{
		"/sys/fs/cgroup/memory/memory.limit_in_bytes": "536870912\n", // 512 MiB
		"/sys/fs/cgroup/memory/memory.usage_in_bytes": "0\n",
	}))
	if !okV1 || cgV1Avail != 512*MiB {
		t.Fatalf("cgroup v1 avail = (%d, %v), want (%d, true)", cgV1Avail, okV1, 512*MiB)
	}

	// 6. cgroup v1 unlimited huge sentinel (~8 EiB) must be ignored.
	if cgUnlim, okUnlim := readLinuxCgroupAvailBytes(readV2(map[string]string{
		"/sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n",
		"/sys/fs/cgroup/memory/memory.usage_in_bytes": "104857600\n",
	})); okUnlim || cgUnlim != 0 {
		t.Fatalf("cgroup v1 unlimited sentinel = (%d, %v), want (0, false)", cgUnlim, okUnlim)
	}
}

func TestParseLinuxMaxMapCount(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		content string
		want    int64
	}{
		{name: "default_65530", content: "65530", want: 65530},
		{name: "with_newline_and_whitespace", content: "  262144 \r\n", want: 262144},
		{name: "zero_invalid", content: "0\n", want: 0},
		{name: "negative_invalid", content: "-65530\n", want: 0},
		{name: "non_numeric", content: "unlimited\n", want: 0},
		{name: "trailing_tokens", content: "65530 extra\n", want: 0},
		{name: "empty_string", content: "", want: 0},
		{name: "whitespace_only", content: " \t\n", want: 0},
		{name: "int64_overflow", content: "99999999999999999999999999999\n", want: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseLinuxMaxMapCount(tc.content); got != tc.want {
				t.Fatalf("parseLinuxMaxMapCount(%q) = %d, want %d", tc.content, got, tc.want)
			}
		})
	}
}
