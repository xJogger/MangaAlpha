//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

func defaultWatchAgentHeartbeatFile() string {
	return filepath.Join(os.TempDir(), "fk115-watch-agent.alive")
}

// attachWatchAgentConsole attempts to attach to the parent console when running a
// -H=windowsgui binary from CMD/PowerShell. If stdout/stderr are already redirected
// (pipe/file), they are preserved directly.
func attachWatchAgentConsole() (stdout, stderr io.Writer, hasConsole bool, cleanup func()) {
	if _, err := os.Stdout.Stat(); err == nil {
		if _, err2 := os.Stderr.Stat(); err2 == nil {
			return os.Stdout, os.Stderr, true, func() {}
		}
	}
	ret, _, _ := procAttachConsole.Call(attachParentProcess)
	if ret != 0 {
		conOut, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0)
		if err == nil {
			return conOut, conOut, true, func() { _ = conOut.Close() }
		}
	}
	return io.Discard, io.Discard, false, func() {}
}

func writeWatchAgentFallbackErrorLog(msg string) {
	if msg == "" {
		return
	}
	path := "watch-agent-error.log"
	if exe, err := os.Executable(); err == nil && exe != "" {
		if dir := filepath.Dir(exe); dir != "" {
			candidate := filepath.Join(dir, "watch-agent-error.log")
			if f, oErr := os.OpenFile(candidate, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); oErr == nil {
				_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), msg)
				_ = f.Close()
				return
			}
		}
	}
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
		_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), msg)
		_ = f.Close()
	}
}
