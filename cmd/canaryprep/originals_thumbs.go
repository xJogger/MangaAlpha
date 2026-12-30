// Dual-layer thumbnail probe helpers preferring thumbnails/originals/{series,books}/
// with seamless fallback to pre-v4.12 flat directories (thumbnails/series/, book-thumbnails/).
// INVARIANT(§2.9)

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	seriesOrigThumbsRelDir = "thumbnails/originals/series"
	bookOrigThumbsRelDir   = "thumbnails/originals/books"
)

func thumbSubdirsForKind(kind string) []string {
	if kind == "series" {
		return []string{
			filepath.FromSlash(seriesOrigThumbsRelDir),
			filepath.FromSlash("originals/series"),
			filepath.FromSlash(seriesThumbsRelDir),
			"series",
			"thumbnails",
			"",
		}
	}
	return []string{
		filepath.FromSlash(bookOrigThumbsRelDir),
		filepath.FromSlash("originals/books"),
		filepath.FromSlash(bookThumbsRelDir),
		filepath.FromSlash("thumbnails/book-thumbnails"),
		filepath.FromSlash("thumbnails/books"),
		"thumbnails",
		"",
	}
}

func destRelDirForMatchedThumb(kind, srcPath string) string {
	slashed := filepath.ToSlash(filepath.Clean(srcPath))
	if kind == "series" {
		if strings.Contains(slashed, "/originals/series/") {
			return seriesOrigThumbsRelDir
		}
		return seriesThumbsRelDir
	}
	if strings.Contains(slashed, "/originals/books/") {
		return bookOrigThumbsRelDir
	}
	return bookThumbsRelDir
}

func copySampledThumbPreferOriginals(
	srcDataDir, dstDataDir, origRelDir, legacyRelDir, base string,
	maxBytes int64,
) (relPath string, copiedBytes int64, copiedHash string, skipReason string, err error) {
	origSrc := filepath.Join(srcDataDir, filepath.FromSlash(origRelDir), base)
	if _, lErr := os.Lstat(origSrc); lErr == nil {
		origDst := filepath.Join(dstDataDir, filepath.FromSlash(origRelDir), base)
		n, hashHex, reason, cErr := copyRegularFileBounded(origSrc, origDst, maxBytes)
		if cErr == nil {
			return origRelDir + "/" + base, n, hashHex, "", nil
		}
		// Fall through to legacy flat dir only if original was missing; otherwise surface skip reason.
		if !errors.Is(cErr, os.ErrNotExist) {
			return "", 0, "", reason, cErr
		}
	}
	legacySrc := filepath.Join(srcDataDir, filepath.FromSlash(legacyRelDir), base)
	legacyDst := filepath.Join(dstDataDir, filepath.FromSlash(legacyRelDir), base)
	n, hashHex, reason, cErr := copyRegularFileBounded(legacySrc, legacyDst, maxBytes)
	if cErr != nil {
		return "", 0, "", reason, cErr
	}
	return legacyRelDir + "/" + base, n, hashHex, "", nil
}

func locateThumbPreferOriginals(dataDir, origRelDir, legacyRelDir, base string) (relPath string, info os.FileInfo, ok bool) {
	for _, relDir := range []string{origRelDir, legacyRelDir} {
		diskPath := filepath.Join(dataDir, filepath.FromSlash(relDir), base)
		fi, err := statRegularFile(diskPath)
		if err == nil && fi.Size() > 0 {
			return relDir + "/" + base, fi, true
		}
	}
	return "", nil, false
}
