//go:build !linux && !windows

package fswatch

import "log/slog"

// NewWatcher returns ErrWatchUnsupportedPlatform on platforms without native zero-CGO watching
// (such as macOS, where FSEvents requires CGO and kqueue would exhaust file descriptors).
func NewWatcher(_, _, _ string, _ WatcherCallbacks, _ *slog.Logger) (Watcher, error) {
	return nil, ErrWatchUnsupportedPlatform
}
