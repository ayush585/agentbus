package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/staysup/agentbus/harness"
	"github.com/staysup/agentbus/ids"
	"github.com/staysup/agentbus/queue"
)

const waitingMachine = "con_0123456789abcdef"

// A completed first turn leaves a real copy row. The queue's injected clock
// controls presence; no runner process or wall-clock wait is needed here.
func copyWaitEnv(t *testing.T, kind string) (*env, queue.Runner, queue.Job, func(time.Duration)) {
	t.Helper()
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixNano())
	e := newJobsEnvAt(t, func() time.Time { return time.Unix(0, clock.Load()) })
	caps := &queue.Capabilities{Connector: waitingMachine,
		CLIs: []harness.Report{{Name: "claude", Installed: true, Login: harness.LoginYes}},
		Wall: &queue.WallReport{Engine: "srt", Levels: []string{queue.WallCopy, queue.WallSandbox}}}
	rn, err := e.q.RegisterRunner(queue.DefaultTeam, "Machine A", nil, queue.HashToken(queue.NewID("tok_")), caps)
	if err != nil {
		t.Fatal(err)
	}
	beat, err := e.q.RunnerBeat(rn.ID, queue.Beat{Generation: 1, Report: caps, Probed: true, ProbeEvery: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	rn = beat.Runner
	first, _, err := e.q.Create(queue.DefaultTeam, queue.KindTurn, "", queue.Spec{
		Harness: "claude", Prompt: "first", FolderRef: "fld_0123456789abcdef", Machine: waitingMachine, Isolate: true,
	}, queue.Links{})
	if err != nil {
		t.Fatal(err)
	}
	j, at, ok, _, err := e.q.Take(rn.ID, time.Minute, queue.LaneInteractive)
	if err != nil || !ok || j.ID != first.ID {
		t.Fatalf("take first: %+v %v %v", j, ok, err)
	}
	if _, _, err := e.q.Start(rn.ID, at.ID, 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	cp := &queue.Workspace{Kind: kind, Space: first.ID}
	if kind == queue.WorkspaceFolder {
		cp.Space, cp.FolderRef = "", "fld_0123456789abcdef"
	}
	if _, err := e.q.End(rn.ID, at.ID, 1, queue.Finish{Status: queue.Finished, Session: j.Session,
		Result: []byte(`{"changeset":"` + strings.Repeat("1", 64) + `"}`), Workspace: cp}); err != nil {
		t.Fatal(err)
	}
	seedWorkspaceOn(t, e.store, j.Session, "", "fld_0123456789abcdef", waitingMachine, true)
	return e, rn, first, func(d time.Duration) { clock.Add(int64(d)) }
}

func postWaitingTurn(t *testing.T, e *env, session string) (Started, string) {
	t.Helper()
	body := `{"session":"` + session + `","agent":"claude","prompt":"next","idempotency_key":"wait-copy"}`
	resp, raw := do(t, e.req(t, "POST", "/api/v0/turns", strings.NewReader(body)))
	var st Started
	if resp.StatusCode != http.StatusAccepted || json.Unmarshal([]byte(raw), &st) != nil {
		t.Fatalf("POST turn: %d %s", resp.StatusCode, raw)
	}
	return st, raw
}

func TestQueuedTurnNamesOfflineCopyMachine(t *testing.T) {
	e, rn, first, advance := copyWaitEnv(t, queue.WorkspaceCopy)
	advance(queue.RunnerFresh + time.Nanosecond)
	// A healthy idle machine must not disguise the copy owner's absence.
	other, err := e.q.RegisterRunner(queue.DefaultTeam, "Machine B", nil, queue.HashToken(queue.NewID("tok_")),
		&queue.Capabilities{Connector: "con_fedcba9876543210", CLIs: rn.Caps.CLIs, Wall: rn.Caps.Wall})
	if err != nil {
		t.Fatal(err)
	}
	st, raw := postWaitingTurn(t, e, first.Session)
	want := TurnWait{Reason: "copy_machine_offline", Machine: waitingMachine, Runner: rn.ID, Name: "Machine A"}
	if st.State != "queued" || st.WaitingFor == nil || *st.WaitingFor != want {
		t.Fatalf("new queued turn: %s", raw)
	}
	retry, raw := postWaitingTurn(t, e, first.Session)
	if !retry.Existing || retry.Turn != st.Turn || retry.WaitingFor == nil || *retry.WaitingFor != want {
		t.Fatalf("idempotent queued turn: %s", raw)
	}
	var one OneTurn
	if code := getJSON(t, e, "/api/v0/turns/"+st.Turn, &one); code != 200 ||
		one.Turn.WaitingFor == nil || *one.Turn.WaitingFor != want {
		t.Fatalf("single queued turn: %d %+v", code, one)
	}
	var list TurnList
	if code := getJSON(t, e, "/api/v0/turns?session="+first.Session, &list); code != 200 ||
		len(list.Turns) == 0 || list.Turns[0].ID != st.Turn || list.Turns[0].WaitingFor == nil || *list.Turns[0].WaitingFor != want {
		t.Fatalf("queued list: %d %+v", code, list)
	}
	if j, _, ok, _, err := e.q.Take(other.ID, time.Minute, queue.LaneInteractive); err != nil || ok {
		t.Fatalf("another machine took the copy's turn: %+v %v %v", j, ok, err)
	}
	// Take itself records that A is back. It takes the same turn, and no
	// warning survives even before the runner has reported turn.created.
	j, at, ok, _, err := e.q.Take(rn.ID, time.Minute, queue.LaneInteractive)
	if err != nil || !ok || j.Turn != st.Turn {
		t.Fatalf("returning owner: %+v %v %v", j, ok, err)
	}
	retry, raw = postWaitingTurn(t, e, first.Session)
	if retry.Turn != st.Turn || strings.Contains(raw, `"waiting_for"`) {
		t.Fatalf("owner returned: %s", raw)
	}
	if _, _, err := e.q.Start(rn.ID, at.ID, at.Number, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.q.AddEvents(rn.ID, at.ID, at.Number, 1,
		[]queue.AttemptEvent{{Seq: 1, Time: j.Created, Kind: "turn.created",
			Data: json.RawMessage(`{"session":"` + j.Session + `","turn":"` + j.Turn + `"}`)}}); err != nil {
		t.Fatal(err)
	}
	retry, raw = postWaitingTurn(t, e, first.Session)
	if retry.State != "running" || retry.Turn != st.Turn || strings.Contains(raw, `"waiting_for"`) {
		t.Fatalf("same turn running: %s", raw)
	}
	resp, raw := do(t, e.req(t, "GET", "/api/v0/turns/"+st.Turn, nil))
	if resp.StatusCode != 200 || strings.Contains(raw, `"waiting_for"`) {
		t.Fatalf("running turn detail: %d %s", resp.StatusCode, raw)
	}
	if _, err := e.q.End(rn.ID, at.ID, at.Number, queue.Finish{Status: queue.Finished, LastSeq: 1}); err != nil {
		t.Fatal(err)
	}
	retry, raw = postWaitingTurn(t, e, first.Session)
	if retry.State != "finished" || strings.Contains(raw, `"waiting_for"`) {
		t.Fatalf("same turn finished: %s", raw)
	}
}

func TestQueuedTurnMachinePresenceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind string
		act  func(*testing.T, *env, queue.Runner, Started, func(time.Duration))
	}{
		{"exact freshness boundary", queue.WorkspaceCopy, func(t *testing.T, e *env, rn queue.Runner, st Started, advance func(time.Duration)) {
			advance(-time.Nanosecond) // seen at exactly the inclusive one-minute cut
		}},
		{"same machine new runner", queue.WorkspaceCopy, func(t *testing.T, e *env, rn queue.Runner, st Started, advance func(time.Duration)) {
			if _, err := e.q.RegisterRunner(queue.DefaultTeam, "A signed in again", nil, queue.HashToken(queue.NewID("tok_")),
				&queue.Capabilities{Machine: waitingMachine}); err != nil {
				t.Fatal(err)
			}
		}},
		{"online but stale CLI report", queue.WorkspaceCopy, func(t *testing.T, e *env, rn queue.Runner, st Started, advance func(time.Duration)) {
			advance(10 * time.Minute)
			beat, err := e.q.RunnerBeat(rn.ID, queue.Beat{Generation: 1, ProbeEvery: time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			if reading := beat.Runner.ReadCLI("claude", beat.Runner.Seen); reading.Reason != queue.ReasonStale {
				t.Fatalf("CLI report must really be stale: %+v", reading)
			}
		}},
		{"owner no longer reports machine", queue.WorkspaceCopy, func(t *testing.T, e *env, rn queue.Runner, st Started, advance func(time.Duration)) {
			if _, err := e.q.RunnerBeat(rn.ID, queue.Beat{Generation: 2, Report: &queue.Capabilities{}}); err != nil {
				t.Fatal(err)
			}
			advance(2 * queue.RunnerFresh)
		}},
		{"stopped queued turn", queue.WorkspaceCopy, func(t *testing.T, e *env, rn queue.Runner, st Started, advance func(time.Duration)) {
			resp, raw := do(t, e.req(t, "POST", "/api/v0/turns/"+st.Turn+"/stop", nil))
			if resp.StatusCode != 202 {
				t.Fatalf("stop: %d %s", resp.StatusCode, raw)
			}
		}},
		{"removed runner", queue.WorkspaceCopy, func(t *testing.T, e *env, rn queue.Runner, st Started, advance func(time.Duration)) {
			if err := e.q.RemoveRunner(queue.DefaultTeam, rn.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"direct folder", queue.WorkspaceFolder, func(*testing.T, *env, queue.Runner, Started, func(time.Duration)) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, rn, first, advance := copyWaitEnv(t, tc.kind)
			advance(queue.RunnerFresh + time.Nanosecond)
			st, _ := postWaitingTurn(t, e, first.Session)
			tc.act(t, e, rn, st, advance)
			resp, raw := do(t, e.req(t, "GET", "/api/v0/turns/"+st.Turn, nil))
			if resp.StatusCode != 200 || strings.Contains(raw, `"waiting_for"`) {
				t.Fatalf("unexpected offline copy reason: %d %s", resp.StatusCode, raw)
			}
			resp, raw = do(t, e.req(t, "GET", "/api/v0/turns?session="+first.Session, nil))
			if resp.StatusCode != 200 || strings.Contains(raw, `"waiting_for"`) {
				t.Fatalf("unexpected list reason: %d %s", resp.StatusCode, raw)
			}
		})
	}
}

func TestQueuedTurnAfterCopyClosedHasNoCopyWarning(t *testing.T) {
	e, rn, first, advance := copyWaitEnv(t, queue.WorkspaceCopy)
	// Finish the close before another turn is queued. The queue's current
	// copy head says it was closed even though its original copy row remains.
	closeJob, _, err := e.q.Create(queue.DefaultTeam, queue.KindClose, "",
		queue.Spec{Workspace: ids.WorkspaceID(first.Session), Machine: waitingMachine}, queue.Links{})
	if err != nil {
		t.Fatal(err)
	}
	j, at, ok, _, err := e.q.Take(rn.ID, time.Minute, queue.LaneInteractive)
	if err != nil || !ok || j.ID != closeJob.ID {
		t.Fatalf("take close: %+v %v %v", j, ok, err)
	}
	if _, _, err := e.q.Start(rn.ID, at.ID, at.Number, time.Minute); err != nil {
		t.Fatal(err)
	}
	closed, err := e.q.End(rn.ID, at.ID, at.Number, queue.Finish{Status: queue.Finished, Result: []byte(`{}`)})
	if err != nil || closed.Workspace == nil || !closed.Workspace.CopyClosed {
		t.Fatalf("copy was not closed: %+v %v", closed.Workspace, err)
	}
	advance(queue.RunnerFresh + time.Nanosecond)
	st, raw := postWaitingTurn(t, e, first.Session)
	if strings.Contains(raw, `"waiting_for"`) {
		t.Fatalf("closed copy on POST: %s", raw)
	}
	resp, raw := do(t, e.req(t, "GET", "/api/v0/turns/"+st.Turn, nil))
	if resp.StatusCode != 200 || strings.Contains(raw, `"waiting_for"`) {
		t.Fatalf("closed copy detail: %d %s", resp.StatusCode, raw)
	}
}

func TestQueuedTurnWithoutCopyHasNoCopyWarning(t *testing.T) {
	e := newJobsEnv(t)
	for _, machine := range []string{"", waitingMachine} {
		j, _, err := e.q.Create(queue.DefaultTeam, queue.KindTurn, "", queue.Spec{Harness: "claude", Prompt: "first", Machine: machine}, queue.Links{})
		if err != nil {
			t.Fatal(err)
		}
		resp, raw := do(t, e.req(t, "GET", "/api/v0/turns/"+j.Turn, nil))
		if resp.StatusCode != 200 || strings.Contains(raw, `"waiting_for"`) {
			t.Fatalf("no recorded copy: %d %s", resp.StatusCode, raw)
		}
	}
}
