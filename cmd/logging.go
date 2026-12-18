// SPDX-License-Identifier: Apache-2.0
package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Log output destinations accepted by --log-output.
const (
	logOutputAuto   = "auto"
	logOutputStderr = "stderr"
	logOutputFile   = "file"
	logOutputBoth   = "both"
)

// resolveLogOutput validates a --log-output value and resolves "auto":
// the long-running daemon logs to stderr (so container runtimes collect
// it), every other subcommand logs to the debug.log file so CLI output
// stays clean.
func resolveLogOutput(value string, isDaemon bool) (string, error) {
	switch value {
	case logOutputAuto, "":
		if isDaemon {
			return logOutputStderr, nil
		}
		return logOutputFile, nil
	case logOutputStderr, logOutputFile, logOutputBoth:
		return value, nil
	default:
		return "", fmt.Errorf("invalid --log-output %q: want auto, stderr, file or both", value)
	}
}

// openLogWriter returns the writer for a resolved log output. The
// debug.log file under stateDir is opened only for "file" and "both".
// The file is intentionally never closed: the process runs until it
// exits, at which point the OS reclaims the fd.
func openLogWriter(output, stateDir string, stderr io.Writer) (io.Writer, error) {
	if output == logOutputStderr {
		return stderr, nil
	}
	logPath := filepath.Join(stateDir, "debug.log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return nil, fmt.Errorf("open log file: %w", err)
	}
	if output == logOutputBoth {
		return io.MultiWriter(stderr, f), nil
	}
	return f, nil
}
