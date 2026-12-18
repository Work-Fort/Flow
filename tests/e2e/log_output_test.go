// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func flowBinary() string {
	if b := os.Getenv("FLOW_BINARY"); b != "" {
		return b
	}
	return "../../build/flow"
}

// jsonLogLevels parses every non-empty line of b as a structured JSON log
// entry and returns the levels seen. Lines that are not JSON log entries
// fail the test.
func jsonLogLevels(t *testing.T, b []byte) map[string]int {
	t.Helper()
	levels := map[string]int{}
	for _, line := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var entry struct {
			Level string `json:"level"`
			Msg   string `json:"msg"`
			Time  string `json:"time"`
		}
		if err := json.Unmarshal(line, &entry); err != nil || entry.Level == "" || entry.Time == "" {
			t.Errorf("not a structured JSON log line: %s", line)
			continue
		}
		levels[entry.Level]++
	}
	return levels
}

func debugLogPath(state string) string { return filepath.Join(state, "flow", "debug.log") }

// TestLogOutput_DaemonDefaultsToStderr checks that `flow daemon` writes its
// structured logs to stderr by default and does not create debug.log, while
// stdout still carries the listener lines.
func TestLogOutput_DaemonDefaultsToStderr(t *testing.T) {
	state := t.TempDir()
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("XDG_STATE_HOME="+state))
	logs, stdout := env.Daemon.Logs(), env.Daemon.Stdout()
	env.Cleanup(t)

	if levels := jsonLogLevels(t, logs); levels["info"] == 0 {
		t.Errorf("no info logs on stderr (levels %v):\n%s", levels, logs)
	}
	if !strings.Contains(string(stdout), "listening") {
		t.Errorf("stdout lacks the listener line:\n%s", stdout)
	}
	if _, err := os.Stat(debugLogPath(state)); !os.IsNotExist(err) {
		t.Errorf("debug.log was created (stat err %v)", err)
	}
}

// TestLogOutput_DaemonHonorsLogLevel checks that stderr logs respect --log-level.
func TestLogOutput_DaemonHonorsLogLevel(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--log-level=warn"))
	logs := env.Daemon.Logs()
	env.Cleanup(t)

	levels := jsonLogLevels(t, logs)
	if levels["info"] != 0 || levels["debug"] != 0 {
		t.Errorf("--log-level=warn still logged info/debug (levels %v):\n%s", levels, logs)
	}
}

// TestLogOutput_DaemonFile checks that --log-output=file keeps structured
// logs out of stderr and in debug.log.
func TestLogOutput_DaemonFile(t *testing.T) {
	state := t.TempDir()
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+state),
		harness.WithEnvExtraArgs("--log-output=file"))
	logs := env.Daemon.Logs()
	env.Cleanup(t)

	if bytes.Contains(logs, []byte(`"level"`)) {
		t.Errorf("structured logs on stderr with --log-output=file:\n%s", logs)
	}
	file, err := os.ReadFile(debugLogPath(state))
	if err != nil {
		t.Fatal(err)
	}
	if levels := jsonLogLevels(t, file); levels["info"] == 0 {
		t.Errorf("no info logs in debug.log (levels %v)", levels)
	}
}

// TestLogOutput_DaemonBoth checks that --log-output=both (via FLOW_LOG_OUTPUT)
// writes the same structured logs to stderr and debug.log.
func TestLogOutput_DaemonBoth(t *testing.T) {
	state := t.TempDir()
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("XDG_STATE_HOME="+state, "FLOW_LOG_OUTPUT=both"))
	logs := env.Daemon.Logs()
	env.Cleanup(t)

	file, err := os.ReadFile(debugLogPath(state))
	if err != nil {
		t.Fatal(err)
	}
	if levels := jsonLogLevels(t, logs); levels["info"] == 0 {
		t.Errorf("no info logs on stderr (levels %v):\n%s", levels, logs)
	}
	if levels := jsonLogLevels(t, file); levels["info"] == 0 {
		t.Errorf("no info logs in debug.log (levels %v)", levels)
	}
	if !bytes.Contains(file, []byte(`"msg":"lease renewer started"`)) || !bytes.Contains(logs, []byte(`"msg":"lease renewer started"`)) {
		t.Error("an entry is missing from stderr or debug.log")
	}
}

// TestLogOutput_InvalidValueFails checks that an unknown --log-output is refused.
func TestLogOutput_InvalidValueFails(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(flowBinary(), "daemon", "--log-output=bogus", "--port=0")
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("daemon --log-output=bogus succeeded: %s", out)
	}
	if !strings.Contains(string(out), `invalid --log-output "bogus"`) {
		t.Errorf("unexpected output: %s", out)
	}
	if strings.Contains(string(out), "listening") {
		t.Errorf("a listener was opened: %s", out)
	}
}

// TestLogOutput_CLIDefaultsToFile checks that non-daemon subcommands keep
// structured logs out of stdout/stderr and in debug.log by default.
func TestLogOutput_CLIDefaultsToFile(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(flowBinary(), "--log-level=debug", "skills", "list")
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir+"/config", "XDG_STATE_HOME="+dir+"/state")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("skills list: %v, stderr: %s", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("CLI wrote to stderr: %s", stderr.String())
	}
	if bytes.Contains(stdout.Bytes(), []byte(`"level"`)) {
		t.Errorf("structured logs on stdout: %s", stdout.String())
	}
	if _, err := os.Stat(debugLogPath(dir + "/state")); err != nil {
		t.Errorf("debug.log not opened: %v", err)
	}
}
