// Asynchronous per-library virtual chapters batch parser with single-library
// mutual exclusion, remote-storage low-concurrency pacing, source-level <= 10 Hz progress
// throttling (guaranteeing first and completion frames), and clean App shutdown lifecycle.
// INVARIANT(§5.17)

package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
	"github.com/xJogger/fake-komga-115/internal/providercap"
)

const (
	vcBatchProgressMinInterval = 100 * time.Millisecond // <= 10 Hz source-level throttle
	vcBatchLocalConcurrency    = 2
	vcBatchRemotePaceDefault   = 100 * time.Millisecond
)

type vcLibraryJob struct {
	cancel context.CancelFunc
	status httpserver.VirtualChaptersBatchStatus
}

// VirtualChaptersBatchManager runs explicit admin-triggered per-library batch parsing of
// archive directory headers to populate book_virtual_chapters without blocking startup or HTTP.
type VirtualChaptersBatchManager struct {
	store           *database.Store
	archive         *archive.Service
	logger          *slog.Logger
	onProgress      func(httpserver.VirtualChaptersBatchStatus)
	remotePaceDelay time.Duration
	throttleEvery   time.Duration

	mu     sync.Mutex
	closed bool
	jobs   map[string]*vcLibraryJob
	wg     sync.WaitGroup
}

func newVirtualChaptersBatchManagerForServer(
	store *database.Store,
	arch *archive.Service,
	logger *slog.Logger,
	srvRef *atomic.Pointer[httpserver.Server],
) *VirtualChaptersBatchManager {
	return newVirtualChaptersBatchManager(store, arch, logger, func(status httpserver.VirtualChaptersBatchStatus) {
		if srv := srvRef.Load(); srv != nil {
			srv.NotifyVirtualChaptersProgress(status)
		}
	})
}

func newVirtualChaptersBatchManager(
	store *database.Store,
	arch *archive.Service,
	logger *slog.Logger,
	onProgress func(httpserver.VirtualChaptersBatchStatus),
) *VirtualChaptersBatchManager {
	if logger == nil {
		logger = slog.Default()
	}
	return &VirtualChaptersBatchManager{
		store:           store,
		archive:         arch,
		logger:          logger,
		onProgress:      onProgress,
		remotePaceDelay: vcBatchRemotePaceDefault,
		throttleEvery:   vcBatchProgressMinInterval,
		jobs:            make(map[string]*vcLibraryJob),
	}
}

func newVirtualChaptersBatchJobContext() (context.Context, context.CancelFunc) {
	return context.WithCancel(netlimit.WithLowPriority(context.Background()))
}

// StartLibraryParse launches an exclusive background batch parse job for libraryID.
func (m *VirtualChaptersBatchManager) StartLibraryParse(
	ctx context.Context,
	libraryID string,
	force bool,
) (httpserver.VirtualChaptersBatchStatus, error) {
	if m == nil || m.store == nil || m.archive == nil {
		return httpserver.VirtualChaptersBatchStatus{}, errors.New("virtual chapters batch manager unavailable")
	}
	lib, err := m.store.LibraryBasic(ctx, libraryID)
	if err != nil {
		return httpserver.VirtualChaptersBatchStatus{}, err
	}
	if !lib.Enabled || lib.UnionParentID != "" || lib.IsRemoteMount() {
		return httpserver.VirtualChaptersBatchStatus{}, errors.New("library is not eligible for batch virtual chapter parsing")
	}
	isRemote, err := m.libraryIsRemote(ctx, lib)
	if err != nil {
		return httpserver.VirtualChaptersBatchStatus{}, err
	}
	candidates, err := m.store.ListLibraryVirtualChapterCandidates(ctx, libraryID, force)
	if err != nil {
		return httpserver.VirtualChaptersBatchStatus{}, err
	}

	startedStr := time.Now().UTC().Format(time.RFC3339)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return httpserver.VirtualChaptersBatchStatus{}, errors.New("virtual chapters batch manager is shutting down")
	}
	if existing := m.jobs[libraryID]; existing != nil && existing.status.Running {
		snap := copyBatchStatus(existing.status)
		m.mu.Unlock()
		return snap, httpserver.ErrVirtualChaptersBatchRunning
	}
	jobCtx, cancel := newVirtualChaptersBatchJobContext()
	initial := httpserver.VirtualChaptersBatchStatus{
		Running:   true,
		LibraryID: libraryID,
		Total:     len(candidates),
		StartedAt: &startedStr,
	}
	job := &vcLibraryJob{cancel: cancel, status: initial}
	m.jobs[libraryID] = job
	m.wg.Add(1)
	m.mu.Unlock()

	m.emitProgress(copyBatchStatus(initial))
	go func() {
		defer m.wg.Done()
		defer cancel()
		m.runLibraryParseJob(jobCtx, job, libraryID, candidates, isRemote)
	}()
	return copyBatchStatus(initial), nil
}

// LibraryParseStatus returns a snapshot of the active or most recent parse job for libraryID.
func (m *VirtualChaptersBatchManager) LibraryParseStatus(libraryID string) httpserver.VirtualChaptersBatchStatus {
	if m == nil {
		return httpserver.VirtualChaptersBatchStatus{LibraryID: libraryID}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if job := m.jobs[libraryID]; job != nil {
		return copyBatchStatus(job.status)
	}
	return httpserver.VirtualChaptersBatchStatus{LibraryID: libraryID}
}

// CancelLibrary cancels an active batch parse job for libraryID (called on DELETE or hide/delete library).
func (m *VirtualChaptersBatchManager) CancelLibrary(libraryID string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	job := m.jobs[libraryID]
	var cancel context.CancelFunc
	if job != nil && job.status.Running {
		cancel = job.cancel
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel()
		return true
	}
	return false
}

// Stop cancels all active batch jobs without blocking on worker exit.
func (m *VirtualChaptersBatchManager) Stop() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.closed = true
	cancels := make([]context.CancelFunc, 0, len(m.jobs))
	for _, job := range m.jobs {
		if job != nil && job.status.Running && job.cancel != nil {
			cancels = append(cancels, job.cancel)
		}
	}
	m.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// Close stops all active jobs and waits for all worker goroutines to exit cleanly.
func (m *VirtualChaptersBatchManager) Close() {
	if m == nil {
		return
	}
	m.Stop()
	m.wg.Wait()
}

func (m *VirtualChaptersBatchManager) libraryIsRemote(ctx context.Context, lib database.Library) (bool, error) {
	caps := lib.Caps()
	if !caps.IsUnion {
		return !caps.SupportsLocalDirectFD, nil
	}
	layers, err := m.store.UnionLibraryLayerProviders(ctx, lib.ID)
	if err != nil {
		return true, err
	}
	for _, layer := range layers {
		if !layer.Enabled {
			continue
		}
		if providercap.Spec(layer.ProviderType).RequiresRemoteTrafficPromptForKobo {
			return true, nil
		}
	}
	return false, nil
}

func (m *VirtualChaptersBatchManager) runLibraryParseJob(
	ctx context.Context,
	job *vcLibraryJob,
	libraryID string,
	candidates []database.Book,
	isRemote bool,
) {
	aborted := false
	if lib, err := m.store.LibraryBasic(ctx, libraryID); err != nil || !lib.Enabled || lib.UnionParentID != "" || lib.IsRemoteMount() {
		aborted = true
	}
	if !aborted {
		m.runLibraryParseWorkers(ctx, job, candidates, isRemote)
	}

	finishedStr := time.Now().UTC().Format(time.RFC3339)
	m.mu.Lock()
	job.status.Running = false
	job.status.CurrentBookName = ""
	job.status.FinishedAt = &finishedStr
	job.status.Canceled = aborted || ctx.Err() != nil
	finalSnap := copyBatchStatus(job.status)
	m.mu.Unlock()

	// Unconditionally emit the final completion/cancellation frame (never dropped by throttle).
	m.emitProgress(finalSnap)
	m.logger.Info("virtual chapters batch parse finished",
		"library_id", libraryID, "total", finalSnap.Total, "done", finalSnap.Done,
		"parsed_packs", finalSnap.ParsedPacks, "single_books", finalSnap.SingleBooks,
		"failed", finalSnap.Failed, "canceled", finalSnap.Canceled)
}

func (m *VirtualChaptersBatchManager) runLibraryParseWorkers(
	ctx context.Context,
	job *vcLibraryJob,
	candidates []database.Book,
	isRemote bool,
) {
	workers := vcBatchLocalConcurrency
	if isRemote || len(candidates) <= 1 {
		workers = 1
	}
	bookCh := make(chan database.Book)
	var emitMu sync.Mutex
	lastEmit := time.Now()
	emitThrottled := func(snap httpserver.VirtualChaptersBatchStatus) {
		emitMu.Lock()
		defer emitMu.Unlock()
		if time.Since(lastEmit) < m.throttleEvery {
			return
		}
		lastEmit = time.Now()
		m.emitProgress(snap)
	}

	var workerWG sync.WaitGroup
	for range workers {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			for book := range bookCh {
				if ctx.Err() != nil {
					return
				}
				m.processOneCandidate(ctx, job, book, isRemote, emitThrottled)
			}
		}()
	}

FeedLoop:
	for _, book := range candidates {
		select {
		case <-ctx.Done():
			break FeedLoop
		case bookCh <- book:
		}
	}
	close(bookCh)
	workerWG.Wait()
}

func (m *VirtualChaptersBatchManager) processOneCandidate(
	ctx context.Context,
	job *vcLibraryJob,
	book database.Book,
	isRemote bool,
	emitThrottled func(httpserver.VirtualChaptersBatchStatus),
) {
	m.mu.Lock()
	job.status.CurrentBookName = book.Name
	m.mu.Unlock()

	var (
		parsedPack bool
		failed     bool
		errCode    string
	)
	if !archive.CanHaveVirtualChapters(book) {
		if _, err := m.store.ReplaceBookVirtualChapters(ctx, book, database.VirtualChaptersStateSingle, nil); err != nil && ctx.Err() == nil {
			failed = true
			errCode = diagnostics.ClassifyError(err)
		}
	} else {
		analysis, err := m.archive.InspectVirtualChapters(ctx, book)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failed = true
			errCode = diagnostics.ClassifyError(err)
		} else if _, err := m.store.ReplaceBookVirtualChapters(ctx, book, analysis.State, analysis.ToDatabaseInputs()); err != nil {
			if ctx.Err() != nil {
				return
			}
			failed = true
			errCode = diagnostics.ClassifyError(err)
		} else {
			parsedPack = analysis.State == database.VirtualChaptersStateParsed
		}
	}

	m.mu.Lock()
	job.status.Done++
	switch {
	case failed:
		job.status.Failed++
		job.status.LastError = errCode
	case parsedPack:
		job.status.ParsedPacks++
	default:
		job.status.SingleBooks++
	}
	snap := copyBatchStatus(job.status)
	m.mu.Unlock()

	emitThrottled(snap)
	if isRemote && m.remotePaceDelay > 0 {
		timer := time.NewTimer(m.remotePaceDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (m *VirtualChaptersBatchManager) emitProgress(status httpserver.VirtualChaptersBatchStatus) {
	if m.onProgress != nil {
		m.onProgress(status)
	}
}

func copyBatchStatus(in httpserver.VirtualChaptersBatchStatus) httpserver.VirtualChaptersBatchStatus {
	out := in
	if in.StartedAt != nil {
		s := *in.StartedAt
		out.StartedAt = &s
	}
	if in.FinishedAt != nil {
		s := *in.FinishedAt
		out.FinishedAt = &s
	}
	return out
}
