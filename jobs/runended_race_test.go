package jobs

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/staysup/agentbus/event"
	"github.com/staysup/agentbus/queue"
	"github.com/staysup/agentbus/store"
	"github.com/staysup/agentbus/workspace"
)

// heldRecord is control's record with one append held: the event with id
// waits, once its /record request is past the attempt check (Queue.Current),
// until let is closed. It is the request a runner gave up on (a timeout, a
// proxy's 5xx) that control is still serving.
type heldRecord struct {
	*store.Store
	id      string
	reached chan struct{}
	let     chan struct{}
	once    sync.Once
}

func (r *heldRecord) AppendOnce(e event.Event) (bool, error) {
	if e.ID == r.id {
		r.once.Do(func() { close(r.reached) })
		<-r.let
	}
	return r.Store.AppendOnce(e)
}

// A turn whose agent exited 0 and whose run.ended is on its way: the
// /record request that carries it is past the attempt check when the
// runner's finish ends the attempt (the runner gave that request up). The
// finisher closes the hold with its own run.ended, then the agent's lands.
// The record should hold one end of the run, and the turn read as it
// finished; each check is reported on its own.
func TestEndedTurnLateRunEndedBesideTheFallback(t *testing.T) {
	q, err := queue.Open(filepath.Join(t.TempDir(), "jobs.db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	const late = "evt_00000000000000a3"
	rec := &heldRecord{Store: st, id: late, reached: make(chan struct{}), let: make(chan struct{})}
	release := sync.OnceFunc(func() { close(rec.let) })
	s, err := New(Config{Queue: q, Token: mainTok, EnrollToken: enrollTok, MaxWait: 200 * time.Millisecond, Record: rec})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s)
	t.Cleanup(func() { release(); srv.Close(); q.Close(); st.Close() })
	startFinisher(t, s)
	e := &outcomeEnv{q: q, st: st, srv: srv, tok: enroll(t, srv, 4).Token, s: s}

	if _, _, err := e.q.Create(queue.DefaultTeam, queue.KindTurn, "", queue.Spec{Harness: "claude", Prompt: "add a test",
		FolderRef: "fld_0123456789abcdef", Machine: testConnector, Isolate: true}, queue.Links{}); err != nil {
		t.Fatal(err)
	}
	j, base := e.take(t, queue.KindTurn)
	hold := "hold_" + strings.Repeat("ab", 8)
	ev := func(id string, kind event.Kind) event.Event {
		return event.Event{ID: id, Kind: kind, Time: time.Now().UTC(), Session: j.Session, Turn: j.Turn,
			Harness: "claude", FolderRef: "fld_0123456789abcdef"}
	}
	batch := func(evs ...event.Event) RecordBatch {
		b := RecordBatch{Number: 1}
		for _, x := range evs {
			raw, _ := json.Marshal(x)
			b.Events = append(b.Events, raw)
		}
		return b
	}
	started, rs := ev("evt_00000000000000a1", event.TurnStarted), ev("evt_00000000000000a2", event.RunStarted)
	started.Text, rs.Hold = "add a test", hold
	if code := send(t, e.srv, e.tok, "POST", base+"/record", batch(started, rs), nil); code != 200 {
		t.Fatalf("record the start: %d", code)
	}

	// The agent's run.ended, exit 0, on its own request: held past the check.
	exit := 0
	end := ev(late, event.RunEnded)
	end.Hold, end.ExitCode = hold, &exit
	body, _ := json.Marshal(batch(end))
	sent := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest("POST", srv.URL+base+"/record", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+e.tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			sent <- 0
			return
		}
		resp.Body.Close()
		sent <- resp.StatusCode
	}()
	select {
	case <-rec.reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the run.ended's /record request never reached the append")
	}

	// The finish the runner builds for an agent that exited 0 in its copy.
	res, _ := json.Marshal(queue.Result{Session: j.Session, ExitCode: &exit, State: store.TurnFinished, Changeset: cs('1'),
		Changes: &workspace.Changes{Kind: workspace.KindSnapshot, Count: 1, From: "base", To: j.Turn,
			Files: []workspace.Change{{Path: "a_test.go", Change: "added", Size: 12, SHA256: cs('2')}}}})
	fin := FinishCall{Number: 1, Status: queue.Finished, Result: res, Session: j.Session,
		Workspace: &queue.Workspace{Kind: queue.WorkspaceCopy, Space: j.Session, Snapshot: cs('3')}}
	if code := send(t, e.srv, e.tok, "POST", base+"/finish", fin, nil); code != 200 {
		t.Fatalf("finish: %d", code)
	}
	if got, err := e.q.Get(queue.DefaultTeam, j.ID); err != nil || got.Ended == nil || got.State != queue.Finished {
		t.Fatalf("the job: %s ended %v (%v), want finished", got.State, got.Ended, err)
	}
	if k := e.kinds(t, j.Session); k[event.RunEnded] != 1 {
		t.Fatalf("before the late append the record holds %d run.ended, want 1 (the fallback)", k[event.RunEnded])
	}
	release()
	if code := <-sent; code != 200 {
		t.Errorf("the held /record request: %d, want 200 (it was past the attempt check)", code)
	}

	// What the record now says.
	recs, err := e.st.After(0, store.Filter{Session: j.Session, Only: true}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var ends []string
	for _, r := range recs {
		if r.Kind == event.RunEnded {
			var x event.Event
			_ = json.Unmarshal(r.Data, &x)
			ends = append(ends, fmt.Sprintf("%s hold=%s exit=%s unsettled=%v state=%q error=%q", x.ID, x.Hold, exitOf(x.ExitCode), x.Unsettled, x.State, x.Error))
		}
	}
	t.Logf("run.ended in the record, in order:\n  %s", strings.Join(ends, "\n  "))
	if len(ends) != 1 {
		t.Errorf("the hold has %d run.ended, want 1", len(ends))
	}
	list, err := e.st.Turns(store.TurnQuery{Session: j.Session, Turn: j.Turn, Limit: 1})
	if err != nil || len(list.Turns) != 1 {
		t.Fatalf("the turn: %+v (%v)", list.Turns, err)
	}
	tr := list.Turns[0]
	t.Logf("the turn reads: state=%s exit=%s unsettled=%v error=%q", tr.State, exitOf(tr.ExitCode), tr.Unsettled, tr.Error)
	if tr.State != store.TurnFinished {
		t.Errorf("the turn reads %s, want %s", tr.State, store.TurnFinished)
	}
	if tr.Unsettled {
		t.Errorf("the turn reads unsettled, want settled (the agent's run.ended arrived)")
	}
	if inc, err := e.st.TurnIncomplete(j.Session, j.Turn); err != nil || inc {
		t.Errorf("control's record says the turn may be missing events: %v (%v), want false", inc, err)
	}
	if c, err := e.st.Continuation(j.Session); err != nil || c.Open {
		t.Errorf("the session reads open %v (%v)", c.Open, err)
	}
}

// After the fallback alone (TestEndedTurnClosesItsHold's second case), what
// control's own record tells own replay about the turn: TurnIncomplete is
// what replay.history reads before it rebuilds a turn's history.
func TestEndedTurnFallbackLeavesTheTurnIncomplete(t *testing.T) {
	for name, recorded := range map[string]bool{"run.ended recorded": true, "run.ended never arrived": false} {
		t.Run(name, func(t *testing.T) {
			e := newOutcomeEnv(t)
			if _, _, err := e.q.Create(queue.DefaultTeam, queue.KindTurn, "", queue.Spec{Harness: "claude", Prompt: "add a test",
				FolderRef: "fld_0123456789abcdef", Machine: testConnector, Isolate: true}, queue.Links{}); err != nil {
				t.Fatal(err)
			}
			j, base := e.take(t, queue.KindTurn)
			hold := "hold_" + strings.Repeat("ab", 8)
			exit := 0
			evs := []event.Event{
				{ID: "evt_00000000000000a1", Kind: event.TurnStarted, Session: j.Session, Turn: j.Turn, Text: "add a test", Harness: "claude"},
				{ID: "evt_00000000000000a2", Kind: event.RunStarted, Session: j.Session, Turn: j.Turn, Hold: hold, Harness: "claude"},
			}
			if recorded {
				evs = append(evs, event.Event{ID: "evt_00000000000000a3", Kind: event.RunEnded, Session: j.Session, Turn: j.Turn, Hold: hold, ExitCode: &exit})
			}
			b := RecordBatch{Number: 1}
			for _, x := range evs {
				x.Time = time.Now().UTC()
				raw, _ := json.Marshal(x)
				b.Events = append(b.Events, raw)
			}
			if code := send(t, e.srv, e.tok, "POST", base+"/record", b, nil); code != 200 {
				t.Fatalf("record: %d", code)
			}
			res, _ := json.Marshal(queue.Result{Session: j.Session, ExitCode: &exit, State: store.TurnFinished})
			if code := send(t, e.srv, e.tok, "POST", base+"/finish", FinishCall{Number: 1, Status: queue.Finished, Result: res, Session: j.Session}, nil); code != 200 {
				t.Fatalf("finish: %d", code)
			}
			inc, err := e.st.TurnIncomplete(j.Session, j.Turn)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("control's TurnIncomplete: %v", inc)
			if inc {
				t.Errorf("control's record says the finished turn may be missing events, want not")
			}
		})
	}
}

func exitOf(code *int) string {
	if code == nil {
		return "none"
	}
	return fmt.Sprint(*code)
}
