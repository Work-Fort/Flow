// SPDX-License-Identifier: Apache-2.0
package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
)

func TestResolveLogOutput(t *testing.T) {
	for _, tc := range []struct {
		value    string
		isDaemon bool
		want     string
	}{
		{"auto", true, "stderr"},
		{"auto", false, "file"},
		{"", true, "stderr"},
		{"", false, "file"},
		{"stderr", false, "stderr"},
		{"file", true, "file"},
		{"both", true, "both"},
		{"both", false, "both"},
	} {
		got, err := resolveLogOutput(tc.value, tc.isDaemon)
		if err != nil || got != tc.want {
			t.Errorf("resolveLogOutput(%q, %v) = %q, %v; want %q", tc.value, tc.isDaemon, got, err, tc.want)
		}
	}
	for _, bad := range []string{"bogus", "STDERR", "stdout"} {
		if _, err := resolveLogOutput(bad, true); err == nil {
			t.Errorf("resolveLogOutput(%q) succeeded, want error", bad)
		}
	}
}

func TestOpenLogWriter(t *testing.T) {
	write := func(t *testing.T, output string) (stderr []byte, file []byte, fileExists bool) {
		t.Helper()
		dir := t.TempDir()
		var buf bytes.Buffer
		w, err := openLogWriter(output, dir, &buf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("line\n")); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, "debug.log"))
		return buf.Bytes(), b, err == nil
	}

	if s, _, exists := write(t, "stderr"); string(s) != "line\n" || exists {
		t.Errorf("stderr: stderr=%q, debug.log exists=%v", s, exists)
	}
	if s, f, _ := write(t, "file"); len(s) != 0 || string(f) != "line\n" {
		t.Errorf("file: stderr=%q, debug.log=%q", s, f)
	}
	if s, f, _ := write(t, "both"); string(s) != "line\n" || string(f) != "line\n" {
		t.Errorf("both: stderr=%q, debug.log=%q", s, f)
	}
}

func TestIsDaemonCmd(t *testing.T) {
	root := &cobra.Command{Use: "flow"}
	daemon := &cobra.Command{Use: "daemon"}
	other := &cobra.Command{Use: "items"}
	nested := &cobra.Command{Use: "daemon"}
	root.AddCommand(daemon, other)
	other.AddCommand(nested)
	if !isDaemonCmd(daemon) {
		t.Error("flow daemon not detected")
	}
	if isDaemonCmd(other) || isDaemonCmd(nested) || isDaemonCmd(root) {
		t.Error("non-daemon command detected as daemon")
	}
}
