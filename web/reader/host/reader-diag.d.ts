/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

export {};

declare global {
    interface MangaAlphaReaderDiagSnapshot {
        readonly activeTextures: number;
        readonly activeFramebuffers: number;
        readonly unclosedImageBitmaps: number;
        readonly pinnedBlobUrls: number;
        readonly cachedBlobUrls: number;
        readonly wasmMemoryBytes: number;
    }

    interface MangaAlphaReaderDiag extends MangaAlphaReaderDiagSnapshot {
        (): MangaAlphaReaderDiagSnapshot;
        readonly snapshot: () => MangaAlphaReaderDiagSnapshot;
    }

    interface Window {
        __MA_READER_DIAG__?: MangaAlphaReaderDiag;
    }
}
