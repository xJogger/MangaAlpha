# Speech-Bubble Segmentation Model — Academic Dataset Acknowledgements

MangaAlpha's built-in **Natural In-Place Speech Bubble Sticker Zoom** feature ships an independently trained, compact neural segmentation weight file:

- **Model artifact**: `web/reader/public/models/bubble_micro_unet_v2.mabm` (and standard Android edition asset)
- **Architecture**: `BubbleMicroUNet v3` (`arch=3`, `256×256×4` input with 8-connected cavity-flood + enclosed-kanji escape + dual-scale tap prior, `c=(24,40,96,192,256)` encoder/decoder with `nBot=4 d=(1,2,4,6)` dilated bottleneck, `cr=32 d=(1,2)` full-res refinement, and dual heads `outChannels=2`: `probSticker` + `probOwnRim`)
- **Artifact footprint**: `1,082,392` bytes (`1,057.0 KiB` / `1.03 MiB`, Brotli `~935.1 KiB`, FP16 weights + FP32 biases, IEEE CRC32 `0xf54ba999`)

> **Zero Dataset Redistribution Notice**: MangaAlpha distributes **only** the independently trained `1.03 MiB` neural network parameter file (`.mabm`). **No** manga page images, cropped panels, or original dataset annotations are bundled, mirrored, or redistributed in this repository or in any release artifact.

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
