# Speech-Bubble Segmentation Model — Academic Dataset Acknowledgements

MangaAlpha's built-in **Natural In-Place Speech Bubble Sticker Zoom** feature ships an independently trained, compact neural segmentation weight file:

- **Model artifact**: `web/reader/public/models/bubble_micro_unet_v2.mabm` (and standard Android edition asset)
- **Architecture**: `BubbleMicroUNet v2.2` (10-stage / 33-conv depthwise-separable residual U-Net with `d=(2,4)` dilated bottleneck & full-res `256×256` refinement, `256×256×4` input with white-core cavity-flood + dual-scale tap prior)
- **Artifact footprint**: `221,508` bytes (`216.3 KiB`, FP16 weights + FP32 biases, IEEE CRC32 `0x54de9df5`)

> **Zero Dataset Redistribution Notice**: MangaAlpha distributes **only** the independently trained `216.3 KiB` neural network parameter file (`.mabm`). **No** manga page images, cropped panels, or original dataset annotations are bundled, mirrored, or redistributed in this repository or in any release artifact.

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
