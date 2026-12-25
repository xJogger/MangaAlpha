# Speech-Bubble Segmentation Model — Academic Dataset Acknowledgements

MangaAlpha's built-in **Natural In-Place Speech Bubble Sticker Zoom** feature ships an independently trained, compact neural segmentation weight file:

- **Model artifacts (Dual-Tier)**:
  - **Web Fast (`v4-Web-Fast`)**: `web/reader/public/models/bubble_micro_unet_v2.mabm` (`arch=4`, `320×320×5` input with 8-connected cavity-flood + color-page chroma barrier channel `ch4`, `(20,32,72,160 -> 400)` encoder/decoder, `nBot=4`, `TinyBottleneckMHSA` `dAttn=96 / 4 heads`, `cr=20`, `outChannels=3`, `1,084,926` bytes / `1.03 MiB`, W8A32 symmetric INT8 weights + FP16 scales + FP32 biases)
  - **Android Standard Pro (`v4-App-Pro`)**: `android/app/src/standard/assets/bubble_micro_unet_v2.mabm` (`arch=4`, `384×384×5` input with color-page chroma barrier channel `ch4`, `(24,44,104,240 -> 592)` encoder/decoder, `nBot=4`, `TinyBottleneckMHSA` `dAttn=128 / 8 heads`, `cr=28`, `outChannels=3`, `2,295,358` bytes / `2.19 MiB`, W8A32 symmetric INT8 + FP16 scales + FP32 biases, IEEE CRC32 `0x600b993e`; omitted completely from the `eink` APK flavor)
- **Weight License Decoupling**: Pure-numerical `.mabm` weights are independently licensed under **CC-BY-NC-4.0** (see [`models/LICENSE-WEIGHTS`](../../models/LICENSE-WEIGHTS)), cleanly decoupled from MangaAlpha's MIT-licensed C++17 / WASM / Go / TS / Kotlin inference engine source code.

> **Zero Dataset Redistribution Notice**: MangaAlpha distributes **only** the independently trained compact neural network parameter files (`.mabm`). **No** manga page images, cropped panels, or original dataset annotations are bundled, mirrored, or redistributed in this repository or in any release artifact.

---

## Acknowledged Academic Datasets

During offline model training, the following academic manga datasets were used, and we gratefully acknowledge their authors and institutions:

### 1. Manga109-s (87-book commercial subset)

- **Maintainer**: Aizawa-Yamasaki-Matsui Lab, The University of Tokyo (`http://www.manga109.org/`)
- **Standard Citations**:
  - Kiyoharu Aizawa, Azuma Fujimoto, Atsushi Otsubo, Toru Ogawa, Yusuke Matsui, Koki Tsubota, and Hikaru Ikuta, *"Building a Manga Dataset 'Manga109' with Annotations for Multimedia Applications"*, **IEEE MultiMedia**, vol. 27, no. 2, pp. 8–18, 2020.
  - Yusuke Matsui, Kota Ito, Yuji Aramaki, Azuma Fujimoto, Toru Ogawa, Toshihiko Yamasaki, and Kiyoharu Aizawa, *"Sketch-based Manga Retrieval using Manga109 Dataset"*, **Multimedia Tools and Applications (MTAP)**, vol. 76, no. 20, pp. 21811–21838, 2017.

### 2. MS92 / MangaSegmentation

- **Attribution**: `"Copyrighted by Minshan Xie"`
- **Citation**:
  - Minshan Xie et al., *MangaSegmentation (MS92)*, **CVPR 2025**.

---

## Training Text Synthesis Fonts

Procedural Chinese scanlation text augmentation during training used open-source fonts under the SIL Open Font License 1.1 (Noto Sans CJK / Noto Sans SC/TC). No font binaries are embedded in the `.mabm` weights.
