//go:build windows

package fswatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

const (
	winNotifyFilter uint32 = windows.FILE_NOTIFY_CHANGE_FILE_NAME |
		windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_SIZE |
		windows.FILE_NOTIFY_CHANGE_LAST_WRITE

	winNotifyBufSize = 64 * 1024
)

type windowsWatcher struct {
	libraryID    string
	providerType string
	rootPath     string
	cb           WatcherCallbacks
	logger       *slog.Logger

	mu           sync.Mutex
	dirHandle    windows.Handle
	ioEvent      windows.Handle
	stopEvent    windows.Handle
	active       bool
	degraded     bool
	lastError    string
	lastOverflow time.Time

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	stop   sync.Once
}

// NewWatcher creates a zero-CGO Windows ReadDirectoryChanges watcher holding a single
// root directory handle (FILE_SHARE_READ|WRITE|DELETE, FILE_FLAG_OVERLAPPED). INVARIANT(§2.6)
func NewWatcher(libraryID, providerType, rootPath string, cb WatcherCallbacks, logger *slog.Logger) (Watcher, error) {
	if logger == nil {
		logger = slog.Default()
	}
	cleanRoot, err := filepath.Abs(strings.TrimSpace(rootPath))
	if err != nil {
		return nil, err
	}
	cleanRoot = filepath.Clean(cleanRoot)
	info, err := os.Stat(cleanRoot)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, localfs.ErrNotDirectory
	}
	return &windowsWatcher{
		libraryID:    libraryID,
		providerType: providerType,
		rootPath:     cleanRoot,
		cb:           cb,
		logger:       logger,
		dirHandle:    windows.InvalidHandle,
		ioEvent:      windows.InvalidHandle,
		stopEvent:    windows.InvalidHandle,
	}, nil
}

func (w *windowsWatcher) Start(parentCtx context.Context) error {
	pathPtr, err := windows.UTF16PtrFromString(w.rootPath)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(
		pathPtr,
		windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return fmt.Errorf("CreateFile directory watch handle: %w", err)
	}
	ioEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return fmt.Errorf("CreateEvent ioEvent: %w", err)
	}
	stopEvent, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(ioEvent)
		_ = windows.CloseHandle(handle)
		return fmt.Errorf("CreateEvent stopEvent: %w", err)
	}

	ctx, cancel := context.WithCancel(parentCtx)
	w.mu.Lock()
	w.dirHandle = handle
	w.ioEvent = ioEvent
	w.stopEvent = stopEvent
	w.ctx = ctx
	w.cancel = cancel
	w.active = true
	w.degraded = false
	w.lastError = ""
	w.mu.Unlock()

	w.wg.Add(2)
	go w.watchLoop()
	go func() {
		defer w.wg.Done()
		<-ctx.Done()
		w.mu.Lock()
		if w.stopEvent != windows.InvalidHandle && w.stopEvent != 0 {
			_ = windows.SetEvent(w.stopEvent)
		}
		if w.dirHandle != windows.InvalidHandle && w.dirHandle != 0 {
			_ = windows.CancelIoEx(w.dirHandle, nil)
		}
		w.mu.Unlock()
	}()
	return nil
}

func (w *windowsWatcher) Close() error {
	w.stop.Do(func() {
		w.mu.Lock()
		cancel := w.cancel
		w.active = false
		if w.stopEvent != windows.InvalidHandle && w.stopEvent != 0 {
			_ = windows.SetEvent(w.stopEvent)
		}
		if w.dirHandle != windows.InvalidHandle && w.dirHandle != 0 {
			_ = windows.CancelIoEx(w.dirHandle, nil)
		}
		w.mu.Unlock()

		if cancel != nil {
			cancel()
		}
		w.wg.Wait()
	})
	return nil
}

func (w *windowsWatcher) Stats() WatcherStats {
	w.mu.Lock()
	defer w.mu.Unlock()
	count := 0
	if w.active {
		count = 1
	}
	return WatcherStats{
		Active:     w.active,
		WatchCount: count,
		Degraded:   w.degraded,
		LastError:  w.lastError,
	}
}

func (w *windowsWatcher) cleanupHandles() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.active = false
	if w.dirHandle != windows.InvalidHandle && w.dirHandle != 0 {
		_ = windows.CancelIoEx(w.dirHandle, nil)
		_ = windows.CloseHandle(w.dirHandle)
		w.dirHandle = windows.InvalidHandle
	}
	if w.ioEvent != windows.InvalidHandle && w.ioEvent != 0 {
		_ = windows.CloseHandle(w.ioEvent)
		w.ioEvent = windows.InvalidHandle
	}
	if w.stopEvent != windows.InvalidHandle && w.stopEvent != 0 {
		_ = windows.CloseHandle(w.stopEvent)
		w.stopEvent = windows.InvalidHandle
	}
}

func (w *windowsWatcher) watchLoop() {
	defer w.wg.Done()
	defer func() {
		if w.cancel != nil {
			w.cancel()
		}
		w.cleanupHandles()
	}()

	buf := make([]byte, winNotifyBufSize)
	handles := []windows.Handle{w.stopEvent, w.ioEvent}

	for w.ctx.Err() == nil {
		if err := windows.ResetEvent(w.ioEvent); err != nil {
			w.recordFailure(err)
			return
		}
		var ov windows.Overlapped
		ov.HEvent = w.ioEvent

		err := windows.ReadDirectoryChanges(
			w.dirHandle,
			&buf[0],
			uint32(len(buf)),
			true, // watchSubTree
			winNotifyFilter,
			nil,
			&ov,
			0,
		)
		if err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
			if w.ctx.Err() != nil || errors.Is(err, windows.ERROR_OPERATION_ABORTED) {
				return
			}
			if errors.Is(err, windows.ERROR_NOTIFY_ENUM_DIR) {
				w.handleOverflow()
				continue
			}
			w.recordFailure(fmt.Errorf("ReadDirectoryChanges: %w", err))
			return
		}

		waitRes, waitErr := windows.WaitForMultipleObjects(handles, false, windows.INFINITE)
		if waitErr != nil {
			if w.ctx.Err() != nil {
				return
			}
			w.recordFailure(fmt.Errorf("WaitForMultipleObjects: %w", waitErr))
			return
		}
		if waitRes == windows.WAIT_OBJECT_0 || w.ctx.Err() != nil {
			// Stop requested: cancel any pending I/O and ensure kernel no longer touches buf/ov.
			_ = windows.CancelIoEx(w.dirHandle, &ov)
			var ignored uint32
			_ = windows.GetOverlappedResult(w.dirHandle, &ov, &ignored, true)
			return
		}

		var nBytes uint32
		resErr := windows.GetOverlappedResult(w.dirHandle, &ov, &nBytes, false)
		if resErr != nil {
			if w.ctx.Err() != nil || errors.Is(resErr, windows.ERROR_OPERATION_ABORTED) {
				return
			}
			if errors.Is(resErr, windows.ERROR_NOTIFY_ENUM_DIR) {
				w.handleOverflow()
				continue
			}
			w.recordFailure(fmt.Errorf("GetOverlappedResult: %w", resErr))
			return
		}
		if nBytes == 0 {
			w.handleOverflow()
			continue
		}
		w.processNotifyBuffer(buf[:nBytes])
	}
}

func (w *windowsWatcher) processNotifyBuffer(raw []byte) {
	const minSize = int(unsafe.Offsetof(windows.FileNotifyInformation{}.FileName))
	offset := 0
	for offset+minSize <= len(raw) {
		info := (*windows.FileNotifyInformation)(unsafe.Pointer(&raw[offset]))
		nameBytes := int(info.FileNameLength)
		if nameBytes < 0 || offset+minSize+nameBytes > len(raw) {
			break
		}
		u16Len := nameBytes / 2
		var relName string
		if u16Len > 0 {
			u16Slice := unsafe.Slice(&info.FileName, u16Len)
			relName = windows.UTF16ToString(u16Slice)
		}
		w.dispatchAction(info.Action, relName)

		if info.NextEntryOffset == 0 {
			break
		}
		next := offset + int(info.NextEntryOffset)
		if next <= offset || next > len(raw) {
			break
		}
		offset = next
	}
}

func (w *windowsWatcher) dispatchAction(action uint32, rawRel string) {
	rel := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rawRel), "\\", "/"), "/")
	if rel == "" || IsIgnoredPath(rel) {
		return
	}
	switch action {
	case windows.FILE_ACTION_ADDED:
		isDir := w.statIsDir(rel)
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      rel,
			Op:           OpCreate,
			IsDir:        isDir,
		})
	case windows.FILE_ACTION_MODIFIED:
		if w.statIsDir(rel) {
			return
		}
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      rel,
			Op:           OpModify,
			IsDir:        false,
		})
	case windows.FILE_ACTION_REMOVED:
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      rel,
			Op:           OpDelete,
			IsDir:        false,
			MaybeDir:     true,
		})
	case windows.FILE_ACTION_RENAMED_OLD_NAME:
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      rel,
			Op:           OpRename,
			IsDir:        false,
			MaybeDir:     true,
		})
	case windows.FILE_ACTION_RENAMED_NEW_NAME:
		isDir := w.statIsDir(rel)
		w.emitEvent(Event{
			LibraryID:    w.libraryID,
			ProviderType: w.providerType,
			RelPath:      rel,
			Op:           OpRename,
			IsDir:        isDir,
		})
	}
}

func (w *windowsWatcher) statIsDir(rel string) bool {
	full, err := localfs.ResolveSafePath(w.rootPath, rel)
	if err != nil {
		return false
	}
	info, err := os.Stat(full)
	return err == nil && info.IsDir()
}

func (w *windowsWatcher) handleOverflow() {
	now := time.Now()
	w.mu.Lock()
	if !w.lastOverflow.IsZero() && now.Sub(w.lastOverflow) < OverflowMinInterval {
		w.mu.Unlock()
		return
	}
	w.lastOverflow = now
	w.mu.Unlock()

	w.logger.Warn("Windows ReadDirectoryChanges buffer overflow (ERROR_NOTIFY_ENUM_DIR); scheduling root fallback refresh",
		"library_id", w.libraryID)
	diagnostics.Default().Record(diagnostics.Event{
		Level:         diagnostics.LevelWarn,
		Component:     "fswatch",
		Stage:         "watch_event",
		Action:        "overflow",
		Code:          "WIN_NOTIFY_OVERFLOW",
		CorrelationID: w.libraryID,
		Detail:        "Windows ReadDirectoryChanges buffer overflow; scheduled root fallback refresh",
	})
	if w.cb.OnOverflow != nil {
		w.cb.OnOverflow()
	}
}

func (w *windowsWatcher) recordFailure(err error) {
	if err == nil {
		return
	}
	w.mu.Lock()
	w.degraded = true
	w.active = false
	w.lastError = err.Error()
	w.mu.Unlock()
	w.logger.Warn("Windows filesystem watcher stopped with error", "library_id", w.libraryID, "error", err)
	if w.cb.OnError != nil {
		w.cb.OnError(err)
	}
}

func (w *windowsWatcher) emitEvent(ev Event) {
	if w.cb.OnEvent != nil {
		w.cb.OnEvent(ev)
	}
}
