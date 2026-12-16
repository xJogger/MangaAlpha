//go:build !windows

package main

import (
	"io"
	"os"
)

func defaultWatchAgentHeartbeatFile() string {
	return "/tmp/fk115-watch-agent.alive"
}

func attachWatchAgentConsole() (stdout, stderr io.Writer, hasConsole bool, cleanup func()) {
	return os.Stdout, os.Stderr, true, func() {}
}

func writeWatchAgentFallbackErrorLog(_ string) {}
