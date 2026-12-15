# Speech-Bubble Segmentation Model — Academic Dataset Acknowledgements

MangaAlpha's built-in **Natural In-Place Speech Bubble Sticker Zoom** feature ships an independently trained, compact neural segmentation weight file:

- **Model artifact**: `web/reader/public/models/bubble_micro_unet_v2.mabm` (and standard Android edition asset)
- **Architecture**: `BubbleMicroUNet v4` (`arch=4`, `384×384×5` input with 8-connected cavity-flood + enclosed-kanji escape + corner-safe geodesic channel `ch4`, asymmetric `S/16` `(20,32,64,128 -> 320)` encoder/decoder with `nBot=3 d=(1,2,4)` dilated bottleneck + `TinyBottleneckMHSA` `dAttn=64 / 4 heads / 2D SinCos PosEmbed`, `cr=24 d=(1,2)` full-res refinement, and 3 heads `outChannels=3`: `probSticker` + `probOwnRim` + `probNeckWall`, distilled from an offline 89M ConvNeXt-V2-Base 512px Teacher via 3-Gate anti-hallucination filtering)
- **Artifact footprint**: `588,078` bytes (`574.3 KiB`, Brotli `523.3 KiB`, W8A32 per-output-channel symmetric INT8 weights + FP16 scales + FP32 biases, IEEE CRC32 `0xb4be240a`)

> **Zero Dataset Redistribution Notice**: MangaAlpha distributes **only** the independently trained `574.3 KiB` neural network parameter file (`.mabm`). **No** manga page images, cropped panels, or original dataset annotations are bundled, mirrored, or redistributed in this repository or in any release artifact.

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
