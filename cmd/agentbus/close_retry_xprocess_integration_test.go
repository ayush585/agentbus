//go:build integration

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/staysup/agentbus/event"
)

// The same outage with the workspace open, explicitly closed, or a close
// refused before it moves the copy. Control and the runner are separate
// processes. The baseline switch lets the identical fixture demonstrate main
// before the fix; normal gate runs always assert the fixed behavior.
func TestXProcCloseStopsRetry(t *testing.T) {
	baseline := os.Getenv("AGENTBUS_CLOSE_RETRY_BASELINE") == "1"
	if bin := os.Getenv("AGENTBUS_CLOSE_RETRY_BINARY"); bin != "" {
		if !filepath.IsAbs(bin) {
			t.Fatal("demo binary must be an absolute path")
		}
		xbinOnce.Do(func() { xbinPath = bin })
	}
	for _, mode := range []string{"left_open", "close_restart", "failed_close", "retry_active"} {
		t.Run(mode, func(t *testing.T) {
			// Keep recovery ineligible until this test restarts control with
			// its existing test clock advanced past the deadline. A slow
			// machine cannot accidentally consume the setup window.
			const backoff = 24 * time.Hour
			write := func(path, text string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			folder := t.TempDir()
			write(filepath.Join(folder, "base.txt"), "before outage\n")
			release := filepath.Join(t.TempDir(), "release")
			write(release, "preparation may finish")
			v := newAwayVendor(t, "prepare the copy")
			x := &xproc{t: t, bin: agentbusBinary(t), serverHome: t.TempDir(),
				agentEnv: append(fakeLoginVars(t), "AGENTBUS_TEST_UPSTREAM="+v.url())}
			controlEnv := append(os.Environ(), "AGENTBUS_HOME="+x.serverHome,
				"AGENTBUS_TEST_UPSTREAM="+v.url(), fmt.Sprintf("AGENTBUS_TEST_RETRY_MS=%d", backoff.Milliseconds()))
			addr, control := x.spawnCmd(t, "control", []string{"server", "-listen", "127.0.0.1:0"}, controlEnv, reListening)
			x.base, x.tok = "http://"+addr, readToken(t, x.serverHome)
			version, err := exec.Command(x.bin, "version").Output()
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequest("PATCH", x.base+"/api/v0/settings/permissions", strings.NewReader(`{"isolation":"copy"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+x.tok)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-Match", "*")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("set full Copy backend: %d %s (%v)", resp.StatusCode, body, err)
			}
			report := filepath.Join(t.TempDir(), "files.jsonl")
			x.setAgentEnv("AGENTBUS_FAKE_BODY="+retryBody, "AGENTBUS_FAKE_FAIL_5XX=1",
				"AGENTBUS_FAKE_FILES="+report, "AGENTBUS_FAKE_WRITE=draft.txt=unapplied work\n",
				"AGENTBUS_FAKE_WAIT="+release,
				`AGENTBUS_FAKE_STDOUT={"type":"result","subtype":"success","result":"done","session_id":"close-retry"}`)
			runner := x.startRunner(x.base, "far", folder)
			waitWallReport(t, x, "far")
			stop := func(cmd *exec.Cmd) {
				t.Helper()
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Wait(); err != nil {
					t.Fatalf("process did not stop cleanly: %v", err)
				}
			}
			type turn struct {
				ID      string        `json:"id"`
				State   string        `json:"state"`
				Error   string        `json:"error"`
				Asked   *time.Time    `json:"asked"`
				Started time.Time     `json:"started"`
				Ended   *time.Time    `json:"ended"`
				Stopped bool          `json:"stopped"`
				Origin  *event.Origin `json:"origin"`
			}
			var recordStore string
			var clockSkew time.Duration
			readTurn := func(id string) turn {
				t.Helper()
				code, raw := x.get("/api/v0/turns/" + id)
				var one struct {
					Store string `json:"store"`
					Turn  turn   `json:"turn"`
				}
				if code != 200 || json.Unmarshal(raw, &one) != nil || one.Store == "" {
					t.Fatalf("turn: %d %s", code, raw)
				}
				if recordStore != "" && recordStore != one.Store {
					t.Fatal("restart replaced the control record")
				}
				recordStore = one.Store
				return one.Turn
			}
			type seen struct {
				Cwd   string            `json:"cwd"`
				Files map[string]string `json:"files"`
			}
			reports := func() []seen {
				t.Helper()
				fh, err := os.Open(report)
				if err != nil {
					t.Fatal(err)
				}
				defer fh.Close()
				var out []seen
				sc := bufio.NewScanner(fh)
				for sc.Scan() {
					var s seen
					if err := json.Unmarshal(sc.Bytes(), &s); err != nil {
						t.Fatal(err)
					}
					out = append(out, s)
				}
				if err := sc.Err(); err != nil {
					t.Fatal(err)
				}
				return out
			}
			f := x.folders()[0]
			code, first := x.startTurnX(map[string]any{"agent": "claude", "folder_ref": f.Ref,
				"machine": f.Machine, "isolate": true, "prompt": "prepare the copy"})
			if code/100 != 2 || first.Session == "" {
				t.Fatalf("prepare: %d %+v", code, first)
			}
			waitFor(t, "preparation finished", func() bool { return readTurn(first.Turn).State == "finished" })
			initial := reports()
			if len(initial) != 1 || initial[0].Cwd == folder || !v.isDown() {
				t.Fatal("copy and actual vendor outage were not established")
			}
			copyDir := initial[0].Cwd
			if b, err := os.ReadFile(filepath.Join(copyDir, "draft.txt")); err != nil || string(b) != "unapplied work\n" {
				t.Fatal("preparation left no unapplied draft")
			}
			if err := os.Remove(release); err != nil {
				t.Fatal(err)
			}
			code, raw := x.get("/api/v0/sessions/" + first.Session)
			var session struct {
				Session struct {
					Workspace string `json:"workspace"`
				} `json:"session"`
			}
			if code != 200 || json.Unmarshal(raw, &session) != nil || session.Session.Workspace == "" {
				t.Fatalf("session: %d %s", code, raw)
			}
			ws := session.Session.Workspace
			closed := func() bool {
				t.Helper()
				code, raw := x.get("/api/v0/workspaces/" + ws)
				var w struct {
					Closed *time.Time `json:"closed"`
				}
				if code != 200 || json.Unmarshal(raw, &w) != nil {
					t.Fatalf("workspace: %d %s", code, raw)
				}
				return w.Closed != nil
			}
			code, failed := x.startTurnX(map[string]any{"session": first.Session, "agent": "claude", "prompt": "continue the work"})
			if code/100 != 2 {
				t.Fatalf("outage: %d %+v", code, failed)
			}
			var retry string
			waitFor(t, "failed turn and queued continuation", func() bool {
				rs := x.retries(first.Session)
				if readTurn(failed.Turn).State != "failed" || len(rs) != 1 {
					return false
				}
				retry = rs[0].ID
				return rs[0].State == "queued" && rs[0].Origin.Turn == failed.Turn
			})
			waiting := readTurn(retry)
			if waiting.Asked == nil || !waiting.Started.IsZero() {
				t.Fatal("did not capture retry waiting")
			}
			due := waiting.Asked.Add(backoff) // fixture clock, not an API ETA
			snapshot := func(phase string) {
				t.Helper()
				captured := time.Now()
				b, err := json.Marshal(map[string]any{"mode": mode, "baseline": baseline, "phase": phase,
					"binary_version": strings.TrimSpace(string(version)), "turn": readTurn(retry),
					"workspace_closed": closed(), "vendor_calls": v.calls(), "file_reports": len(reports()),
					"captured_at": captured, "fixture_due": due,
					"fixture_queue_now": captured.Add(clockSkew), "fixture_clock_skew_ms": clockSkew.Milliseconds()})
				if err != nil {
					t.Fatal(err)
				}
				t.Logf("CLOSE_RETRY %s", b)
			}
			snapshot("waiting")
			var closeEvent event.Event
			switch mode {
			case "close_restart":
				closeEvent = x.act(ws, "close", nil)
				if closeEvent.Kind != event.WorkspaceClosed || !closed() {
					t.Fatal("explicit Close did not succeed")
				}
				if !baseline {
					// workspace.closed is recorded before End commits;
					// poll the durable job state, then restart both owners.
					waitFor(t, "retry stopped after Close", func() bool {
						r := readTurn(retry)
						return r.State == "stopped" && r.Error == "workspace_closed" && r.Stopped && r.Ended != nil
					})
				}
				snapshot("after_close")
			case "failed_close":
				// newAside must make .removing before moving any part of
				// the copy. An exclusive regular file there makes that
				// fail reliably, even as root, without changing its data.
				blocker := filepath.Join(filepath.Dir(copyDir), ".removing")
				file, err := os.OpenFile(blocker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					t.Fatal(err)
				}
				file.Close()
				t.Cleanup(func() { _ = os.Remove(blocker) })
				closeEvent = x.act(ws, "close", nil)
				if closeEvent.Kind != event.WorkspaceFailed || closeEvent.Failed == nil ||
					closeEvent.Failed.Action != "close" || closed() || readTurn(retry).State != "queued" {
					t.Fatalf("failed Close changed the retry or workspace: %+v", closeEvent)
				}
				if b, err := os.ReadFile(filepath.Join(copyDir, "draft.txt")); err != nil || string(b) != "unapplied work\n" {
					t.Fatal("failed Close damaged the copy")
				}
				if err := os.Remove(blocker); err != nil {
					t.Fatal(err)
				}
				snapshot("after_failed_close")
			}
			write(filepath.Join(folder, "base.txt"), "edited during outage\n")
			v.back()
			// Recovery runs only after the test moves control's queue clock.
			// Restart both real processes on the same saved homes on each side.
			stop(runner)
			stop(control)
			clockSkew = 2 * backoff
			restartedEnv := append(control.Env[:len(control.Env):len(control.Env)],
				fmt.Sprintf("AGENTBUS_TEST_CLOCK_SKEW_MS=%d", clockSkew.Milliseconds()))
			_, control = x.spawnCmd(t, "control restarted", []string{"server", "-listen", addr}, restartedEnv, reListening)
			_, runner = x.spawnCmd(t, "runner restarted", runner.Args[1:], runner.Env, reRunnerReady)
			waitWallReport(t, x, "far")
			snapshot("after_restart")
			manualTurn := ""
			if mode == "close_restart" && !baseline {
				r := readTurn(retry)
				if r.State != "stopped" || r.Error != "workspace_closed" || !r.Started.IsZero() || !closed() ||
					v.calls() != 1 || len(reports()) != 1 {
					t.Fatal("closed retry resumed after restart past eligibility")
				}
				if _, err := os.Stat(copyDir); !os.IsNotExist(err) {
					t.Fatal("retry recreated the closed copy")
				}
				// The existing reconciler must record the same durable
				// reason, including after both processes restart.
				request, err := http.NewRequest("GET", x.base+"/api/v0/events?after=0&store="+recordStore, nil)
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("Authorization", "Bearer "+x.tok)
				stream, err := http.DefaultClient.Do(request)
				if err != nil {
					t.Fatal(err)
				}
				defer stream.Body.Close()
				if stream.StatusCode != 200 {
					t.Fatalf("events: %d", stream.StatusCode)
				}
				found := false
				sc := bufio.NewScanner(stream.Body)
				sc.Buffer(make([]byte, 4096), 1<<20)
				for sc.Scan() {
					if !strings.HasPrefix(sc.Text(), "data: ") {
						continue
					}
					var e event.Event
					if err := json.Unmarshal([]byte(strings.TrimPrefix(sc.Text(), "data: ")), &e); err != nil {
						t.Fatal(err)
					}
					if e.Kind != event.TurnEnded || e.Turn != retry {
						continue
					}
					if e.State != "stopped" || e.Error != "workspace_closed" || e.Session != "" {
						t.Fatalf("recorded retry stop: %+v", e)
					}
					b, _ := json.Marshal(e)
					t.Logf("CLOSE_RETRY_EVENT %s", b)
					found = true
					break
				}
				stream.Body.Close()
				if !found {
					t.Fatalf("no recorded retry stop after restart: %v", sc.Err())
				}
				// A new person message still deliberately reopens the workspace.
				// It also proves this restarted runner can take work after the
				// old retry's deadline; the cancelled retry stays stopped.
				code, manual := x.startTurnX(map[string]any{"session": first.Session, "agent": "claude", "prompt": "a new message after Close"})
				if code/100 != 2 || manual.Turn == "" || manual.Turn == retry {
					t.Fatalf("manual reopen: %d %+v", code, manual)
				}
				manualTurn = manual.Turn
				waitFor(t, "new message running", func() bool {
					return readTurn(manualTurn).State == "running" && len(reports()) == 2
				})
				if closed() || reports()[1].Files["base.txt"] != "edited during outage\n" || reports()[1].Files["draft.txt"] != "" {
					t.Fatal("new message did not reopen a fresh copy")
				}
				write(release, "new message may finish")
				waitFor(t, "new message finished", func() bool { return readTurn(manualTurn).State == "finished" })
				if readTurn(retry).State != "stopped" || readTurn(retry).Error != "workspace_closed" || v.calls() != 2 || len(reports()) != 2 {
					t.Fatal("new message changed the cancelled retry")
				}
				snapshot("manual_reopened")
			} else {
				waitFor(t, "recovered retry running", func() bool {
					return readTurn(retry).State == "running" && len(reports()) == 2
				})
				snapshot("running")
				var closeID string
				if mode == "retry_active" {
					// Enqueue Close without waiting for it, while the
					// harness is held. It must not interrupt the turn.
					code, raw := x.post("/api/v0/workspaces/"+ws+"/close", nil)
					var queued struct {
						Event string `json:"event"`
					}
					if code != 202 || json.Unmarshal(raw, &queued) != nil || queued.Event == "" {
						t.Fatalf("active Close: %d %s", code, raw)
					}
					closeID = queued.Event
					status, _ := x.get("/api/v0/workspaces/" + ws + "/outcome?event=" + closeID)
					if status != http.StatusNotFound || readTurn(retry).State != "running" || closed() {
						t.Fatal("Close interrupted an active retry")
					}
					snapshot("close_waiting_for_active_retry")
				}
				write(release, "retry may finish")
				waitFor(t, "retry finished", func() bool { return readTurn(retry).State == "finished" })
				if mode == "retry_active" {
					waitFor(t, "Close after active retry", closed)
					code, raw := x.get("/api/v0/workspaces/" + ws + "/outcome?event=" + closeID)
					if code != 200 || !strings.Contains(string(raw), `"workspace.closed"`) {
						t.Fatalf("active Close outcome: %d %s", code, raw)
					}
					if _, err := os.Stat(copyDir); !os.IsNotExist(err) {
						t.Fatal("Close after active work did not remove the copy")
					}
				}
				after := reports()
				if v.calls() != 2 || len(after) != 2 || after[1].Cwd != copyDir {
					t.Fatal("expected exactly one successful recovery")
				}
				if mode == "close_restart" {
					if after[1].Files["base.txt"] != "edited during outage\n" || after[1].Files["draft.txt"] != "" || closed() {
						t.Fatal("baseline did not recreate a fresh copy after Close")
					}
				} else if after[1].Files["base.txt"] != "before outage\n" || after[1].Files["draft.txt"] != "unapplied work\n" {
					t.Fatal("retry lost the existing copy's unapplied work")
				}
			}
			if b, err := os.ReadFile(filepath.Join(folder, "base.txt")); err != nil || string(b) != "edited during outage\n" {
				t.Fatal("person's edit changed")
			}
			if _, err := os.Stat(filepath.Join(folder, "draft.txt")); !os.IsNotExist(err) {
				t.Fatal("unapplied draft reached the person's folder")
			}
			wantTurns := 3
			if manualTurn != "" {
				wantTurns++
			}
			if len(x.turnsIn(first.Session)) != wantTurns || len(x.retries(first.Session)) != 1 {
				t.Fatal("unexpected extra turn or retry")
			}
			snapshot("outcome")
		})
	}
}
