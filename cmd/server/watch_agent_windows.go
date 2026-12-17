//go:build windows

package main

import (
	"io"
	"os"
	"path/filepath"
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
	exePath, _ := os.Executable()
	candidates := watchAgentFallbackErrorLogCandidates(os.Getenv("LOCALAPPDATA"), exePath)
	writeWatchAgentFallbackErrorLogToCandidates(msg, candidates)
}
