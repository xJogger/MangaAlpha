// Google Drive lazy ListR scanning and transparent Rclone Crypt metadata decoration
// (zero file-byte reads during scan; rawSize <= 32 defers size calculation to first read).
// INVARIANT(§5.1)

package scanner

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cryptwrap"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
	"github.com/xJogger/fake-komga-115/internal/localfs"
)

func hasIgnoredSystemPathSegment(relPath string) bool {
	cleaned := strings.Trim(strings.ReplaceAll(strings.TrimSpace(relPath), "\\", "/"), "/")
	if cleaned == "" || cleaned == "." {
		return false
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if localfs.IsIgnoredSystemName(seg) {
			return true
		}
	}
	return false
}

type scannedBookFile struct {
	ID                  string
	ParentID            string
	Name                string
	Size                int64
	RawSize             int64
	NeedSizeCalibration bool
	ResourceKey         string
	PickCode            string
	SHA1                string
	CreatedAt           time.Time
	ModifiedAt          time.Time
}

func (m *Manager) loadLibraryCryptDecorator(ctx context.Context, lib database.Library) (*cryptwrap.Decorator, error) {
	if !lib.CryptEnabled {
		return nil, nil
	}
	sec, err := m.store.LibraryCryptSecret(ctx, lib.ID)
	if err != nil {
		return nil, fmt.Errorf("load library crypt config: %w", err)
	}
	if !sec.Enabled {
		return nil, nil
	}
	dec, err := cryptwrap.NewDecorator(cryptwrap.Config{
		Enabled:                 sec.Enabled,
		Password:                sec.Password,
		Password2:               sec.Password2,
		FilenameEncryption:      sec.FilenameEncryption,
		DirectoryNameEncryption: sec.DirectoryNameEncryption,
		FilenameEncoding:        sec.FilenameEncoding,
		EncryptedSuffix:         sec.EncryptedSuffix,
	})
	if err != nil {
		return nil, fmt.Errorf("initialize crypt decorator: %w", err)
	}
	return dec, nil
}

// ParseGDriveLibraryRoot separates a Google Drive library's root into (rootFolderID, rootPath).
// Libraries chosen via folder browser encode RootCID as "gdrive:<accountID>:id:<folderID>";
// path-based libraries encode "gdrive:<accountID>:/Path".
func ParseGDriveLibraryRoot(lib database.Library) (rootFolderID, rootPath string) {
	prefix := "gdrive:" + strings.TrimSpace(lib.GDriveAccountID) + ":"
	tail := strings.TrimPrefix(strings.TrimSpace(lib.RootCID), prefix)
	if strings.HasPrefix(tail, "id:") {
		fid := strings.TrimSpace(strings.TrimPrefix(tail, "id:"))
		if fid != "" && fid != "root" {
			return fid, ""
		}
		return "", ""
	}
	if tail != "" && tail != strings.TrimSpace(lib.RootCID) && !strings.HasPrefix(tail, "/") && tail != "root" {
		return tail, ""
	}
	rp := strings.Trim(strings.ReplaceAll(strings.TrimSpace(lib.RootPath), "\\", "/"), "/")
	return "", rp
}

func (m *Manager) scanGDrive(ctx context.Context, item job, dec *cryptwrap.Decorator) (counters, error) {
	if m.gdrive == nil {
		m.gdrive = gdrive.NewManager(m.store)
	}
	rootFolderID, rootPath := ParseGDriveLibraryRoot(item.library)
	rootName := path.Base(strings.Trim(strings.ReplaceAll(item.library.RootPath, "\\", "/"), "/"))
	if rootName == "" || rootName == "/" || rootName == "." {
		rootName = item.library.Name
	}
	batchTime := item.effectiveBatchTime()

	dirMeta := map[string]queueDir{
		".": {
			CID:          ".",
			Name:         rootName,
			RelativePath: rootName,
			ModifiedAt:   batchTime,
		},
	}
	dirFiles := make(map[string][]scannedBookFile)
	var (
		totalEntries int
		counts       counters
	)

	err := m.gdrive.ListRecursive(ctx, item.library.GDriveAccountID, rootPath, rootFolderID, func(entry gdrive.Entry) error {
		totalEntries++
		rawRel := strings.Trim(strings.ReplaceAll(entry.RawRelPath, "\\", "/"), "/")
		nfcRel := strings.Trim(strings.ReplaceAll(entry.RelPath, "\\", "/"), "/")
		if rawRel == "" {
			rawRel = nfcRel
		}
		if rawRel == "" {
			return nil
		}
		if nfcRel == "" {
			nfcRel = rawRel
		}
		rawParent := path.Dir(rawRel)
		if rawParent == "" {
			rawParent = "."
		}

		if entry.IsDir {
			counts.directories++
			logicalRel := nfcRel
			if dec != nil {
				meta, derr := dec.DecryptEntryMeta(rawRel, 0, true)
				if derr != nil {
					return nil
				}
				logicalRel = meta.LogicalRelPath
			}
			if hasIgnoredSystemPathSegment(logicalRel) {
				return nil
			}
			dirName := path.Base(logicalRel)
			dirMeta[rawRel] = queueDir{
				CID:          rawRel,
				Name:         dirName,
				RelativePath: path.Join(rootName, logicalRel),
				ModifiedAt:   entry.ModTime,
			}
			return nil
		}

		counts.files++
		logicalRel := nfcRel
		plainSize := entry.RawSize
		needCal := false
		if dec != nil {
			meta, derr := dec.DecryptEntryMeta(rawRel, entry.RawSize, false)
			if derr != nil {
				return nil
			}
			logicalRel = meta.LogicalRelPath
			plainSize = meta.PlainSize
			needCal = meta.NeedSizeCalibration
		}
		if hasIgnoredSystemPathSegment(logicalRel) {
			return nil
		}
		logicalName := path.Base(logicalRel)
		if !isComic(logicalName) {
			return nil
		}

		if _, ok := dirMeta[rawParent]; !ok {
			logicalDir := path.Dir(logicalRel)
			if logicalDir == "." || logicalDir == "" {
				dirMeta[rawParent] = queueDir{
					CID:          rawParent,
					Name:         rootName,
					RelativePath: rootName,
					ModifiedAt:   entry.ModTime,
				}
			} else {
				dirMeta[rawParent] = queueDir{
					CID:          rawParent,
					Name:         path.Base(logicalDir),
					RelativePath: path.Join(rootName, logicalDir),
					ModifiedAt:   entry.ModTime,
				}
			}
		}

		dirFiles[rawParent] = append(dirFiles[rawParent], scannedBookFile{
			ID:                  entry.FileID,
			ParentID:            rawParent,
			Name:                logicalName,
			Size:                plainSize,
			RawSize:             entry.RawSize,
			NeedSizeCalibration: needCal,
			ResourceKey:         entry.ResourceKey,
			CreatedAt:           entry.ModTime,
			ModifiedAt:          entry.ModTime,
		})
		return nil
	})
	if err != nil {
		return counts, fmt.Errorf("list Google Drive: %w", err)
	}

	// Refuse scan commit on an empty Google Drive root when books already exist to prevent
	// auth/API outages or misconfigured folders from wiping catalog history.
	if totalEntries == 0 {
		var existingBooks int64
		if err := m.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, item.library.ID).Scan(&existingBooks); err != nil {
			return counts, err
		}
		if existingBooks > 0 {
			return counts, fmt.Errorf("Google Drive library root appears empty (0 entries) while %d books exist in database; refusing to wipe catalog (check Google Drive account auth or root folder)", existingBooks)
		}
	}

	if counts.directories == 0 {
		counts.directories = 1
	}

	dirKeys := make([]string, 0, len(dirFiles))
	for k := range dirFiles {
		dirKeys = append(dirKeys, k)
	}
	slices.Sort(dirKeys)
	for _, k := range dirKeys {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		if err := m.persistDirComics(ctx, item, dirMeta[k], dirFiles[k], &counts); err != nil {
			return counts, err
		}
	}
	return counts, nil
}
