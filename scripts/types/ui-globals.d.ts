// Thin host/WebView bridge declarations for internal/httpserver/static/ui/src/*.js
// and e-ink/Android shell bridges. Strictly limited to real host symbols so
// undefined or misspelled identifiers still fail TS2304/TS2552.

interface FK115AndroidBridge {
  isLocalMode?: () => boolean;
  setSystemBarTheme?: (bgHex: string, lightIcons: boolean) => void;
}

interface MangaAlphaAndroidBridge {
  isApp?: () => boolean;
  isEinkMode?: () => boolean;
}

interface WindowEventMap {
  'fk115-folder': CustomEvent<string>;
  'mangaalpha:reader-return': CustomEvent<Record<string, any>>;
}

interface Window {
  FK115AndroidBridge?: FK115AndroidBridge;
  MangaAlphaAndroid?: MangaAlphaAndroidBridge;
  __mangaalphaOnReaderReturn?: (detail?: Record<string, any>) => any;
  __fk115EinkKey?: (action: string) => void;
}
