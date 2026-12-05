//go:build integration

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A copy that could not be read did not report "no files changed". Its
// existing turn.changed error must reach both summary routes, just as it
// reaches /changes, without replacing why the agent failed or was stopped.
// Control and the runner are separate real processes; the fake agent writes
// a file and waits while the test makes a seeded folder unreadable.
func TestXProcUnreadableTurnFilesStayVisible(t *testing.T) {
	probe := filepath.Join(t.TempDir(), "unreadable")
	if err := os.Mkdir(probe, 0); err != nil {
		t.Fatal(err)
	}
	_, readErr := os.ReadDir(probe)
	if err := os.Chmod(probe, 0o755); err != nil {
		t.Fatal(err)
	}
	if readErr == nil {
		t.Skip("this process can read folders without read permission")
	}

	for _, tc := range []struct {
		name       string
		exit       int
		stop       bool
		unreadable bool
		state      string
	}{
		{name: "agent succeeds but files cannot be read", unreadable: true, state: "failed"},
		{name: "agent fails and files cannot be read", exit: 7, unreadable: true, state: "failed"},
		{name: "agent stopped and files cannot be read", stop: true, unreadable: true, state: "stopped"},
		{name: "readable copy with no changes", state: "finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			folder := t.TempDir()
			if err := os.Mkdir(filepath.Join(folder, "data"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(folder, "data", "seed.txt"), []byte("base\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			signalDir := t.TempDir()
			report, release := filepath.Join(signalDir, "report"), filepath.Join(signalDir, "release")
			x := startServer(t)
			x.setAgentEnv("AGENTBUS_FAKE_OUT="+report, "AGENTBUS_FAKE_WAIT="+release,
				"AGENTBUS_FAKE_EXIT="+strconv.Itoa(tc.exit))
			if tc.unreadable {
				x.setAgentEnv("AGENTBUS_FAKE_WRITE=edit.txt=work still in the copy\n")
			}
			const agentError = "Error: simulated agent failure"
			if tc.exit != 0 {
				x.setAgentEnv("AGENTBUS_FAKE_STDERR=" + agentError + "\n")
			}
			rn := x.startCopyRunner(t, "files-runner", folder)
			f := x.folders()[0]
			code, turn := x.startTurnX(map[string]any{"agent": "claude", "folder_ref": f.Ref,
				"machine": f.Machine, "prompt": "make a change", "isolate": true})
			if code != 202 || turn.Turn == "" {
				t.Fatalf("start turn: %d %+v", code, turn)
			}
			var copyDir string
			waitFor(t, "the fake agent to write and pause", func() bool {
				raw, err := os.ReadFile(report)
				var v struct{ Cwd string }
				if err != nil || json.Unmarshal(raw, &v) != nil {
					return false
				}
				copyDir = v.Cwd
				return copyDir != ""
			})
			copies, err := filepath.EvalSymlinks(rn.copies())
			if err != nil {
				t.Fatal(err)
			}
			copyDir, err = filepath.EvalSymlinks(copyDir)
			if err != nil {
				t.Fatal(err)
			}
			rel, err := filepath.Rel(copies, copyDir)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				t.Fatalf("the agent did not run in this runner's copy: %q", copyDir)
			}
			locked := filepath.Join(copyDir, "data")
			t.Cleanup(func() {
				// Runs before the runner and its temp folder are removed,
				// including when an assertion fails on the unpatched build.
				_ = os.Chmod(locked, 0o755)
				_ = os.WriteFile(release, nil, 0o600)
			})
			if tc.unreadable {
				if raw, err := os.ReadFile(filepath.Join(copyDir, "edit.txt")); err != nil || string(raw) != "work still in the copy\n" {
					t.Fatalf("the fake agent did not write its edit: %q %v", raw, err)
				}
				if err := os.Chmod(locked, 0); err != nil {
					t.Fatal(err)
				}
				if _, err := os.ReadDir(locked); err == nil {
					t.Fatal("the copy's folder remained readable")
				}
			}
			if tc.stop {
				if code, raw := x.post("/api/v0/turns/"+turn.Turn+"/stop", nil); code != 202 {
					t.Fatalf("stop turn: %d %s", code, raw)
				}
			} else if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			get := func(path string) map[string]any {
				t.Helper()
				code, raw := x.get("/api/v0/turns/" + turn.Turn + path)
				var v map[string]any
				if code != 200 || json.Unmarshal(raw, &v) != nil {
					t.Fatalf("read turn%s: %d %s", path, code, raw)
				}
				return v
			}
			// Stopped is visible before its runner has sent the checkpoint.
			// A non-null files summary says that the job's end is on control.
			var diff, files map[string]any
			waitFor(t, "control to hold the turn's file outcome", func() bool {
				diff = get("/diff")
				files, _ = diff["files"].(map[string]any)
				return files != nil
			})
			changes, record := get("/changes"), get("/record")
			one := get("")
			ended, ok := one["turn"].(map[string]any)
			if !ok {
				t.Fatalf("turn has no state: %+v", one)
			}
			recordFiles, ok := record["files"].([]any)
			if !ok {
				t.Fatalf("record has no files list: %+v", record)
			}
			evidence, err := json.Marshal(map[string]any{
				"case":       tc.name,
				"turn":       map[string]any{"state": ended["state"], "exit_code": ended["exit_code"], "error": ended["error"]},
				"changes":    map[string]any{"count": changes["count"], "error": changes["error"]},
				"diff_files": files,
				"record":     map[string]any{"state": record["state"], "files_count": len(recordFiles), "files_error": record["files_error"]},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("unreadable-files-evidence: %s", evidence)
			if ended["state"] != tc.state {
				t.Errorf("turn state = %v, want %s", ended["state"], tc.state)
			}
			if tc.exit != 0 && (ended["exit_code"] != float64(tc.exit) || ended["error"] != agentError) {
				t.Errorf("the original agent failure changed: %+v", ended)
			}
			if tc.stop && ended["stopped"] != true {
				t.Errorf("the turn no longer records the person's stop: %+v", ended)
			}
			if tc.exit != 0 || tc.stop {
				if diff["state"] != tc.state || record["state"] != tc.state {
					t.Errorf("the summaries changed the agent's failed/stopped state: diff %v, record %v", diff["state"], record["state"])
				}
			}
			if changes["count"] != float64(0) || files["count"] != float64(0) || len(recordFiles) != 0 {
				t.Fatalf("expected no recorded file list: changes %+v, files %+v, record %+v", changes, files, recordFiles)
			}
			if tc.unreadable {
				const why = "the workspace could not be read at the end"
				if changes["error"] != why {
					t.Fatalf("the unreadable checkpoint did not reach control: %+v", changes)
				}
				if files["error"] != why {
					t.Errorf("missing recorded files warning in /diff: got %v, want %q", files["error"], why)
				}
				if record["files_error"] != why {
					t.Errorf("missing recorded files warning in /record: got %v, want %q", record["files_error"], why)
				}
				if raw, err := os.ReadFile(filepath.Join(copyDir, "edit.txt")); err != nil || string(raw) != "work still in the copy\n" {
					t.Fatalf("the unrecorded edit did not survive in the copy: %q %v", raw, err)
				}
			} else {
				for label, view := range map[string]map[string]any{"changes": changes, "diff files": files} {
					if _, present := view["error"]; present {
						t.Errorf("%s reports an error for a readable unchanged copy: %+v", label, view)
					}
				}
				if _, present := record["files_error"]; present {
					t.Errorf("record reports an error for a readable unchanged copy: %+v", record)
				}
			}
			if _, err := os.Stat(filepath.Join(folder, "edit.txt")); !os.IsNotExist(err) {
				t.Fatalf("the turn wrote into the person's folder: %v", err)
			}
		})
	}
}
