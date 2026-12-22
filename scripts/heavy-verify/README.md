# MangaAlpha Heavy Verification Suite

This directory provides self-contained, zero-secret heavy verification suites designed for high-confidence pre-release hardening on dedicated Linux/ARM64 hosts or CI runners:

1. **4A — Go Native Fuzzing + C++17 `libFuzzer + ASan + UBSan`**
   - Go targets (`go test -fuzz=...`):
     - `internal/archive/fuzz_test.go`: `FuzzZIPListAndRead`, `FuzzRAROpenAndList`, `FuzzPDFSyntaxAndXref`, `FuzzEPUBParseAndDRMProbe`
     - `internal/extmeta/fuzz_test.go`: `FuzzTitleCleanAndMagazineIssue`, `FuzzFuzzyMatchScore`
     - `internal/natsort/fuzz_test.go`: `FuzzLessProperties`, `FuzzLessStrictWeakOrderASCII`
     - `internal/kobo/fuzz_test.go`: `FuzzKoboSyncTokenAndRoutes`, `FuzzKoboShortAliasAndDeviceProfile`, `FuzzKoboUploadPathGuard`
   - C++17 JNI core targets (`clang++ -std=c++17 -O1 -g -fsanitize=fuzzer,address,undefined`):
     - `android/app/src/main/jni/tests/fuzz_bubble_detector.cpp`
     - `android/app/src/main/jni/tests/fuzz_spatial_color_filter.cpp`

2. **4B — `dm-delay` Slow-HDD 500k-Volume Soak & `SIGKILL` Crash-Recovery Audit**
   - `soak_and_chaos.py` (pure Python 3 standard library, zero external pip packages):
     - Optionally wraps a sparse ext4 backing image in Linux device-mapper `dm-delay` (default `10ms` read / `14ms` write) with guaranteed signal/exit cleanup (`umount` -> `dmsetup remove` -> `losetup -d` -> unlink image).
     - Drives 5 concurrent traffic classes against a live `mangaalpha` server seeded by `perfseed`: reader page reads & progress writes, bookshelf deep pagination/tag/FTS queries, `/admin/api/status` & `/admin/api/cache` polling, local archive mutations + `/api/agent/v1/ingest/notify`, and deferred cover warm-up (`?defer=1`).
     - Executes an intensive concurrent write storm, delivers `SIGKILL` (`kill -9`) mid-flight, restarts the server for WAL recovery and ingest convergence, cleanly shuts down via `SIGTERM`, and enforces 4 read-only SQLite invariants:
       1. `PRAGMA integrity_check` == `"ok"`
       2. `PRAGMA foreign_key_check` == `0` violations
       3. Exact zero-drift match for `global_stats_rollup` and `cache_stats_rollup` vs base tables
       4. `0` non-terminal rows (`queued` / `running` / `retrying` / `waiting_scan`) in `external_ingest_logs`

3. **2b — 4-Profile Kernel-Isolated Resource Matrix (`resource_matrix_runner.py`)**
   - Seeds once via `cmd/perfseed --with-legacy-aux-dbs --legacy-upgrade-pending`, clones per profile with `cp -a --reflink=auto`, and executes 4 sequential Linux `cgroup v2` (`systemd-run --scope`) + `taskset` + `sysctl` profiles (`p1_1c_768m`, `p2_8c_1g`, `p3_2c_4g`, `p4_8c_highmem_vma`) with single-core anti-starvation P99 probes, OOM/RSS enforcement, `PRAGMA shrink_memory` drop audit, and temporary `vm.max_map_count=16384` fault injection.

4. **4C — Native ARM64 Docker Production Image & Redroid Release APK Smoke**
   - `arm64_prod_and_apk.sh`:
     - Builds and runs the repository `Dockerfile`, verifying non-root execution, `/health`, `/setup`, local library scan with zero implicit unpacking, page listing/image read, and zero container panics.
     - On `aarch64` hosts when `--apk-dir` is provided, launches `redroid/redroid:14.0.0_64only-latest`, verifies `ro.product.cpu.abi == arm64-v8a`, installs and launches `mangaalpha-arm64.apk` and/or `mangaalpha-eink.apk`, checks process liveness and `logcat` for zero fatal crashes / `UnsatisfiedLinkError`, and validates `screencap -p` PNG integrity.

## Quick Start

### Unified Run (Cloud / Root Linux / ARM64)

```bash
sudo bash scripts/heavy-verify/run-all.sh \
  --out-dir /tmp/mangaalpha-heavy-out \
  --fuzz-seconds 60 \
  --scale c1 \
  --soak-seconds 300 \
  --apk-dir /path/to/signed-apks
```

### Non-Root Local Smoke Run

```bash
bash scripts/heavy-verify/run-all.sh \
  --out-dir /tmp/mangaalpha-smoke-out \
  --fuzz-seconds 5 \
  --scale smoke \
  --soak-seconds 15 \
  --no-dm-delay \
  --skip-docker \
  --skip-apk
```

### Incremental Fuzzing Flags

Stage 1 (`4A`) supports fine-grained fuzz toggles in addition to `--skip-fuzz` (which skips both Go and C++17 fuzzing):

- `--skip-go-fuzz`: skips only `4A_go_fuzz` while still running `4A_cpp_libfuzzer`
- `--skip-cpp-fuzz`: skips only `4A_cpp_libfuzzer` while still running `4A_go_fuzz`
- `--skip-resource-matrix`: skips Stage 2b (`resource_matrix_runner.py`)
- `--only-cpp-fuzz`: runs only `4A_cpp_libfuzzer` (shorthand for `--skip-go-fuzz --skip-soak --skip-resource-matrix --skip-docker --skip-apk`)

```bash
# Run only C++17 libFuzzer + ASan + UBSan (e.g. after JNI/model-only changes)
bash scripts/heavy-verify/run-all.sh \
  --only-cpp-fuzz \
  --fuzz-seconds 30 \
  --out-dir /tmp/mangaalpha-cpp-fuzz-out

# Run Go fuzzing + soak while skipping C++17 libFuzzer
bash scripts/heavy-verify/run-all.sh \
  --skip-cpp-fuzz \
  --skip-docker \
  --skip-apk \
  --no-dm-delay \
  --scale smoke \
  --soak-seconds 15 \
  --out-dir /tmp/mangaalpha-go-fuzz-out
```

### Individual Suites & Unit Tests

```bash
# Python unit tests + real-process smoke soak & SIGKILL zero-drift E2E test
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts/heavy-verify -p 'test_*.py' -v

# Go fuzz seed corpus check (< 5s)
go test -count=1 ./internal/archive ./internal/extmeta ./internal/natsort ./internal/kobo -run '^Fuzz'

# Single Go fuzz target
go test ./internal/archive -run='^$' -fuzz='^FuzzZIPListAndRead$' -fuzztime=30s

# C++17 libFuzzer + ASan + UBSan build & run
clang++ -std=c++17 -O1 -g -fsanitize=fuzzer,address,undefined \
  -Iandroid/app/src/main/jni \
  android/app/src/main/jni/bubble_micro_unet_core.cpp \
  android/app/src/main/jni/bubble_detector_core.cpp \
  android/app/src/main/jni/tests/fuzz_bubble_detector.cpp \
  -o /tmp/fuzz_bubble_detector -lm
/tmp/fuzz_bubble_detector -runs=10000

clang++ -std=c++17 -O1 -g -fsanitize=fuzzer,address,undefined \
  -Iandroid/app/src/main/jni \
  android/app/src/main/jni/spatial_filter_core.cpp \
  android/app/src/main/jni/color_lut_core.cpp \
  android/app/src/main/jni/tests/fuzz_spatial_color_filter.cpp \
  -o /tmp/fuzz_spatial_color_filter -lm
/tmp/fuzz_spatial_color_filter -runs=10000
```

## Outputs

- `HEAVY_VERIFY_REPORT.md` & `heavy-verify.json`: Aggregated multi-stage report
- `soak/soak-chaos-report.md` & `soak/soak-chaos-report.json`: Latency percentiles, RSS/FD telemetry, WebDAV Range stats, and SQLite audit results
- `resource-matrix/resource-matrix.md` & `resource-matrix/resource-matrix.json`: 4-profile cgroup/CPU/VMA stress matrix timings, P99 probes, OOM/RSS/shrink telemetry
- `arm64/arm64-prod-apk-report.json`: Docker production E2E & Redroid APK verification results + PNG screenshots
- `crashes/`: Any Go or C++ crash reproducer artifacts captured during fuzzing
