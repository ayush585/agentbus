//go:build integration

package main

// CI-only comparison driver. Both exact source binaries use these same public
// API/process steps. The failed-checkpoint hook follows Ahmed Elnashar's #262
// reproductions, as credited in unrecorded_copy_xprocess_integration_test.go.

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/staysup/agentbus/event"
	"github.com/staysup/agentbus/queue"
	"github.com/staysup/agentbus/testwait"
)

func TestForkCopyFailedSaveKeepsEdit(t *testing.T) {
	forkCopyCleanup(t, true, true)
}

func TestForkCopyCleanCleanup(t *testing.T) {
	forkCopyCleanup(t, false, false)
}

// A recorded edit is safe to remove too: a fork's changes are kept on control,
// and these copies cannot Apply. This guards against keeping every fork.
func TestForkCopyRecordedEditCleanup(t *testing.T) {
	forkCopyCleanup(t, true, false)
}

func forkCopyCleanup(t *testing.T, edit, fail bool) {
	s := newUnrecordedCopy(t, true)
	parentTurn := s.turn("t1", "finished")
	parentWS, parentDir := s.workspace, s.copyDir()
	ready, release := make(chan struct{}), make(chan struct{})
	var signalReady, releaseOnce sync.Once
	releaseAgent := func() { releaseOnce.Do(func() { close(release) }) }
	// A file wait in the fake agent can return when its parent is PID 0/1
	// inside the real sandbox. Hold a vendor request instead, on a channel
	// owned by this test, so the checkpoint cannot race our disk observation.
	const barrier = "fork-checkpoint-barrier"
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		if strings.Contains(string(body), barrier) {
			signalReady.Do(func() { close(ready) })
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, streamedReply)
	}))
	t.Cleanup(func() {
		releaseAgent()
		vendor.Close()
	})

	// Configure the fake child before starting it. The latch lets the test read
	// actual copy bytes before the checkpoint, without touching the queue or
	// changing settings. No process restarts after this child starts.
	steps := []map[string]any{{"call": json.RawMessage(claudeMain("@PROMPT@"))}}
	if edit {
		steps = append(steps, map[string]any{"write": "b.txt=t2 work\n"})
	}
	steps = append(steps, map[string]any{"call": json.RawMessage(claudeMain("fork", barrier))})
	if fail {
		steps = append(steps, map[string]any{"sh": "chmod 0 data", "out": s.shellOut})
	}
	steps = append(steps, map[string]any{"call": json.RawMessage(claudeMain("fork", barrier, "s1"))})
	raw, err := json.Marshal(map[string]any{"fork": steps})
	if err != nil {
		t.Fatal(err)
	}
	s.upstream = vendor.URL
	s.x.setAgentEnv("AGENTBUS_FAKE_STEPS="+string(raw), "AGENTBUS_TEST_UPSTREAM="+vendor.URL)
	s.restart(0)
	controlPID, runnerPID := s.server.cmd.Process.Pid, s.runner.cmd.Process.Pid

	code, raw := s.x.post("/api/v0/workspaces", map[string]any{
		"from": map[string]any{"workspace": parentWS, "checkpoint": parentTurn},
	})
	s.evidence("fork_created", map[string]any{"status": code, "body": json.RawMessage(raw)})
	var child struct {
		Workspace string `json:"workspace"`
		FolderRef string `json:"folder_ref"`
		Machine   string `json:"machine"`
		From      struct {
			Workspace  string `json:"workspace"`
			Checkpoint string `json:"checkpoint"`
		} `json:"from"`
	}
	if code != 201 || json.Unmarshal(raw, &child) != nil || child.Workspace == "" ||
		child.Workspace == parentWS || child.From.Workspace != parentWS ||
		child.From.Checkpoint != parentTurn || child.FolderRef != s.ref.Ref || child.Machine != s.ref.Machine {
		t.Fatalf("fork did not inherit the source checkpoint and folder: %d %s", code, raw)
	}
	code, raw = s.x.post("/api/v0/sessions", map[string]any{"workspace": child.Workspace})
	var session struct {
		Session string `json:"session"`
	}
	if code != 201 || json.Unmarshal(raw, &session) != nil || session.Session == "" {
		t.Fatalf("child session: %d %s", code, raw)
	}
	s.workspace, s.session = child.Workspace, session.Session
	code, turn := s.x.startTurnX(map[string]any{"session": s.session, "agent": "claude", "prompt": "fork"})
	if code/100 != 2 || turn.Turn == "" {
		t.Fatalf("child turn: %d %+v", code, turn)
	}
	testwait.Recv(t, "child vendor call before checkpoint", ready)
	wantEdit := "<absent>"
	if edit {
		wantEdit = "t2 work\n"
	}
	before := map[string]any{
		"parent_workspace": parentWS, "child_workspace": s.workspace,
		"parent_copy": parentDir, "child_copy": s.copyDir(), "turn": turn.Turn,
		"child_a": s.file(s.copyDir(), "a.txt"), "child_b": s.file(s.copyDir(), "b.txt"),
		"child_seed": s.file(s.copyDir(), "data/seed.sql"),
		"parent_a":   s.file(parentDir, "a.txt"), "parent_b": s.file(parentDir, "b.txt"),
		"original_a": s.file(s.folder, "a.txt"), "original_b": s.file(s.folder, "b.txt"),
		"control_pid": controlPID, "runner_pid": runnerPID, "edit": edit, "fail_checkpoint": fail,
	}
	s.evidence("fork_before_checkpoint", before)
	if before["child_a"] != "ours\n" || before["child_b"] != wantEdit ||
		before["child_seed"] != "insert\n" || before["parent_a"] != "ours\n" ||
		before["parent_b"] != "<absent>" || before["original_a"] != "base\n" ||
		before["original_b"] != "<absent>" || parentDir == s.copyDir() {
		t.Fatalf("wrong bytes before checkpoint: %v", before)
	}
	releaseAgent()
	waitFor(t, "child turn ends", func() bool {
		state := s.x.turnState(turn.Turn)
		return state == "finished" || state == "failed" || state == "stopped"
	})
	code, raw = s.x.get("/api/v0/turns/" + turn.Turn)
	s.evidence("fork_turn", json.RawMessage(raw))
	wantState := "finished"
	if fail {
		wantState = "failed"
		if s.file(filepath.Dir(s.shellOut), filepath.Base(s.shellOut)) != "<nil>\n" {
			t.Fatal("the recording-failure chmod did not succeed")
		}
		if !strings.Contains(string(raw), "do not close it") {
			t.Fatalf("failure was not the expected checkpoint failure: %s", raw)
		}
	}
	if code != 200 || s.x.turnState(turn.Turn) != wantState {
		t.Fatalf("child turn: %d %s, want %s", code, raw, wantState)
	}
	ended, decision := forkCleanupEvent(t, s, turn.Turn)
	if ended.State != wantState || (fail && ended.Error != "changes_not_kept") {
		t.Fatalf("wrong terminal record: %+v", ended)
	}
	if s.server.cmd.Process.Pid != controlPID || s.runner.cmd.Process.Pid != runnerPID {
		t.Fatal("a process restarted between the checkpoint and cleanup")
	}
	_, statErr := os.Stat(s.copyDir())
	if statErr != nil && !os.IsNotExist(statErr) {
		t.Fatal(statErr)
	}
	after := map[string]any{
		"child_b": s.file(s.copyDir(), "b.txt"), "copy_exists": statErr == nil, "closed": s.closed(),
		"parent_a": s.file(parentDir, "a.txt"), "parent_b": s.file(parentDir, "b.txt"),
		"parent_seed": s.file(parentDir, "data/seed.sql"),
		"original_a":  s.file(s.folder, "a.txt"), "original_b": s.file(s.folder, "b.txt"),
		"control_pid": s.server.cmd.Process.Pid, "runner_pid": s.runner.cmd.Process.Pid,
	}
	code, raw = s.x.get("/api/v0/workspaces/" + parentWS)
	var parent struct {
		Closed any `json:"closed"`
	}
	if code != 200 || json.Unmarshal(raw, &parent) != nil || parent.Closed != nil {
		t.Fatalf("source workspace was closed: %d %s", code, raw)
	}
	after["parent_open"] = true
	s.evidence("fork_after_cleanup", after)
	if after["parent_a"] != "ours\n" || after["parent_b"] != "<absent>" ||
		after["parent_seed"] != "insert\n" || after["original_a"] != "base\n" ||
		after["original_b"] != "<absent>" {
		t.Fatalf("cleanup changed the parent or original folder: %v", after)
	}
	if fail {
		if decision.Kind != event.WorkspaceKept || decision.PutAway.Kept != queue.KeptUnapplied ||
			after["closed"] != false || after["copy_exists"] != true || after["child_b"] != "t2 work\n" {
			t.Errorf("FORK_COPY_EDIT_LOSS: cleanup removed the only unrecorded edit: decision=%+v files=%v", decision, after)
		}
	} else {
		if decision.Kind != event.WorkspaceClosed || after["closed"] != true || after["copy_exists"] != false {
			t.Fatalf("safe child copy was not automatically removed: %+v %v", decision, after)
		}
		code, raw = s.x.get("/api/v0/turns/" + turn.Turn + "/changes")
		s.evidence("fork_recorded_changes", map[string]any{"status": code, "body": json.RawMessage(raw)})
		if code != 200 || (edit && !strings.Contains(string(raw), "b.txt")) {
			t.Fatalf("saved edit was not readable from control after cleanup: %d %s", code, raw)
		}
	}
}

// Wait for an actual decision linked to this turn's terminal event. Lack of a
// close or a timeout is never treated as evidence that the edit survived.
func forkCleanupEvent(t *testing.T, s *unrecordedCopy, turn string) (event.Event, event.Event) {
	t.Helper()
	code, raw := s.x.get("/api/v0/sessions/" + s.session + "/events")
	var page struct {
		Store string `json:"store"`
	}
	if code != 200 || json.Unmarshal(raw, &page) != nil || page.Store == "" {
		t.Fatalf("event store: %d %s", code, raw)
	}
	req, err := http.NewRequest("GET", s.x.base+"/api/v0/events?store="+page.Store+"&after=0", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+s.x.tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("event stream: %d %s", resp.StatusCode, body)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var ended event.Event
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var e event.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e); err != nil {
			t.Fatal(err)
		}
		if e.Kind == event.TurnEnded && e.Turn == turn {
			ended = e
			s.evidence("fork_ended", e)
		}
		if e.Workspace == s.workspace && e.PutAway != nil && ended.ID != "" &&
			e.PutAway.Event == ended.ID && (e.Kind == event.WorkspaceKept || e.Kind == event.WorkspaceClosed) {
			s.evidence("fork_cleanup", e)
			return ended, e
		}
	}
	t.Fatalf("stream ended without this turn's cleanup: %v", sc.Err())
	return event.Event{}, event.Event{}
}
