# android/app/src/main/jni/AGENTS.md

> 修改本目录任意 C++17 气泡检测、MicroUNet 推理、防撞网重采样、色彩 LUT 或 WASM 导出代码前，必须先查阅 [docs/INVARIANTS.md](../../../../docs/INVARIANTS.md) 及分片 [07-bubble-ai-and-filters.md](../../../../docs/invariants/07-bubble-ai-and-filters.md)（§6.9、§6.10、§6.11、§6.14、§6.15，兼 §6.12 NDK `minSdk 23` 边界）。

## 关键文件

- `bubble_detector_core.{h,cpp}` / `bubble_micro_unet_core.{h,cpp}`：双端共享零 STL 气泡 CV、Stage-1~4 与 MicroUNet v2/v3/v4 核。
- `bubble_wasm_exports.cpp` / `bubble_detector_jni.cpp`：Web `bubble_core.wasm` ABI 导出与 Android JNI 桥接。
- `spatial_filter_core.{h,cpp}` / `color_lut_core.{h,cpp}` / `core_arena.h`：空间去网/重采样/USM、3D 四面体 LUT 与受限 Arena。
- `Android.mk` / `Application.mk` / `tests/host_*_test.cpp` / `tests/fuzz_*.cpp`：NDK 构建配置、宿主机黄金单测与 libFuzzer。

## 硬边界（5 条）

1. **三端 `0 LSB` 确定性与禁 FMA**：
   - 全平台严格保持 `-ffp-contract=off` 与 `#pragma clang fp contract(off)` 禁用 FMA 融合；`dotPlane` 标量路径保持 8 路双累加器/二叉树确定性归约，WASM `expf` 保持 Cody-Waite 两步约简，测地先验 `bubbleComputeCornerSafeGeodesicCh4` 保持纯有理衰减零 libm 差异。
2. **线程池严格锁序与计数守卫（§6.15）**：
   - `bubbleMicroUNetShutdownThreadPool` 与派发必须严格按 `gPoolDispatchMu -> gPoolMu` 加锁；`poolWorkerEntry` 的 `tid >= gPoolActiveThreads` 或 `gPoolShutdown` 早退分支**严禁递减 `gPoolRemainingHelpers`**（防下溢死锁），`parallelFor` 遇 `gPoolShutdown` 立即当前线程串行完成。
3. **非有限值 `qNaN` 显式透传与 `BUBBLE_STATUS_OOM`**：
   - `siluScalar`/`sigmoidScalar`/MHSA Softmax 遇 `!isfinite` 必须显式透传 `qNaN`（严禁归零洗白），由上层 `hasOnlyFiniteFloats` 回退经典 256 CV；一切 Arena 与临时缓冲分配经溢出上界校验，失败统一返回 `BUBBLE_STATUS_OOM`。
4. **零 STL 单 `.so` 与 `minSdk 23` Cortex-A9 红线**：
   - `Application.mk` 锁定 `APP_PLATFORM := android-23` 与 `APP_STL := none`；`Android.mk` 显式列出 6 个 `.cpp`（绝不含 `bubble_wasm_exports.cpp`）构建单一 `libmangaresample.so`，核心头禁 STL/`<jni.h>`/`<android/`；`armeabi-v7a` 禁 `-mcpu=cortex-a53`，64 位维持 `16384` 页对齐。
5. **改后必重编 WASM 并过宿主机 ASan 与 60s Fuzz**：
   - 修改任何气泡或滤波核心 C++ 后，必须同一提交重编 `web/reader/public/models/bubble_core.wasm` 并跑通宿主测试、WASM 对拍与 60s libFuzzer。

## 本地验证

```bash
bash scripts/build-bubble-wasm.sh && bash scripts/build-bubble-wasm.sh --check
node --test scripts/bubble-detector*.test.cjs scripts/invariants-gate*.test.cjs
bash scripts/heavy-verify/run-all.sh --only-cpp-fuzz --fuzz-seconds 60
```
