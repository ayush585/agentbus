//go:build integration

package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/staysup/agentbus/testwait"
)

// TestTypedFolderReplayAcrossProcesses starts real control and a separate
// runner, then stops the runner and restarts control with two pending folder
// checks. A replay must read their recorded refusals after A goes offline
// for the queue's machine-selection clock.
// No turn, agent or model is run.
//
// An optional published-binary comparison uses AGENTBUS_FOLDER_REPLAY_BIN
// and EXPECT=published (unmodified 0.6.11, expected to answer the defect's 503).
// Default EXPECT=candidate asserts the fixed contract. OUT, when set, holds
// only API observations and row counts, never a token or process environment.
// Both variants advance the supported queue clock by 120000ms at restart.
// Machine-selection refusal is proved by a new request's offline 503;
// /runners Online is recorded separately, since it uses the API clock.
func TestTypedFolderReplayAcrossProcesses(t *testing.T) {
	bin := os.Getenv("AGENTBUS_FOLDER_REPLAY_BIN")
	if bin == "" {
		bin = built(t)
	}
	expect := os.Getenv("AGENTBUS_FOLDER_REPLAY_EXPECT")
	if expect == "" {
		expect = "candidate"
	}
	if expect != "candidate" && expect != "published" {
		t.Fatal("AGENTBUS_FOLDER_REPLAY_EXPECT must be candidate or published")
	}
	// Start both variants at the same unshifted queue clock.
	t.Setenv("AGENTBUS_TEST_CLOCK_SKEW_MS", "")
	bins := standInDir(t)
	home, addr := t.TempDir(), freeAddr(t)
	control := startProc(t, bin, home, bins, "server", "-listen", addr, "-replay=false")
	c := waitService(t, control, addr, home)
	var version struct {
		Version, Commit string
		Modified        bool
	}
	if code, _ := c.call("GET", "/api/v0/version", nil, &version); code != http.StatusOK {
		t.Fatal("control version could not be read")
	}
	if expect == "published" && (version.Version != "0.6.11" || version.Modified ||
		version.Commit != "f443e93c8f989b1d37082d973667706f7cccc8c2") {
		t.Fatal("published comparison requires unmodified v0.6.11 at f443e93")
	}
	runnerHome := t.TempDir()
	signInRunner(t, c.base, c.token, runnerHome, "Folder replay A")
	a := startProc(t, bin, runnerHome, bins, "runner", "-server", c.base,
		"-name", "Folder replay A", "-folder", personFolder(t), "-replay=false")
	type machine struct {
		ID, Machine, Name string
		Online            bool
	}
	readMachine := func() machine {
		t.Helper()
		var list struct{ Runners []machine }
		if code, _ := c.call("GET", "/api/v0/runners", nil, &list); code != http.StatusOK {
			t.Fatal("runner inventory could not be read")
		}
		for _, r := range list.Runners {
			if r.Name == "Folder replay A" {
				return r
			}
		}
		return machine{}
	}
	var before machine
	testwait.Until(t, "runner A to report its machine", func() bool {
		before = readMachine()
		return before.Online && before.ID != "" && before.Machine != ""
	})
	stop := func(p *proc) {
		t.Helper()
		select {
		case <-p.done:
			t.Fatal("fixture process exited before it was stopped")
		default:
		}
		if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal("fixture process could not be stopped")
		}
		testwait.Recv(t, "fixture process to stop", p.done)
	}
	stop(a)
	type check struct {
		Job, Machine, State, Workspace, Refused string
	}
	type observation struct {
		Route       string          `json:"route"`
		Key         string          `json:"key"`
		Before      check           `json:"before"`
		After       check           `json:"after"`
		FreshStatus int             `json:"fresh_status"`
		FreshReply  json.RawMessage `json:"fresh_reply"`
		Status      int             `json:"status"`
		Reply       json.RawMessage `json:"reply"`
	}
	observed := []observation{
		{Route: "/api/v0/folders", Key: "folder-replay"},
		{Route: "/api/v0/workspaces", Key: "workspace-replay"},
	}
	body := func(key string) map[string]string {
		return map[string]string{"folder": "~/folder-replay", "machine": before.Machine, "idempotency_key": key}
	}
	for i := range observed {
		o := &observed[i]
		code, _ := c.call("POST", o.Route, body(o.Key), &o.Before)
		if code != http.StatusAccepted || o.Before.State != "checking" || o.Before.Job == "" || o.Before.Machine != before.Machine {
			t.Fatalf("initial %s must queue while A's last report is fresh: HTTP %d", o.Route, code)
		}
	}
	if observed[0].Before.Job == observed[1].Before.Job {
		t.Fatal("the two requests must make distinct folder checks")
	}
	stop(control)
	t.Setenv("AGENTBUS_TEST_CLOCK_SKEW_MS", "120000")
	control = startProc(t, bin, home, bins, "server", "-listen", addr, "-replay=false")
	c = waitService(t, control, addr, home)
	var after machine
	testwait.Until(t, "both saved checks refused after queue-clock advance", func() bool {
		after = readMachine()
		ready := after.ID == before.ID && after.Machine == before.Machine
		for i := range observed {
			o := &observed[i]
			if code, _ := c.call("GET", "/api/v0/folder-checks/"+o.Before.Job, nil, &o.After); code != http.StatusOK {
				t.Fatal("saved check was not readable after control restart")
			}
			if o.After.Job != o.Before.Job || o.After.Machine != before.Machine {
				t.Fatal("control restart changed the check's identity")
			}
			ready = ready && o.After.State == "refused" && o.After.Refused != ""
		}
		return ready
	})
	for i := range observed {
		o := &observed[i]
		var raw string
		o.FreshStatus, raw = c.call("POST", o.Route, body(o.Key+"-new"), nil)
		var offline struct{ Error string }
		if json.Unmarshal([]byte(raw), &offline) != nil || o.FreshStatus != http.StatusServiceUnavailable ||
			!strings.Contains(offline.Error, before.Machine) || !strings.Contains(offline.Error, "offline") {
			t.Fatalf("precondition: machine selection must refuse fresh request because A is offline: HTTP %d", o.FreshStatus)
		}
		o.FreshReply = json.RawMessage(raw)
		o.Status, raw = c.call("POST", o.Route, body(o.Key), nil)
		if !json.Valid([]byte(raw)) {
			t.Fatal("replay did not answer JSON")
		}
		o.Reply = json.RawMessage(raw)
	}
	stop(control)
	// The two real processes are stopped before reading their durable
	// queue. No replay/new-key refusal may create a job, attempt or copy.
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(filepath.Join(home, "jobs.db"))+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	counts := map[string]int{}
	for _, table := range []string{"jobs", "attempts", "copies"} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal("could not count the saved fixture rows")
		}
		counts[table] = n
	}
	if counts["jobs"] != 2 || counts["attempts"] != 0 || counts["copies"] != 0 {
		t.Fatalf("replay changed jobs/attempts/copies: %v", counts)
	}
	for _, o := range observed {
		var kind, state string
		if err := db.QueryRow(`SELECT kind, state FROM jobs WHERE id = ?`, o.Before.Job).Scan(&kind, &state); err != nil ||
			kind != "folder" || state != "cancelled" {
			t.Fatalf("saved check did not retain its cancellation: %s %s", kind, state)
		}
	}
	receipt, err := json.MarshalIndent(map[string]any{
		"expect": expect, "version": version, "queue_clock_skew_ms": 120000,
		"clock":         "queue clock advanced at restart; fresh-key 503 proves offline machine selection; inventory Online uses the separate API clock",
		"runner_before": before, "runner_after": after, "observations": observed, "rows": counts,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if out := os.Getenv("AGENTBUS_FOLDER_REPLAY_OUT"); out != "" {
		if err := os.MkdirAll(out, 0o700); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(receipt), c.token) {
			t.Fatal("receipt contains a credential")
		}
		if err := os.WriteFile(filepath.Join(out, "observations.json"), append(receipt, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range observed {
		if expect == "published" {
			var failure struct{ Error string }
			if json.Unmarshal(o.Reply, &failure) != nil || o.Status != http.StatusServiceUnavailable ||
				!strings.Contains(failure.Error, before.Machine) || !strings.Contains(failure.Error, "offline") {
				t.Fatalf("published defect must be an offline-machine refusal: HTTP %d", o.Status)
			}
			continue
		}
		if o.Route == "/api/v0/folders" {
			var got check
			if json.Unmarshal(o.Reply, &got) != nil || o.Status != http.StatusAccepted || got != o.After {
				t.Fatalf("TYPED_FOLDER_REPLAY_MISSING: folder retry must return the saved refused check, got HTTP %d", o.Status)
			}
		} else {
			var failure struct{ Error string }
			if json.Unmarshal(o.Reply, &failure) != nil || o.Status != http.StatusBadRequest || failure.Error != o.After.Refused {
				t.Fatalf("TYPED_FOLDER_REPLAY_MISSING: workspace retry must return its saved refusal, got HTTP %d", o.Status)
			}
		}
	}
	t.Log("TYPED_FOLDER_REPLAY_ASSERTIONS_PASSED")
}
