// INVARIANT(§6.1)
// Thin host/WebView bridge and internal SPA namespace declarations for
// internal/httpserver/static/ui/src/*.js. Strictly limited to real host and
// MA namespace symbols so undefined or misspelled identifiers still fail TS2304/TS2552.

interface FK115AndroidBridge {
  isLocalMode?: () => boolean;
  setSystemBarTheme?: (bgHex: string, lightIcons: boolean) => void;
  getAppLanguage?: () => string;
  setAppLanguage?: (lang: string) => void;
}

interface MangaAlphaAndroidBridge {
  isApp?: () => boolean;
  isEinkMode?: () => boolean;
  getUiLang?: () => string;
  setUiLang?: (lang: string) => void;
  downloadGet?: (pathOrUrl: string, fallbackFilename?: string) => boolean;
  downloadPost?: (path: string, jsonBody: string, fallbackFilename?: string, userId?: string) => boolean;
  beginBlobDownload?: (filename: string, mimeType?: string) => string;
  appendBlobChunk?: (token: string, base64Chunk: string) => boolean;
  finishBlobDownload?: (token: string) => boolean;
  abortBlobDownload?: (token: string) => void;
}

interface MAAndroidDownloadNamespace {
  isAvailable: () => boolean;
  hasBlobBridge: () => boolean;
  downloadGet: (pathOrUrl: string, fallbackFilename?: string) => boolean;
  downloadPost: (path: string, payloadObj: any, fallbackFilename?: string, userId?: string) => boolean;
  downloadBlob: (blobOrContent: Blob | Uint8Array | string, filename: string, mimeType?: string) => Promise<boolean>;
}

interface MARawHtml {
  readonly value: string;
  toString(): string;
  [key: symbol]: any;
}

interface MAAuthState {
  claimed: boolean;
  authenticated: boolean;
  userId?: string;
  username: string;
  role?: string;
  isAdmin?: boolean;
  allowNsfw?: boolean;
  showNsfw?: boolean;
  allLibraries?: boolean;
  authorizedLibrariesCount?: number;
  hasHiddenLibraries?: boolean;
  version?: string;
  codename?: string;
  codenameQuote?: string;
  defaultCoverPolicy?: string;
  recoveredUnauthorized?: boolean;
  [key: string]: any;
}

interface MADisplayPrefs {
  shelfPageSize?: number;
  shelfInfiniteScroll?: boolean;
  shelfExpandAdvanced?: boolean;
  homeContinueSize?: number;
  homeUpdatedSize?: number;
  homeAddedSize?: number;
  seriesBooksView?: string;
  coverFit?: string;
  [key: string]: any;
}

interface MATaxonomiesState {
  loaded: boolean;
  key: string;
  genres: string[];
  tags: string[];
  publishers: string[];
  [key: string]: any;
}

interface MAState {
  auth: MAAuthState;
  themeMode: string;
  theme: string;
  cardSize: string;
  displayPrefs: MADisplayPrefs;
  displayPrefsUserId: string;
  seriesBooksViewOverride: { seriesId: string; mode: string };
  seriesBooks: any;
  bookCoverObserver: IntersectionObserver | null;
  libraries: any[];
  librariesScopeKey: string;
  taxonomies: MATaxonomiesState;
  routeSeq: number;
  pollTimer: any;
  pollFn: ((...args: any[]) => any) | null;
  pollRun: ((...args: any[]) => any) | null;
  pollSeq: number | null;
  pollToken: number;
  pollInFlight: boolean;
  pollInFlightToken: number;
  coverVer: number;
  coverVerUserId: string;
  catalogRev: any;
  catalogRevUserId: string;
  authCheckedAt: number;
  authRecovering?: boolean;
  authTimeoutMs?: number;
  adminTab: string;
  adminBangumiReqSeq?: number;
  adminJobsReqSeq?: number;
  adminLibrariesReqSeq?: number;
  adminOverviewReqSeq?: number;
  adminSettingsReqSeq?: number;
  adminUpdateBannerReqSeq?: number;
  adminUsersReqSeq?: number;
  agentAuthReqSeq?: number;
  bookDetailReqSeq?: number;
  seriesDetailReqSeq?: number;
  shelfReqSeq?: number;
  bgmAgentIncludeNsfw?: boolean;
  bgmOAuthLastState?: string;
  bgmOAuthRefreshTarget?: any;
  bgmProxyProbeHTML: string;
  updateStatus: any;
  selfUpdateTracker: any;
  extSourceNames: Record<string, any>;
  extMetaGuideOpen: boolean;
  extMetaRepoDraft: any;
  extMetaBatchSubmitting: boolean;
  extMetaComicInfoDraft?: any;
  extMetaExportDraft: any;
  extMetaLibExportDraft?: any;
  fromPath?: string;
  historyView?: any;
  pageFavoritesView?: any;
  shelfAnchor?: any;
  shelfObserver: IntersectionObserver | null;
  shelfOverlayCleanup?: (() => void) | null;
  shelfResizeCleanup: (() => void) | null;
  shelfAbort: AbortController | null;
  shelfRefreshAbort?: AbortController | null;
  shelfView?: any;
  activeActionMenu?: any;
}

interface MALocaleMeta {
  code: string;
  autonym: string;
  shortBadge: string;
  dateLocale: string;
  readerLocale: string;
  isSourceLocale: boolean;
}

interface MAI18nPendingOp {
  kind: 'register' | 'extend';
  meta?: MALocaleMeta;
  code?: string;
  dictLoader?: Record<string, string> | (() => Record<string, string>);
  errorDictLoader?: Record<string, any> | (() => Record<string, any>);
  dictOrLoader?: Record<string, string> | (() => Record<string, string>);
  errorDictOrLoader?: Record<string, any> | (() => Record<string, any>);
}

interface MAI18nNamespace {
  locales: MALocaleMeta[];
  byCode: Record<string, MALocaleMeta>;
  _pending: MAI18nPendingOp[];
  registerLocale: (
    meta: MALocaleMeta,
    dictLoader?: Record<string, string> | (() => Record<string, string>),
    errorDictLoader?: Record<string, any> | (() => Record<string, any>),
  ) => MALocaleMeta | void;
  extendLocale: (
    code: string,
    dictOrLoader?: Record<string, string> | (() => Record<string, string>),
    errorDictOrLoader?: Record<string, any> | (() => Record<string, any>),
  ) => void;
  listLocales: () => MALocaleMeta[];
  getLocaleMeta: (code?: string) => MALocaleMeta | null;
  isSupported: (code?: any) => boolean;
  getUiLang: () => string;
  setUiLang: (
    code: string,
    opts?: { fromNative?: boolean; persist?: boolean; rerender?: boolean; forceRerender?: boolean; notifyNative?: boolean },
  ) => string;
  t: (key: any, vars?: Record<string, any>) => string;
  translateApiError: (code: any, fallbackMsg?: any, httpStatus?: number, defaultTemplate?: string) => string;
  localizeCallbackMessage: (data: { code?: any; message?: any } | null | undefined, fallbackMsg: string) => string;
  formatDate: (ts: any, opts?: Intl.DateTimeFormatOptions) => string;
  closeLangMenu?: (restoreFocus?: boolean) => void;
  renderLangControlHTML: (opts?: { id?: string }) => string;
  bindLangControls: (root?: any) => void;
}

interface MACoreNamespace {
  DISPLAY_PREFS: Record<string, any>;
  WEEKDAY_NAMES: string[];
  CHUNKED_UPLOAD_THRESHOLD: number;
  mergedWorks: any;
  isAdminUser: () => boolean;
  resetDisplayPrefs: () => void;
  getCardSize: () => string;
  setCardSize: (raw: any, opts?: { persist?: boolean; silent?: boolean }) => string;
  teardownShelfObserver: () => void;
  isAbortError: (err: any) => boolean;
  displayPref: (name: string) => any;
  ensureDisplayPrefs: (opts?: any) => Promise<any>;
  saveDisplayPref: (name: string, value: any) => Promise<any>;
  bindDisplayPrefControls: (root: any) => void;
  displayPrefCardHTML: () => string;
  copyTextSafeGlobal: (text: string) => Promise<boolean>;
  esc: (v: any) => string;
  rawHtml: (trustedStr: any) => MARawHtml;
  html: (strings: TemplateStringsArray, ...values: any[]) => string;
  getRouteSignal: () => AbortSignal | undefined;
  resetRouteAbortController: () => AbortSignal | undefined;
  getModalSignal: () => AbortSignal | undefined;
  resetModalAbortController: () => AbortSignal | undefined;
  safeRedirectTarget: (raw: any, fallback?: string) => string;
  fmtBytes: (n: any) => string;
  fmtMiB: (n: any) => string;
  bytesToMiBInput: (bytes: any, fallbackMiB: any) => string;
  mibInputToBytes: (raw: any) => string | null;
  fmtTime: (iso: any) => string;
  fmtBgmCollectionType: (t: any) => string;
  renderSeriesTrackerBadge: (t: any) => string;
  PROVIDER_CAPABILITIES: Readonly<Record<string, Readonly<{
    isPhysicalArchive: boolean;
    isRemoteMount: boolean;
    requiresCloudArchiveTrafficPrompt: boolean;
    requiresRemoteSyncTrafficPrompt: boolean;
  }>>>;
  getProviderCapabilities: (p: any) => Readonly<{
    isPhysicalArchive: boolean;
    isRemoteMount: boolean;
    requiresCloudArchiveTrafficPrompt: boolean;
    requiresRemoteSyncTrafficPrompt: boolean;
  }>;
  isRemoteMountProvider: (p: any) => boolean;
  isPhysicalArchiveProvider: (p: any) => boolean;
  isCloudArchiveTrafficProvider: (p: any) => boolean;
  hasCloudArchiveCoverSource: (
    lib: any,
    opts?: { providerOverride?: string; unionSources?: any[] | null; libByID?: Map<string, any> | null },
  ) => boolean;
  providerLabel: (p: any, acctName?: string) => string;
  libraryByID: (id: any) => any;
  librarySourceText: (id: any) => string;
  ensureLibrariesLoaded: () => Promise<any>;
  formatScheduleSummary: (sched: any) => string;
  pipelineStageLabel: (stage: any) => string;
  toast: (msg: string, kind?: string) => void;
  stopPolling: (expectedSeq?: any) => void;
  schedulePoll: (fn: (...args: any[]) => any, delayMs: number, expectedSeq?: any) => void;
  api: (url: string, opts?: any) => Promise<any>;
  fetchAuthenticatedBlob: (url: string, opts?: any) => Promise<{ blob: Blob; resp: Response }>;
  startOfflineDownload: (url: string, body?: Record<string, any>) => Promise<boolean>;
  recoverUserContext: () => any;
  recoverUnauthorized: (data?: any) => any;
  closeModal: () => void;
  openModal: (opts: {
    title: string;
    subheadHTML?: string;
    bodyHTML: string;
    footHTML?: string;
    maxWidth?: string;
    anchored?: boolean;
    stable?: boolean;
    onMount?: (body: any) => any;
  }) => void;
  closeConfirmModal: (accepted?: boolean) => void;
  confirmModal: (message: string, opts?: {
    title?: string;
    confirmText?: string;
    cancelText?: string;
    danger?: boolean;
    checkboxLabel?: string;
    checkboxId?: string;
    onRemember?: (checked: boolean) => void;
  }) => Promise<boolean>;
  xhrUploadFormData: (url: string, formData: any, opts?: any) => Promise<any>;
  uploadFileInChunks: (url: string, file: any, opts?: any) => Promise<any>;
  renderActionMenu: (label: string, itemsHTML: string, ariaLabel?: string, btnClass?: string, extraTriggerAttrs?: string) => string;
  actionMenuItem: (label: string, attrs?: string, danger?: boolean) => string;
  closeActionMenu: (restoreFocus?: boolean) => void;
  navigate: (url: string, replace?: boolean) => void;
  renderShell: (activeNav: string, innerHTML: string, searchVal?: string) => void;
  seriesVersionURL: (s: any) => string;
  seriesCardHTML: (s: any, libraryID?: string) => string;
  posterSkeletonHTML: (count?: number) => string;
  posterSkeletonGridHTML: (count: number) => string;
  filterChipsHTML: (filters: any) => string;
  renderSetup: () => void;
  renderLogin: () => void;
  mountSweepWatchProbe: (opts: any) => any;
  applySweepWatchChanges: (watchState: any, slot: any, libByID: any) => Promise<any>;
  renderLocalWatchFieldHTML: (prefix: string, checked?: boolean) => string;
  bindLocalWatchField: (opts: any) => any;
  renderCD2WatchCardHTML: (cfg: any, allLibs: any) => string;
  bindCD2WatchCard: (body: any, cfg: any, allLibs: any) => void;
  // Populated by 50-account-collections-history-kobo.js and 90-cover-loader-and-init.js:
  isAndroidClient: () => boolean;
  isAndroidLocalClient: () => boolean;
  androidSettingsLink: () => string;
  clearProtectedDom: () => void;
  unmaskApp: () => void;
  isAccessRevokedError: (err: any) => boolean;
  resolveAuthTimeoutMs: (fallbackMs?: number) => number;
  withRequestTimeout: (fn: any, opts?: any) => Promise<any>;
  hasAuthScopeChanged: (prevAuth: any, nextAuth: any) => boolean;
  handleVisibilityAuthCheck: (opts?: { authTimeoutMs?: number; minIntervalMs?: number }) => Promise<void> | void;
  route: (opts?: { reuseAuth?: boolean; scrollTop?: boolean; shelfAnchor?: any; authTimeoutMs?: any }) => Promise<void>;
}

interface PageFavoriteDTO {
  id: string;
  bookId?: string | null;
  seriesId?: string | null;
  pageNumber: number;
  crop?: number[];
  seriesTitle?: string;
  bookTitle?: string;
  bookNumberLabel?: string;
  bgmSubjectId?: number;
  isNsfw?: boolean;
  width?: number;
  height?: number;
  mimeType?: string;
  byteSize?: number;
  sourceAvailable?: boolean;
  thumbnailUrl?: string;
  imageUrl?: string;
  downloadUrl?: string;
  createdAt?: string;
}

interface MAShelfNamespace {
  // 10-bookshelf.js
  renderHome: () => void;
  renderHomeContinueHTML: (books: any, target?: number) => string;
  homeContinueFetchSize: (target?: number) => number;
  alignedGridPageSize: (target: number, cols: number) => number;
  pageGridColumns: (gridEl?: any) => number;
  alignHomeGridElement: (gridEl: any) => void;
  teardownHomeGridObserver: () => void;
  syncHomeSlotGrid: (slotEl: any, seq: number) => void;
  normalizeSearchFallback: (res: any, currentQuery?: string) => any;
  renderSearchFallbackBannerHTML: (fallback: any) => string;
  renderLibraries: (libraryID?: string, opts?: any) => Promise<any>;
  recordShelfAnchor: (el?: any) => void;
  // 20-detail-series.js
  currentUserId: () => string;
  loadCoverVersion: (bump?: boolean) => void;
  bumpCoverVersion: () => void;
  syncCatalogRevision: (rev: any) => boolean;
  coverThumbURL: (type: string, id: string, ver?: any) => string;
  isSeriesPath: (pathname?: string) => boolean;
  openBatchMaintModal: (opts: any) => void;
  renderSeriesDetail: (seriesID: string, opts?: any) => Promise<any>;
  renderMaintJobRows: (jobs: any, opts?: any) => string;
  bindMaintCancelButtons: (container: any, onCancelled?: any) => void;
  bindFeedbackTelemetryControls: (card: any, currentStatus?: any, isActive?: any, onStatusUpdated?: any) => void;
  // 25-detail-modals-book.js
  openBangumiMatchModal: (seriesID: string, detail: any, onBound?: any) => void;
  openMetadataEditModal: (seriesID: string, detail: any, onSaved?: any) => void;
  openBookUnlockModal: (bookID: string, bookTitle: string, opts?: any) => void;
  comicInfoStatusMeta: (status: any) => any;
  bookSafeHttpURL: (raw: any) => string;
  openBookCoverModal: (bookID: string, bookTitle: any, rawMeta?: any, coverEl?: any, triggerBtn?: any, opts?: any) => void;
  openBookBangumiModal: (bookID: string, seriesBound?: any, currentBgmID?: any, opts?: any) => void;
  renderBookDetail: (bookID: string, opts?: any) => Promise<any>;
  renderAdminRetainedRecordsCardHTML: () => string;
  bindAdminRetainedRecordsCard: (body: any, opts?: any) => void;
  loadDetailRetainedBanner: (kind: string, entityID: string, opts?: any) => Promise<any>;
  renderMetadataDataToolsCardsHTML: (libs: any) => string;
  bindMetadataDataToolsCards: (body: any, libs: any) => void;
  // 26-virtual-chapters.js
  isSingleVirtualPackSeries: (books: any[], booksTotal: number) => boolean;
  isUnparsedVirtualCandidate: (book: any) => boolean;
  resolveVirtualStartTarget: (actionTarget: any, startTarget: any, seriesID: string, books?: any[], readBooksCount?: number) => {
    href: string;
    prefix: string;
    middle: string;
    suffix: string;
    fullLabel: string;
  } | null;
  renderSinglePackVirtualChapters: (opts: {
    seriesID: string;
    pack: any;
    booksBody: any;
    headingEl?: any;
    batchToggleBtn?: any;
    viewMode: string;
    isCurrent: () => boolean;
    bindCovers?: (root: any) => void;
    onSeriesMutated?: () => Promise<any> | void;
  }) => void;
  renderVirtualPackRowInnerHTML: (book: any, opts: {
    batchSelectMode?: boolean;
    isSelected?: boolean;
    extra?: any;
  }) => string;
  renderVirtualPackCardHTML: (book: any, opts: {
    batchSelectMode?: boolean;
    isSelected?: boolean;
    extra?: any;
  }) => string;
  parseSingleBookVirtualChapters: (book: any, opts?: {
    triggerBtn?: any;
    force?: boolean;
    isCurrent?: () => boolean;
    onParsed?: (res: any) => Promise<any> | void;
    onSingle?: (res: any) => Promise<any> | void;
  }) => Promise<any>;
  openVirtualPackDrawer: (opts: {
    seriesID: string;
    pack: any;
    onMutated?: () => Promise<any> | void;
  }) => void;
  openVirtualChapterFileNotice: (info: {
    parentBookId?: string;
    parentBookName?: string;
    parentFileUrl?: string;
    message?: string;
  }) => void;
  downloadBookFileOrGuideParent: (bookOrId: any, opts?: {
    parentBookId?: string;
    parentBookName?: string;
  }) => Promise<boolean>;
  virtualPrimaryActionHTML: (actionTarget: any, startTarget: any, seriesID: string, fallbackHTML: string, books?: any[], readBooksCount?: number) => string;
  virtualParseActionButtonHTML: (book: any, attrs: string, cls?: string) => string;
  tryRenderSingleVirtualPackSeries: (opts: any) => boolean;
  renderBookCardOrPackHTML: (book: any, opts: any, fallback: (b: any) => string) => string;
  renderBookRowOrPackHTML: (book: any, opts: any, fallback: (b: any) => string) => string;
  bindSeriesVirtualChapterControls: (root: any, opts: any) => void;
  // 50-account-collections-history-kobo.js
  loadSeriesCollectionsBar: (seriesID: string) => Promise<void>;
  loadBookReadListsBar: (bookID: string) => Promise<void>;
  openAddSeriesToCollectionModal: (seriesID: string, seriesTitle: string, onChanged?: any, opts?: any) => Promise<void>;
  openAddBookToReadListModal: (bookID: string, bookName: string, onChanged?: any, opts?: any) => Promise<void>;
  confirmRemoteTrafficForKoboIfNeeded: (opts?: any) => Promise<boolean>;
  renderCollections: () => Promise<void>;
  renderCollectionDetail: (collectionID: string, opts?: any) => Promise<void>;
  renderReadLists: () => Promise<void>;
  renderReadListDetail: (readListID: string, opts?: any) => Promise<any>;
  renderHistory: (opts?: any) => Promise<any>;
  renderKoboSend: () => Promise<void>;
  renderAccountPage: () => Promise<void>;
  // 52-page-favorites.js
  renderPageFavorites: () => Promise<void>;
  // 90-cover-loader-and-init.js
  mergePendingBookProgress: (rawBook: any) => any;
  pendingSeriesCardOverlay: (s: any) => any;
  mergePendingSeriesDetailTarget: (seriesID: string, books: any[], rawBooks: any[], startTarget: any, readBooksCount: number, booksTotal: number, hasMoreBooks: boolean) => any;
  syncPendingProgressBadgesInDom: () => void;
  clearPendingProgressForBook: (uid: string, bookId: string) => void;
  clearPendingProgressForBooks: (uid: string, bookIds: string[]) => void;
  clearPendingProgressForSeries: (uid: string, seriesId: string, bookIds?: string[]) => void;
  replayPendingProgressQueue: (opts?: any) => Promise<any>;
}

interface MAAdminNamespace {
  // 26-virtual-chapters.js (admin batch parse modal)
  openLibraryVirtualChaptersParseModal: (opts: {
    lib?: any;
    libID?: string;
    libName?: string;
    libByID?: Map<string, any> | null;
    onFinished?: (status: any) => void;
  }) => void;
  shelfContextParseVCItemHTML: (lib: any) => string;
  bindAdminLibraryParseVCButtons: (body: any, libByID: Map<string, any> | null) => void;
  // 30-admin-libraries-sources.js
  renderAdmin: () => Promise<void>;
  runAdminSubRender: (tab: string, body: any, fn: () => Promise<any>) => Promise<void>;
  paintAdminUpdateBanner: (st: any) => void;
  // 30b-admin-storage-modals.js
  openGDriveModal: (existing: any, onSaved?: any) => void;
  renderLibraryCryptSectionHTML: (prefix: string, existingLib?: any) => string;
  bindLibraryCryptSection: (prefix: string, existingLib?: any, onEnabledChange?: any) => any;
  openWebDAVModal: (existing: any, onSaved?: any) => void;
  createLibraryActionController: (opts?: any) => any;
  browse115Drawer: (cid: any, stack?: any) => Promise<void>;
  browseLocalDrawer: (dirPath: string) => Promise<void>;
  browseWebDAVDrawer: (accountID: string, remotePath: string) => Promise<void>;
  browseGDriveDrawer: (accountID: string, parentID: string, crumbs: any) => Promise<void>;
  // 30c-library-cover-reextract.js
  countEligibleCoverLibraries: (libs: any[]) => number;
  syncBatchCoverButton: (batchBtn: any, selectedLibs: any[], busy: boolean) => void;
  bindBatchCoverButton: (batchBtn: any, getSelectedLibs: () => any[], openBatchFn: (libs: any[]) => void) => void;
  openLibraryCoverModal: (opts: {
    lib: any;
    libID: string;
    providerOverride?: string;
    libByID?: Map<string, any>;
    navigateOnTaskStart?: boolean;
    onMutated?: (info: any) => void;
  }) => void;
  openBatchLibraryCoverModal: (opts: {
    libraries: any[];
    libByID?: Map<string, any>;
    navigateOnTaskStart?: boolean;
    onMutated?: (info: any) => void;
  }) => void;
  // 31-admin-remote-mounts.js
  renderRemoteAccountsCardHTML: (remoteAccounts: any) => string;
  bindRemoteAccountsCard: (body: any, remoteAccounts: any, refreshSources?: any) => void;
  renderCreateLibraryRemoteMountBoxHTML: (remoteAccounts: any) => string;
  syncCreateLibraryRemoteMountUI: (providerType: string, remoteAccounts: any, nlWatchCtl?: any) => void;
  applyCreateLibraryRemoteMountPayload: (providerType: string, payload: any) => boolean;
  // 40-admin-scrape-jobs-settings-users.js
  extNormalizeChain: (chain: any) => string[];
  extReadPhysLibDraft: (key: string, libs: any) => any;
  extRenderPhysLibChecks: (prefix: string, libs: any, selectedIds: any) => string;
  extBindPhysLibChecks: (root: any, prefix: string, key: string, libs: any, onChange?: any) => any;
  openLibraryChainModal: (lib: any, candidates: any, currentChain: any, onSaved?: any) => void;
  renderAdminBangumi: (body: any) => Promise<void>;
  jumpToSection: (el: any) => void;
  renderAdminJobs: (body: any) => Promise<void>;
  // 40b-admin-extmeta-bilingual.js
  isExtMetaGlobalLocale: () => boolean;
  isMangaBakaV2Schema: (srcOrSchema: any) => boolean;
  normalizeMangaBakaTitlePref: (raw: any) => 'en_official' | 'romaji' | 'native';
  renderExtMetaTitleModeOptionsHTML: (schema: any, selectedValue?: any) => string;
  renderExtMetaTitleModeFieldHTML: (prefix: string, schema: any, selectedValue?: any) => string;
  syncExtMetaAddSourceTitleMode: (opts: {
    isOfflineSQLite: boolean;
    schemaValue: string;
    activeTab: string;
    titleFieldEl: HTMLElement | null;
    titleSelEl: HTMLSelectElement | null;
    tagDictFieldEl: HTMLElement | null;
    galleryHintEl: HTMLElement | null;
  }) => void;
  localizeExtMetaRepo: (repo?: Record<string, any> | null) => { name: string; description: string };
  localizeExtMetaSource: (src?: Record<string, any> | null) => { name: string; description: string };
  renderExtMetaSourceOriginBadgesHTML: (src?: Record<string, any> | null) => string;
  resolveExtMetaMangaBakaState: (ov: any, extSources: any[], activeSyncBySource: Map<string, any>) => any;
  renderExtMetaHeadlinersHTML: (opts: {
    bangumiInnerHTML: string;
    archReady: boolean;
    archSubjectCount: number;
    archUpdating: boolean;
    mb: any;
    prevSecondaryKey: string;
    prevSecondaryOpen: boolean;
  }) => string;
  bindExtMetaMangaBakaCard: (body: any, mb: any, refreshFn?: () => any) => void;
  renderExtMetaMarketSectionsHTML: (opts: {
    repos: any[];
    visibleMarketSources: any[];
    sourceByID: Map<string, any>;
    activeSyncBySource: Map<string, any>;
    safeHttpURL: (raw: any) => string;
    sourceKindMeta: (k: any) => { label: string; cls: string };
    schemaFormatMeta: (s: any) => { label: string; cls: string; raw: string };
    walWarningHTML: (s: any) => string;
    autoUpdateLabel: (m: any) => string;
    tagDisplayModeLabel: (m: any) => string;
    galleryDictionaryStatus: (d: any, syncing: boolean) => string;
  }) => string;
  // 45-admin-settings-users.js
  isSelfUpdateBusyState: (stName: any) => boolean;
  openSelfUpdateConfirmModal: (st: any, onStarted?: any) => void;
  serverSupportsFeature: (serverInfo: any, featureName: string) => boolean;
  downloadAdminPprofSnapshot: (profile: string, triggerBtn?: any) => Promise<boolean>;
  renderAdminSettings: (body: any) => Promise<void>;
  renderAdminUsers: (body: any) => Promise<void>;
  // 45b-admin-cover-and-cache.js
  normalizeCoverSizePreset: (raw: any) => 'compact' | 'hd' | 'uhd';
  isCoverSizePresetLegacy: (settings?: Record<string, any> | null) => boolean;
  collectCoverSizePresetPayload: (selectElOrRaw: any) => 'compact' | 'hd' | 'uhd' | undefined;
  applyCoverSizePresetPayload: (payload: Record<string, any>, selectElOrRaw: any) => Record<string, any>;
  renderCoverSizePresetFieldHTML: (settings?: Record<string, any>) => string;
  renderAdminCacheStatsCardHTML: (cache?: Record<string, any>) => string;
  bindAdminCacheClearButtons: (body: any, refreshSettings?: () => Promise<any> | void) => void;
  normalizeExportCoverQuality: (raw: any) => 'derived' | 'original';
  renderLibraryExportCoverQualityHTML: (draft?: { coverMode?: string; coverQuality?: string }) => string;
  syncLibraryExportCoverQuality: (coverEl: any, qualityEl: any) => 'derived' | 'original';
}

interface MangaAlphaInternal {
  state: MAState;
  core: MACoreNamespace;
  i18n: MAI18nNamespace;
  shelf: MAShelfNamespace;
  admin: MAAdminNamespace;
  androidDownload?: MAAndroidDownloadNamespace;
}

interface WindowEventMap {
  'fk115-folder': CustomEvent<string>;
  'mangaalpha:reader-return': CustomEvent<Record<string, any>>;
}

interface Window {
  FK115AndroidBridge?: FK115AndroidBridge;
  MangaAlphaAndroid?: MangaAlphaAndroidBridge;
  __mangaalphaOnReaderReturn?: (detail?: Record<string, any>) => any;
  __MA_SET_LANG__?: (code: string) => string;
  __fk115SetUiLangFromNative?: (code: string) => string;
  __MA_INTERNAL__?: MangaAlphaInternal;
}
