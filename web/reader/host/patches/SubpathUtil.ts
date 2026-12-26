/*
 * Copyright (C) Contributors to the Suwayomi project
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

export class SubpathUtil {
    public static getSubpath(): string {
        return '/reader';
    }

    public static getRouterBasename(): string | undefined {
        return '/reader';
    }

    public static maybeAddAsSuffix(serverUrl: string): string {
        return serverUrl;
    }

    public static getPathname(): string {
        const p = window.location.pathname;
        return p.startsWith('/reader') ? p.slice('/reader'.length) || '/' : p;
    }
}
