package localfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	ErrPathOutsideRoot = errors.New("resolved path escapes library root")
	ErrNotDirectory    = errors.New("path is not a directory")
)

type Entry struct {
	RelPath    string
	Name       string
	Size       int64
	IsDir      bool
	ModifiedAt time.Time
	RealDirKey string
}

type BrowserFolder struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func CleanRoot(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("local root path is required")
	}
	if IsDocumentRoot(raw) {
		_, err := listDocuments(raw, ".")
		return raw, err
	}
	if documentBackend() != nil {
		return "", errors.New("choose an Android folder using the system picker")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", ErrNotDirectory
	}
	return abs, nil
}

func ResolveSafePath(rootPath, relSlash string) (string, error) {
	rootClean := filepath.Clean(rootPath)
	relSlash = strings.ReplaceAll(relSlash, "\\", "/")
	if relSlash == "" || relSlash == "." || relSlash == "/" {
		return rootClean, nil
	}
	cleanSlash := path.Clean("/" + relSlash)
	relOS := filepath.FromSlash(strings.TrimPrefix(cleanSlash, "/"))
	joined := filepath.Clean(filepath.Join(rootClean, relOS))
	relCheck, err := filepath.Rel(rootClean, joined)
	if err != nil {
		return "", err
	}
	if relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", ErrPathOutsideRoot
	}
	return joined, nil
}

func ListDirectory(rootPath, relDir string) ([]Entry, error) {
	if IsDocumentRoot(rootPath) {
		return listDocuments(rootPath, relDir)
	}
	targetDir, err := ResolveSafePath(rootPath, relDir)
	if err != nil {
		return nil, err
	}
	dirEntries, err := os.ReadDir(targetDir)
	if err != nil {
		return nil, err
	}
	baseRel := strings.Trim(strings.ReplaceAll(relDir, "\\", "/"), "/")
	if baseRel == "." {
		baseRel = ""
	}
	out := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if isIgnoredSystemName(name) {
			continue
		}
		fullPath := filepath.Join(targetDir, name)
		isRegularOrDir := de.IsDir() || de.Type().IsRegular()
		var info fs.FileInfo
		if isRegularOrDir {
			info, err = de.Info()
		} else {
			info, err = os.Stat(fullPath)
		}
		if err != nil {
			if isSkippableEntryStatError(err) {
				continue
			}
			return nil, fmt.Errorf("stat %s: %w", name, err)
		}
		childRel := name
		if baseRel != "" {
			childRel = baseRel + "/" + name
		}
		realKey := ""
		if info.IsDir() && !isRegularOrDir {
			if resolved, err := filepath.EvalSymlinks(fullPath); err == nil {
				realKey = resolved
			} else {
				realKey = fullPath
			}
		}
		out = append(out, Entry{
			RelPath:    childRel,
			Name:       name,
			Size:       info.Size(),
			IsDir:      info.IsDir(),
			ModifiedAt: info.ModTime().UTC(),
			RealDirKey: realKey,
		})
	}
	return out, nil
}

func BrowseDirectories(rawDir string) (current string, parent string, folders []BrowserFolder, err error) {
	if documentBackend() != nil {
		return "", "", nil, errors.New("use the Android system folder picker")
	}
	rawDir = strings.TrimSpace(rawDir)
	if rawDir == "" {
		if runtime.GOOS == "windows" {
			return "", "", listWindowsDrives(), nil
		}
		rawDir = "/"
	}
	clean, err := CleanRoot(rawDir)
	if err != nil {
		return "", "", nil, err
	}
	parentDir := filepath.Dir(clean)
	if parentDir == clean {
		if runtime.GOOS == "windows" {
			parentDir = ""
		} else {
			parentDir = ""
		}
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return "", "", nil, err
	}
	folders = make([]BrowserFolder, 0)
	for _, entry := range entries {
		name := entry.Name()
		if isIgnoredSystemName(name) {
			continue
		}
		isDir := entry.IsDir()
		if !isDir && !entry.Type().IsRegular() {
			if info, err := os.Stat(filepath.Join(clean, name)); err == nil && info.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			continue
		}
		folders = append(folders, BrowserFolder{
			Name: name,
			Path: filepath.Join(clean, name),
		})
	}
	slices.SortFunc(folders, func(a, b BrowserFolder) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return clean, parentDir, folders, nil
}

func listWindowsDrives() []BrowserFolder {
	var out []BrowserFolder
	for ch := 'A'; ch <= 'Z'; ch++ {
		drive := string(ch) + `:\`
		if info, err := os.Stat(drive); err == nil && info.IsDir() {
			out = append(out, BrowserFolder{Name: drive, Path: drive})
		}
	}
	return out
}

// IsIgnoredSystemName reports whether a directory or file entry name is a hidden
// dotfile or known OS/NAS system directory/artifact (@eaDir, #recycle, $RECYCLE.BIN,
// __MACOSX, etc.) that must be skipped during scanning and filesystem watching. INVARIANT(§2.6, §5.1)
func IsIgnoredSystemName(name string) bool {
	return isIgnoredSystemName(name)
}

func isSkippableEntryStatError(err error) bool {
	if errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, syscall.ELOOP) ||
		errors.Is(err, syscall.ENOTDIR) {
		return true
	}
	const winErrCantResolveFilename = syscall.Errno(1921)
	return runtime.GOOS == "windows" && errors.Is(err, winErrCantResolveFilename)
}

func isIgnoredSystemName(name string) bool {
	if name == "" || strings.HasPrefix(name, ".") {
		return true
	}
	switch strings.ToLower(name) {
	case "@eadir", "@recycle", "#recycle", "$recycle.bin", "system volume information", "__macosx", "thumbs.db", "ehthumbs.db", "desktop.ini":
		return true
	default:
		return false
	}
}
