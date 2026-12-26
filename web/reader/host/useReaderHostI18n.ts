/*
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.16)

import { useCallback, useSyncExternalStore } from 'react';
import {
    resolveReaderUiLang,
    rt as translateReaderHost,
    subscribeReaderUiLang,
} from './ReaderHostI18n.ts';

export function useReaderHostLang(): string {
    return useSyncExternalStore(subscribeReaderUiLang, resolveReaderUiLang);
}

export function useReaderHostI18n(): {
    lang: string;
    rt: (key: string, vars?: Record<string, string | number>) => string;
} {
    const lang = useReaderHostLang();
    const rt = useCallback(
        (key: string, vars?: Record<string, string | number>) => translateReaderHost(key, vars, lang),
        [lang],
    );
    return { lang, rt };
}
