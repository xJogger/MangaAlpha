package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"runtime"
	"sync"
	"syscall"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

type archiveDiagnosticError struct {
	message string
	code    string
}

func (e archiveDiagnosticError) Error() string          { return e.message }
func (e archiveDiagnosticError) DiagnosticCode() string { return e.code }

// remoteIOError wraps an underlying remote/HTTP/Range I/O error so archive
// parsers preserve transport error semantics instead of misclassifying network
// failures as ErrInvalidZIP/ErrInvalidRAR/ErrInvalidEPUB or ErrArchivePasswordInvalid.
// INVARIANT(§5.3)
type remoteIOError struct {
	err error
}

func (e remoteIOError) Error() string { return e.err.Error() }
func (e remoteIOError) Unwrap() error { return e.err }

// cryptDecryptionError wraps storage-layer Rclone Crypt decryption/MAC errors
// so archive parsers never misclassify ciphertext authentication failures as
// ZIP/RAR archive corruption or an archive password prompt.
type cryptDecryptionError struct {
	err error
}

func (e cryptDecryptionError) Error() string { return e.err.Error() }
func (e cryptDecryptionError) Unwrap() error { return e.err }

func isCryptDecryptionError(err error) bool {
	if err == nil {
		return false
	}
	var cErr cryptDecryptionError
	return errors.As(err, &cErr)
}

func wrapRemoteIOError(err error) error {
	if err == nil {
		return nil
	}
	var existing remoteIOError
	if errors.As(err, &existing) {
		return err
	}
	return remoteIOError{err: err}
}

func isTransportOrContextError(err error) bool {
	if err == nil {
		return false
	}
	if isCryptDecryptionError(err) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrRangeNotSupported) ||
		errors.Is(err, gdrive.ErrRangeNotSupported) ||
		errors.Is(err, webdav.ErrRangeNotSupported) ||
		errors.Is(err, webdav.ErrAuthFailed) ||
		errors.Is(err, webdav.ErrNotFound) ||
		errors.Is(err, io.ErrShortWrite) ||
		errors.Is(err, syscall.ENOSPC) ||
		errors.Is(err, syscall.EDQUOT) ||
		(runtime.GOOS == "windows" && (errors.Is(err, syscall.Errno(112)) || errors.Is(err, syscall.Errno(39)))) ||
		errors.Is(err, syscall.EROFS) ||
		errors.Is(err, syscall.EIO) ||
		errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		database.IsBusyError(err) ||
		database.IsDiskFullError(err) {
		return true
	}
	var remoteErr remoteIOError
	if errors.As(err, &remoteErr) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

// trackingReaderAt captures the first transport/context ReadAt error so parsers
// (such as archive/zip) that discard underlying ReadAt errors and return a generic
// format error still preserve the real transport/cancel error.
type trackingReaderAt struct {
	base    io.ReaderAt
	mu      sync.Mutex
	lastErr error
}

func (t *trackingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n, err := t.base.ReadAt(p, off)
	if err != nil && !errors.Is(err, io.EOF) && isTransportOrContextError(err) {
		t.mu.Lock()
		if t.lastErr == nil {
			t.lastErr = err
		}
		t.mu.Unlock()
	}
	return n, err
}

func (t *trackingReaderAt) transportErr() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastErr
}

var (
	ErrRangeNotSupported        = errors.New("the 115 download URL does not support HTTP Range")
	ErrUnsupportedArchive       = errors.New("unsupported comic archive format")
	ErrInvalidPDF               = archiveDiagnosticError{"cannot parse PDF", "PDF_ERROR"}
	ErrEncryptedPDF             = archiveDiagnosticError{"此 PDF 已设打开密码，暂不支持读取", "ENCRYPTED_ARCHIVE"}
	ErrInvalidEPUB              = archiveDiagnosticError{"EPUB 文件结构损坏或缺少必要目录信息", "INVALID_EPUB"}
	ErrEPUBDRMUnsupported       = archiveDiagnosticError{"此 EPUB 受 DRM 加密保护，暂不支持在线阅读", "EPUB_DRM_UNSUPPORTED"}
	ErrEPUBReflowUnsupported    = archiveDiagnosticError{"此 EPUB 为文字重排书籍，暂不支持漫画分页阅读，请下载原文件或使用 Kobo/OPDS 阅读", "EPUB_REFLOW_UNSUPPORTED"}
	ErrInvalidZIP               = errors.New("cannot parse ZIP/CBZ central directory")
	ErrPageTooLarge             = errors.New("the page exceeds the configured maximum page size")
	ErrUnsupportedZIP           = errors.New("the ZIP contains an unsupported image entry")
	ErrInvalidRAR               = errors.New("cannot parse RAR/CBR archive")
	ErrSolidRAR                 = errors.New("solid RAR/CBR archives are not supported")
	ErrEncryptedRAR             = errors.New("encrypted RAR/CBR archives require a password")
	ErrArchivePasswordRequired  = errors.New("this archive is encrypted; please enter the password to unlock it")
	ErrArchivePasswordInvalid   = errors.New("incorrect archive password")
	ErrMultiVolumeRAR           = errors.New("multi-volume RAR/CBR archives are not supported")
	ErrUnsupportedRAR           = errors.New("the RAR/CBR archive uses an unsupported feature")
	ErrLocalReplicaUnavailable  = errors.New("no enabled local physical replica available for this book")
	ErrUnsupportedProvider      = errors.New("unsupported library storage provider")
	ErrVirtualUnlockUnsupported = errors.New("upstream password proxy unlock is not supported for this library")
	ErrVirtualRemoteBook        = archiveDiagnosticError{"虚拟远端挂载单册不包含物理归档文件流", "VIRTUAL_BOOK_NO_ARCHIVE_FILE"}
)

// ErrArchivePasswordBindingInvalid signals a remembered ZIP password that failed cold validation.
var ErrArchivePasswordBindingInvalid = fmt.Errorf("remembered password failed verification: %w", ErrArchivePasswordInvalid)
