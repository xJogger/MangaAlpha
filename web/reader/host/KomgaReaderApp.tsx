/*
 * Copyright (C) Contributors to the Suwayomi project
 * Copyright (C) fake-komga-115 contributors
 *
 * This Source Code Form is subject to the terms of the Mozilla Public
 * License, v. 2.0. If a copy of the MPL was not distributed with this
 * file, You can obtain one at https://mozilla.org/MPL/2.0/.
 */

// INVARIANT(§6.6)

import CssBaseline from '@mui/material/CssBaseline';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import IconButton from '@mui/material/IconButton';
import InputAdornment from '@mui/material/InputAdornment';
import Stack from '@mui/material/Stack';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';
import ArrowBackIcon from '@mui/icons-material/ArrowBack';
import VisibilityIcon from '@mui/icons-material/Visibility';
import VisibilityOffIcon from '@mui/icons-material/VisibilityOff';
import type { PropsWithChildren } from 'react';
import React, { useEffect, useRef, useState } from 'react';
import { Route, Routes, useLocation, useMatch, useNavigate, useParams, useSearchParams } from 'react-router-dom';
import { AwaitableComponent } from 'awaitable-component';
import { loadable } from 'react-lazily/loadable';
import { AppRoutes } from '@/base/AppRoute.constants.ts';
import { AppContext } from '@/base/contexts/AppContext.tsx';
import { ErrorBoundary } from '@/base/components/feedback/ErrorBoundary.tsx';
import { LoadingPlaceholder } from '@/base/components/feedback/LoadingPlaceholder.tsx';
import { OffsetComponentWithContainer } from '@/base/components/OffsetComponent.tsx';
import { ReactRouter } from '@/lib/react-router/ReactRouter.ts';
import { requestManager } from '@/lib/requests/RequestManager.ts';
import { useNavBarContext } from '@/features/navigation-bar/NavbarContext.tsx';
import { KomgaHostBridge, type ArchivePasswordPromptRequest } from '@/host/KomgaHostBridge.ts';
import type { KomgaAPIError } from '@/host/ReaderPageUrlPolicy.ts';
import { rt as translateReaderHost, translateReaderApiError } from '@/host/ReaderHostI18n.ts';
import { useReaderHostI18n } from '@/host/useReaderHostI18n.ts';

const RtText = ({ children }: { children: string }) => {
    const { rt } = useReaderHostI18n();
    return <>{rt(children)}</>;
};

const blackLoadingFallback = {
    fallback: (
        <Box sx={{ height: '100vh', width: '100vw', display: 'grid', placeItems: 'center', bgcolor: '#000' }}>
            <LoadingPlaceholder />
        </Box>
    ),
};

const loadReader = () => import('@/features/reader/screens/Reader.tsx');
const { Reader } = loadable(loadReader, blackLoadingFallback);

let readerEntry: { key: string; ready: ReturnType<typeof KomgaHostBridge.prepareEntry> } | undefined;

function safeDecodeRouteSegment(segment: string): string {
    try {
        return decodeURIComponent(segment);
    } catch {
        return segment;
    }
}

function buildCleanReaderSearch(params: URLSearchParams): string {
    const next = new URLSearchParams(params);
    next.delete('page');
    if (next.has('incognito')) {
        next.set('incognito', '1');
    }
    const qs = next.toString();
    return qs ? `?${qs}` : '';
}

function prepareReaderEntry(seriesId: string, bookId: string, params: URLSearchParams) {
    const page = params.get('page');
    const parsedPage = page && /^\d+$/.test(page) ? Number(page) : undefined;
    const pageNumber = parsedPage !== undefined && Number.isSafeInteger(parsedPage) && parsedPage >= 1
        ? parsedPage : undefined;
    const incognito = params.has('incognito');
    const key = JSON.stringify([seriesId, bookId, pageNumber, incognito]);
    if (readerEntry?.key !== key) {
        void loadReader().catch(() => {});
        const ready = KomgaHostBridge.prepareEntry(seriesId, bookId, pageNumber, incognito);
        void ready.catch(() => {
            if (readerEntry?.key === key) {
                readerEntry = undefined;
            }
        });
        readerEntry = { key, ready };
    }
    return readerEntry.ready;
}

export function preloadReaderEntry() {
    const match = window.location.pathname.match(/^\/reader\/series\/([^/]+)\/book\/([^/]+)(?:\/|$)/);
    if (match) {
        prepareReaderEntry(
            safeDecodeRouteSegment(match[1]),
            safeDecodeRouteSegment(match[2]),
            new URLSearchParams(window.location.search),
        );
    }
}
const { GlobalReaderSettings } = loadable(
    () => import('@/features/reader/settings/screens/GlobalReaderSettings.tsx'),
    { fallback: <LoadingPlaceholder /> },
);

const ReactRouterSetter = () => {
    const navigate = useNavigate();
    useEffect(() => {
        ReactRouter.setNavigateFn(navigate);
    }, [navigate]);
    return null;
};

const InitializeGuard = ({ children }: PropsWithChildren) => {
    const [ready, setReady] = useState(false);
    const isSettingsPage = useMatch(AppRoutes.settings.children.reader.path) !== null;

    useEffect(() => {
        Promise.allSettled([
            requestManager.getGlobalMeta().response,
            requestManager.getServerSettings().response,
        ]).finally(() => setReady(true));
    }, []);

    if (!ready) {
        return (
            <Box sx={{
                minHeight: '100dvh',
                width: '100%',
                display: 'grid',
                placeItems: 'center',
                bgcolor: isSettingsPage ? 'background.default' : '#000',
                color: 'text.primary',
            }}>
                <LoadingPlaceholder />
            </Box>
        );
    }
    return children;
};

const ReaderOverlayHost = () => {
    const { override } = useNavBarContext();
    if (!override.status) return null;
    return override.value;
};

const GlobalReaderSettingsPage = () => {
    const { rt } = useReaderHostI18n();
    const { state } = useLocation();
    const navigate = useNavigate();
    const [searchParams] = useSearchParams();
    const fromReader = state?.fromReader === true;
    const fromAccount = searchParams.get('from') === 'account';

    return (
        <Box component="main" sx={{ minHeight: '100dvh', width: '100%', minWidth: 0, bgcolor: 'background.default', color: 'text.primary' }}>
            <Box sx={{ maxWidth: 900, mx: 'auto' }}>
                <OffsetComponentWithContainer
                    sx={{ zIndex: 3, bgcolor: 'background.paper', color: 'text.primary', borderBottom: 1, borderColor: 'divider' }}
                    component={
                        <Stack component="header" direction="row" sx={{ flexWrap: 'wrap', gap: 1, alignItems: 'center', px: 1, py: 0.5 }}>
                            {fromReader ? (
                                <Button color="inherit" startIcon={<ArrowBackIcon />} onClick={() => navigate(-1)}>
                                    {rt('返回阅读')}
                                </Button>
                            ) : (
                                <Button color="inherit" href={fromAccount ? '/account' : '/'} startIcon={<ArrowBackIcon />} onClick={(e) => {
                                    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
                                    e.preventDefault();
                                    KomgaHostBridge.exitFromStandaloneSettings(fromAccount ? '/account' : '/');
                                }}>
                                    <RtText>{fromAccount ? '返回账号设置' : '返回书架'}</RtText>
                                </Button>
                            )}
                            <Typography component="h1" variant="h6">
                                {rt('全局阅读器设置')}
                            </Typography>
                        </Stack>
                    }
                >
                    <GlobalReaderSettings />
                </OffsetComponentWithContainer>
            </Box>
        </Box>
    );
};

// Primary W1 reader route gate: mounts <Reader /> directly under /series/:seriesId/book/:bookId
// without redirecting through transient numeric /manga/:id/chapter/:order paths.
const KomgaSeriesBookReader: React.FC = () => {
    const { rt } = useReaderHostI18n();
    const { seriesId = '', bookId = '' } = useParams<{ seriesId: string; bookId: string }>();
    const [searchParams] = useSearchParams();
    const location = useLocation();
    const navigate = useNavigate();
    const [errText, setErrText] = useState<string | null>(null);
    const [, setReadyRevision] = useState(0);

    const hasPageParam = searchParams.has('page');
    const cleanSearch = buildCleanReaderSearch(searchParams);
    // Validate canonical identity strictly by seriesId/bookId aliases so a chapterSourceOrder
    // update can never redirect one valid bookId onto another book.
    const canonicalRoute = seriesId && bookId ? KomgaHostBridge.resolveCanonicalRoute(seriesId, bookId) : null;
    const canonicalSeriesId = canonicalRoute?.seriesId ?? '';
    const canonicalBookId = canonicalRoute?.bookId ?? '';
    const isCanonicalReady = Boolean(
        canonicalSeriesId &&
        canonicalBookId &&
        canonicalSeriesId === seriesId &&
        canonicalBookId === bookId &&
        !hasPageParam &&
        location.search === cleanSearch,
    );

    useEffect(() => {
        if (isCanonicalReady) {
            setErrText(null);
            return undefined;
        }
        if (canonicalSeriesId && canonicalBookId && !hasPageParam) {
            setErrText(null);
            navigate(
                {
                    pathname: `/series/${encodeURIComponent(canonicalSeriesId)}/book/${encodeURIComponent(canonicalBookId)}`,
                    search: cleanSearch,
                    hash: location.hash,
                },
                { replace: true, state: location.state },
            );
            return undefined;
        }
        let cancelled = false;
        setErrText(null);
        prepareReaderEntry(seriesId, bookId, searchParams)
            .then(({ canonicalSeriesId: nextSeriesId, canonicalBookId: nextBookId }) => {
                if (cancelled) return;
                if (nextSeriesId !== seriesId || nextBookId !== bookId || location.search !== cleanSearch) {
                    navigate(
                        {
                            pathname: `/series/${encodeURIComponent(nextSeriesId)}/book/${encodeURIComponent(nextBookId)}`,
                            search: cleanSearch,
                            hash: location.hash,
                        },
                        { replace: true, state: location.state },
                    );
                    return;
                }
                setReadyRevision((n) => n + 1);
            })
            .catch((e) => {
                if (!cancelled) {
                    const apiErr = e instanceof Error ? (e as KomgaAPIError) : null;
                    setErrText(
                        apiErr
                            ? translateReaderApiError(apiErr.code, apiErr.message, apiErr.status)
                            : translateReaderApiError(undefined, String(e)),
                    );
                }
            });
        return () => {
            cancelled = true;
        };
    }, [isCanonicalReady, canonicalSeriesId, canonicalBookId, hasPageParam, seriesId, bookId, searchParams, cleanSearch, location.search, location.hash, location.state, navigate]);

    if (errText) {
        return (
            <Stack
                spacing={2}
                sx={{
                    height: '100vh',
                    width: '100vw',
                    alignItems: 'center',
                    justifyContent: 'center',
                    bgcolor: '#0b0d12',
                    color: '#fff',
                    p: 3,
                }}
            >
                <Typography variant="h6">{rt('无法打开阅读器')}</Typography>
                <Typography variant="body2" sx={{ color: 'rgba(255,255,255,0.7)' }}>
                    {rt(errText)}
                </Typography>
                <Button variant="contained" onClick={() => void KomgaHostBridge.exitToPrevious(seriesId || undefined)}>
                    {rt('返回书架')}
                </Button>
            </Stack>
        );
    }

    if (!isCanonicalReady) {
        return (
            <Box sx={{ height: '100vh', width: '100vw', display: 'grid', placeItems: 'center', bgcolor: '#000' }}>
                <LoadingPlaceholder />
            </Box>
        );
    }

    return <Reader />;
};

// Degraded fallback for legacy /manga/:mangaId/chapter/:chapterSourceOrder bookmarks:
// transparently replace to canonical /series/.../book/... when present in current tab memory,
// otherwise show a clear Chinese prompt instead of blanking or opening the wrong manga.
const LegacyMangaChapterRedirect: React.FC = () => {
    const { rt } = useReaderHostI18n();
    const { mangaId = '', chapterSourceOrder = '' } = useParams<{ mangaId: string; chapterSourceOrder: string }>();
    const location = useLocation();
    const navigate = useNavigate();

    const parsedMangaId = /^\d+$/.test(mangaId) ? Number(mangaId) : Number.NaN;
    const parsedOrder = /^\d+$/.test(chapterSourceOrder) ? Number(chapterSourceOrder) : Number.NaN;
    const resolved =
        Number.isSafeInteger(parsedMangaId) && Number.isSafeInteger(parsedOrder)
            ? KomgaHostBridge.resolveBookRoute(parsedMangaId, parsedOrder)
            : null;

    useEffect(() => {
        if (!resolved) return;
        navigate(
            {
                pathname: `/series/${encodeURIComponent(resolved.seriesId)}/book/${encodeURIComponent(resolved.bookId)}`,
                search: location.search,
                hash: location.hash,
            },
            { replace: true, state: location.state },
        );
    }, [resolved, location.search, location.hash, location.state, navigate]);

    if (resolved) {
        return (
            <Box sx={{ height: '100vh', width: '100vw', display: 'grid', placeItems: 'center', bgcolor: '#000' }}>
                <LoadingPlaceholder />
            </Box>
        );
    }

    return (
        <Stack
            data-legacy-reader-route-card="true"
            spacing={2}
            sx={{
                height: '100vh',
                width: '100vw',
                alignItems: 'center',
                justifyContent: 'center',
                bgcolor: '#0b0d12',
                color: '#fff',
                p: 3,
                textAlign: 'center',
            }}
        >
            <Typography variant="h6">{rt('旧版阅读链接已失效')}</Typography>
            <Typography variant="body2" sx={{ color: 'rgba(255,255,255,0.72)', maxWidth: 420, lineHeight: 1.6 }}>
                {rt('该地址使用旧版临时编号，刷新或在新标签页中直接打开无法定位对应漫画卷。请返回书架重新进入。')}
            </Typography>
            <Button variant="contained" onClick={() => void KomgaHostBridge.exitToPrevious()}>
                {rt('返回书架')}
            </Button>
        </Stack>
    );
};

const ExitToSeriesPage: React.FC = () => {
    const { id } = useParams<{ id: string }>();
    useEffect(() => {
        const mangaId = Number(id);
        const seriesId = !Number.isNaN(mangaId) ? KomgaHostBridge.getSeriesIdForManga(mangaId) : undefined;
        void KomgaHostBridge.exitToSeries(seriesId);
    }, [id]);
    return null;
};

const ExitToHome: React.FC = () => {
    useEffect(() => {
        void KomgaHostBridge.exitToPrevious();
    }, []);
    return null;
};

const ArchivePasswordPromptHost: React.FC = () => {
    const { rt } = useReaderHostI18n();
    const [req, setReq] = useState<ArchivePasswordPromptRequest | null>(null);
    const [password, setPassword] = useState('');
    const [showPassword, setShowPassword] = useState(false);
    const [submitting, setSubmitting] = useState(false);
    const [errorText, setErrorText] = useState('');
    const resolverRef = useRef<((unlocked: boolean) => void) | null>(null);

    useEffect(() => {
        KomgaHostBridge.setPasswordPromptHandler(
            (promptReq) =>
                new Promise<boolean>((resolve) => {
                    resolverRef.current = resolve;
                    setPassword('');
                    setShowPassword(false);
                    setSubmitting(false);
                    setErrorText(promptReq.invalid ? translateReaderHost('之前保存的密码未能解压此文件，请重新输入密码。') : '');
                    setReq(promptReq);
                }),
        );
        return () => {
            KomgaHostBridge.setPasswordPromptHandler(null);
        };
    }, []);

    const handleCancel = () => {
        if (submitting) return;
        const resolve = resolverRef.current;
        const currentReq = req;
        resolverRef.current = null;
        setReq(null);
        resolve?.(false);
        void KomgaHostBridge.exitToPrevious(currentReq?.seriesId);
    };

    const handleSubmit = async (e: React.FormEvent) => {
        e.preventDefault();
        if (!req || submitting) return;
        if (!password) {
            setErrorText(rt('请输入解压密码'));
            return;
        }
        setSubmitting(true);
        setErrorText('');
        try {
            await KomgaHostBridge.unlockBookArchive(req.bookId, password);
            const resolve = resolverRef.current;
            resolverRef.current = null;
            setReq(null);
            resolve?.(true);
        } catch (err) {
            const apiErr = err instanceof Error ? (err as KomgaAPIError) : null;
            setErrorText(
                apiErr && (apiErr.code || apiErr.message)
                    ? translateReaderApiError(apiErr.code, apiErr.message, apiErr.status)
                    : rt('解压密码验证失败，请重试'),
            );
        } finally {
            setSubmitting(false);
        }
    };

    return (
        <Dialog
            open={Boolean(req)}
            onClose={handleCancel}
            fullWidth
            maxWidth="xs"
            slotProps={{
                paper: {
                    sx: {
                        bgcolor: '#14171f',
                        color: '#f8fafc',
                        border: '1px solid rgba(255,255,255,0.12)',
                        borderRadius: 2.5,
                    },
                },
            }}
        >
            <form onSubmit={handleSubmit}>
                <DialogTitle sx={{ pb: 1, fontSize: '1.05rem', fontWeight: 600 }}>
                    {rt('压缩包已加密，请输入解压密码')}
                </DialogTitle>
                <DialogContent sx={{ pt: '6px !important' }}>
                    {req && (
                        <Typography variant="body2" sx={{ color: 'rgba(226,232,240,0.8)', mb: 1.5, overflowWrap: 'break-word' }}>
                            {req.seriesTitle ? `${req.seriesTitle} · ` : ''}
                            {req.bookName}
                        </Typography>
                    )}
                    <TextField
                        autoFocus
                        fullWidth
                        size="small"
                        type={showPassword ? 'text' : 'password'}
                        label={rt('解压密码')}
                        placeholder={rt('输入此压缩包的解压密码')}
                        value={password}
                        onChange={(e) => setPassword(e.target.value)}
                        disabled={submitting}
                        error={Boolean(errorText)}
                        helperText={
                            errorText
                                ? rt(errorText)
                                : rt('验证通过后将自动记住并与该漫画绑定，同文件夹其它加密文件会自动尝试复用。')
                        }
                        slotProps={{
                            input: {
                                endAdornment: (
                                    <InputAdornment position="end">
                                        <IconButton
                                            size="small"
                                            edge="end"
                                            aria-label={showPassword ? rt('隐藏密码') : rt('显示密码')}
                                            onClick={() => setShowPassword((v) => !v)}
                                            sx={{ color: 'rgba(226,232,240,0.75)' }}
                                        >
                                            {showPassword ? <VisibilityOffIcon fontSize="small" /> : <VisibilityIcon fontSize="small" />}
                                        </IconButton>
                                    </InputAdornment>
                                ),
                            },
                        }}
                    />
                </DialogContent>
                <DialogActions sx={{ px: 3, pb: 2 }}>
                    <Button onClick={handleCancel} disabled={submitting} color="inherit">
                        {rt('返回书架')}
                    </Button>
                    <Button type="submit" variant="contained" disabled={submitting}>
                        {submitting ? rt('正在验证…') : rt('解锁并记住')}
                    </Button>
                </DialogActions>
            </form>
        </Dialog>
    );
};

export const App: React.FC = () => (
    <AppContext>
        <AwaitableComponent.Root />
        <ArchivePasswordPromptHost />
        <ReactRouterSetter />
        <CssBaseline enableColorScheme />
        <InitializeGuard>
            <Box sx={{ display: 'flex' }}>
                <Box sx={{ flexShrink: 0, position: 'relative', height: '100dvh' }}>
                    <ReaderOverlayHost />
                </Box>
                <ErrorBoundary>
                    <Routes>
                        <Route path={AppRoutes.settings.children.reader.path} element={<GlobalReaderSettingsPage />} />
                        <Route path="/series/:seriesId/book/:bookId/*" element={<KomgaSeriesBookReader />} />
                        <Route path="/manga/:mangaId/chapter/:chapterSourceOrder/*" element={<LegacyMangaChapterRedirect />} />
                        <Route path="/manga/:id/*" element={<ExitToSeriesPage />} />
                        <Route path="*" element={<ExitToHome />} />
                    </Routes>
                </ErrorBoundary>
            </Box>
        </InitializeGuard>
    </AppContext>
);
