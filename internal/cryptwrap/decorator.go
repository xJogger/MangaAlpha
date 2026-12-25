// INVARIANT(§5.1)
package cryptwrap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"

	"github.com/rclone/rclone/backend/crypt"
	"github.com/rclone/rclone/fs"
	"golang.org/x/text/unicode/norm"
)

// EntryMeta holds scan-time decrypted path metadata computed strictly in memory
// with zero reads of the underlying archive or ciphertext bytes.
type EntryMeta struct {
	LogicalRelPath      string
	RawSize             int64
	PlainSize           int64
	NeedSizeCalibration bool
}

// Decorator wraps an upstream *crypt.Cipher for transparent read-only decryption
// across local, 115, WebDAV, Google Drive, and union-member libraries.
type Decorator struct {
	cfg    Config
	cipher *crypt.Cipher
}

// NewDecorator constructs a Decorator from a stored (obscured) Config.
func NewDecorator(cfg Config) (*Decorator, error) {
	cipher, err := buildCipher(cfg)
	if err != nil {
		return nil, err
	}
	mode, _ := NormalizeFilenameEncryption(cfg.FilenameEncryption)
	enc, _ := NormalizeFilenameEncoding(cfg.FilenameEncoding)
	cfg.FilenameEncryption = mode
	cfg.FilenameEncoding = enc
	cfg.EncryptedSuffix = NormalizeEncryptedSuffix(cfg.EncryptedSuffix)
	return &Decorator{
		cfg:    cfg,
		cipher: cipher,
	}, nil
}

// Config returns a sanitized copy of the decorator's configuration without passwords.
func (d *Decorator) Config() Config {
	if d == nil {
		return Config{}
	}
	out := d.cfg
	out.Password = ""
	out.Password2 = ""
	return out
}

// Cipher exposes the underlying *crypt.Cipher for test fixture encryption and helpers.
func (d *Decorator) Cipher() *crypt.Cipher {
	if d == nil {
		return nil
	}
	return d.cipher
}

// NormalizeLogicalPath converts raw slashes to forward slashes, trims leading/trailing
// slashes, and applies Unicode NFC normalization so macOS NFD filenames align with
// NFC scraping dictionaries and union matching without modifying NormalizeUnionSeriesPath.
func NormalizeLogicalPath(raw string) string {
	cleaned := strings.ReplaceAll(raw, "\\", "/")
	cleaned = strings.Trim(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		return ""
	}
	parts := strings.Split(cleaned, "/")
	kept := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		kept = append(kept, seg)
	}
	if len(kept) == 0 {
		return ""
	}
	return norm.NFC.String(strings.Join(kept, "/"))
}

// DecryptEntryMeta decrypts a physical relative path and calculates plaintext size
// solely from metadata without reading any file bytes.
//
// When isDir == false and rawSize <= RcloneCryptHeaderBytes (32 B), it never calls
// cipher.DecryptedSize (which would reject the file with ErrorEncryptedFileTooShort);
// instead it returns PlainSize=0 and NeedSizeCalibration=true so first read calibrates
// the real physical ciphertext size before decryption.
func (d *Decorator) DecryptEntryMeta(rawRelPath string, rawSize int64, isDir bool) (EntryMeta, error) {
	if d == nil || d.cipher == nil {
		return EntryMeta{}, ErrInvalidConfig
	}
	trimmed := sanitizeRawRelPath(rawRelPath)
	if trimmed == "" {
		if isDir {
			return EntryMeta{LogicalRelPath: ""}, nil
		}
		return EntryMeta{}, fmt.Errorf("%w: empty relative path", ErrNotEncrypted)
	}

	var (
		decrypted string
		err       error
	)
	if isDir {
		decrypted, err = d.cipher.DecryptDirName(trimmed)
	} else {
		decrypted, err = d.cipher.DecryptFileName(trimmed)
	}
	if err != nil {
		return EntryMeta{}, fmt.Errorf("%w: %v", ErrNotEncrypted, err)
	}
	logical, err := validateDecryptedRelPath(decrypted)
	if err != nil {
		return EntryMeta{}, err
	}

	meta := EntryMeta{
		LogicalRelPath: logical,
		RawSize:        rawSize,
	}
	if isDir {
		return meta, nil
	}
	if rawSize <= RcloneCryptHeaderBytes {
		meta.PlainSize = 0
		meta.NeedSizeCalibration = true
		return meta, nil
	}
	plainSize, err := d.cipher.DecryptedSize(rawSize)
	if err != nil {
		return EntryMeta{}, fmt.Errorf("cryptwrap: invalid ciphertext size %d: %w", rawSize, err)
	}
	meta.PlainSize = plainSize
	return meta, nil
}

// DecryptDirSegment decrypts a single directory name segment and normalizes to NFC.
func (d *Decorator) DecryptDirSegment(rawSegment string) (string, error) {
	meta, err := d.DecryptEntryMeta(rawSegment, 0, true)
	if err != nil {
		return "", err
	}
	return meta.LogicalRelPath, nil
}

// DecryptFileSegment decrypts a single filename (or relative path) and normalizes to NFC.
func (d *Decorator) DecryptFileSegment(rawName string) (string, error) {
	meta, err := d.DecryptEntryMeta(rawName, RcloneCryptHeaderBytes+BlockHeaderSize+1, false)
	if err != nil {
		return "", err
	}
	return meta.LogicalRelPath, nil
}

// EnsurePlainSize resolves the decrypted plaintext size for an encrypted book.
// If needCalibration is true or rawSize <= RcloneCryptHeaderBytes, calibrate is invoked
// first to fetch the real physical ciphertext length (> 32 B) from the storage backend.
func (d *Decorator) EnsurePlainSize(
	ctx context.Context,
	rawSize int64,
	needCalibration bool,
	calibrate func(context.Context) (int64, error),
) (plainSize int64, resolvedRawSize int64, calibrated bool, err error) {
	if d == nil || d.cipher == nil {
		return 0, 0, false, ErrInvalidConfig
	}
	if !needCalibration && rawSize > RcloneCryptHeaderBytes {
		plain, derr := d.cipher.DecryptedSize(rawSize)
		if derr != nil {
			return 0, rawSize, false, fmt.Errorf("cryptwrap: invalid ciphertext size %d: %w", rawSize, derr)
		}
		return plain, rawSize, false, nil
	}
	if calibrate == nil {
		return 0, rawSize, false, ErrEncryptedFileTooShort
	}
	realRaw, cerr := calibrate(ctx)
	if cerr != nil {
		return 0, rawSize, false, cerr
	}
	if realRaw <= RcloneCryptHeaderBytes {
		return 0, realRaw, false, fmt.Errorf("%w: calibrated raw size %d", ErrEncryptedFileTooShort, realRaw)
	}
	plain, derr := d.cipher.DecryptedSize(realRaw)
	if derr != nil {
		return 0, realRaw, false, fmt.Errorf("cryptwrap: invalid calibrated ciphertext size %d: %w", realRaw, derr)
	}
	return plain, realRaw, true, nil
}

// DecryptedReaderAt provides thread-safe random-access plaintext io.ReaderAt backed by
// an underlying ciphertext io.ReaderAt (such as a 1 MiB ciphertext Range disk cache).
// Decryption happens strictly in memory via crypt.Cipher.DecryptDataSeek; plaintext bytes
// are never written to the underlying cache.
type DecryptedReaderAt struct {
	ctx       context.Context
	cipher    *crypt.Cipher
	raw       io.ReaderAt
	rawSize   int64
	plainSize int64

	mu     sync.Mutex
	dec    crypt.ReadSeekCloser
	curPos int64
	closed bool
}

// NewDecryptedReaderAt wraps raw (which MUST serve ciphertext bytes up to rawSize) with
// in-memory Rclone Crypt streaming decryption.
func (d *Decorator) NewDecryptedReaderAt(ctx context.Context, raw io.ReaderAt, rawSize int64) (*DecryptedReaderAt, error) {
	if d == nil || d.cipher == nil {
		return nil, ErrInvalidConfig
	}
	if raw == nil {
		return nil, errors.New("cryptwrap: nil underlying reader")
	}
	if rawSize <= RcloneCryptHeaderBytes {
		return nil, fmt.Errorf("%w: raw size %d", ErrEncryptedFileTooShort, rawSize)
	}
	plainSize, err := d.cipher.DecryptedSize(rawSize)
	if err != nil {
		return nil, fmt.Errorf("cryptwrap: invalid ciphertext size %d: %w", rawSize, err)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &DecryptedReaderAt{
		ctx:       ctx,
		cipher:    d.cipher,
		raw:       raw,
		rawSize:   rawSize,
		plainSize: plainSize,
		curPos:    -1,
	}, nil
}

// Size returns the decrypted plaintext byte size.
func (r *DecryptedReaderAt) Size() int64 {
	if r == nil {
		return 0
	}
	return r.plainSize
}

// ReadAt reads len(p) decrypted plaintext bytes starting at plaintext offset off.
func (r *DecryptedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if off < 0 {
		return 0, errors.New("cryptwrap: negative read offset")
	}
	if off >= r.plainSize {
		return 0, io.EOF
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, io.ErrClosedPipe
	}

	want := len(p)
	hitEOF := false
	if remaining := r.plainSize - off; int64(want) > remaining {
		want = int(remaining)
		hitEOF = true
	}

	if err := r.positionLocked(off); err != nil {
		_ = r.resetLocked()
		return 0, err
	}

	total := 0
	for total < want {
		n, err := r.dec.Read(p[total:want])
		total += n
		if n > 0 {
			r.curPos += int64(n)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if total < want {
					return total, io.EOF
				}
				break
			}
			_ = r.resetLocked()
			return total, err
		}
		if n == 0 {
			_ = r.resetLocked()
			return total, io.ErrUnexpectedEOF
		}
	}
	if hitEOF {
		return total, io.EOF
	}
	return total, nil
}

// Close releases the underlying decrypter buffers back to rclone's cipher pool.
func (r *DecryptedReaderAt) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return r.resetLocked()
}

func (r *DecryptedReaderAt) positionLocked(off int64) error {
	if r.dec == nil {
		dec, err := r.cipher.DecryptDataSeek(r.ctx, r.openRawRange, off, -1)
		if err != nil {
			return err
		}
		r.dec = dec
		r.curPos = off
		return nil
	}
	if r.curPos == off {
		return nil
	}
	if _, err := r.dec.RangeSeek(r.ctx, off, io.SeekStart, -1); err != nil {
		// Re-initialize once on stream-level seek errors unless context is done.
		if r.ctx.Err() != nil {
			return err
		}
		_ = r.resetLocked()
		dec, reopenErr := r.cipher.DecryptDataSeek(r.ctx, r.openRawRange, off, -1)
		if reopenErr != nil {
			return reopenErr
		}
		r.dec = dec
		r.curPos = off
		return nil
	}
	r.curPos = off
	return nil
}

func (r *DecryptedReaderAt) resetLocked() error {
	r.curPos = -1
	if r.dec == nil {
		return nil
	}
	err := r.dec.Close()
	r.dec = nil
	return err
}

func (r *DecryptedReaderAt) openRawRange(_ context.Context, offset, limit int64) (io.ReadCloser, error) {
	if offset < 0 {
		return nil, errors.New("cryptwrap: negative ciphertext offset")
	}
	end := r.rawSize
	if limit >= 0 && offset+limit < end {
		end = offset + limit
	}
	if offset > end {
		offset = end
	}
	return &readerAtRangeSeeker{
		raw:     r.raw,
		rawSize: r.rawSize,
		off:     offset,
		end:     end,
	}, nil
}

// readerAtRangeSeeker implements both io.ReadCloser and fs.RangeSeeker over a ciphertext
// io.ReaderAt so crypt.decrypter.RangeSeek repositions in-place without reopening.
type readerAtRangeSeeker struct {
	raw     io.ReaderAt
	rawSize int64
	off     int64
	end     int64
}

var _ fs.RangeSeeker = (*readerAtRangeSeeker)(nil)

func (s *readerAtRangeSeeker) Read(p []byte) (int, error) {
	if s.off >= s.end {
		return 0, io.EOF
	}
	if rem := s.end - s.off; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := s.raw.ReadAt(p, s.off)
	s.off += int64(n)
	return n, err
}

func (s *readerAtRangeSeeker) RangeSeek(_ context.Context, offset int64, whence int, length int64) (int64, error) {
	var base int64
	switch whence {
	case io.SeekStart:
		base = offset
	case io.SeekCurrent:
		base = s.off + offset
	case io.SeekEnd:
		base = s.rawSize + offset
	default:
		return 0, errors.New("cryptwrap: invalid seek whence")
	}
	if base < 0 {
		return 0, errors.New("cryptwrap: negative seek offset")
	}
	end := s.rawSize
	if length >= 0 && base+length < end {
		end = base + length
	}
	if base > end {
		base = end
	}
	s.off = base
	s.end = end
	return s.off, nil
}

func (s *readerAtRangeSeeker) Close() error {
	return nil
}

func sanitizeRawRelPath(raw string) string {
	s := strings.ReplaceAll(raw, "\\", "/")
	s = strings.Trim(s, "/")
	if s == "" || s == "." {
		return ""
	}
	parts := strings.Split(s, "/")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		out = append(out, seg)
	}
	return strings.Join(out, "/")
}

func validateDecryptedRelPath(decrypted string) (string, error) {
	if strings.ContainsRune(decrypted, 0) {
		return "", fmt.Errorf("%w: NUL byte in decrypted path", ErrNotEncrypted)
	}
	normalized := NormalizeLogicalPath(decrypted)
	if normalized == "" {
		return "", fmt.Errorf("%w: empty decrypted path", ErrNotEncrypted)
	}
	for _, seg := range strings.Split(normalized, "/") {
		if seg == ".." || seg == "." || seg == "" {
			return "", fmt.Errorf("%w: unsafe path segment %q", ErrNotEncrypted, seg)
		}
	}
	if cleaned := path.Clean(normalized); cleaned == "." || strings.HasPrefix(cleaned, "..") {
		return "", fmt.Errorf("%w: traversal path %q", ErrNotEncrypted, cleaned)
	}
	return normalized, nil
}
