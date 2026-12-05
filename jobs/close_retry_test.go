package jobs

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/staysup/agentbus/event"
	"github.com/staysup/agentbus/queue"
	"github.com/staysup/agentbus/store"
)

// Reopening the queue loses no stop; restarting the ordinary reconciler
// records the reason once, even though this retry never made a runner event.
func TestClosedRetryStopSurvivesRestartAndReconcilesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs.db")
	q, err := queue.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.Close() })
	r, err := q.RegisterRunner(queue.DefaultTeam, "r", nil, "hash",
		&queue.Capabilities{Inventory: &queue.Inventory{Turns: queue.Class{Total: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := q.Create(queue.DefaultTeam, queue.KindTurn, "", queue.Spec{Harness: "claude", Workspace: "ws_a", Session: "s_a"}, queue.Links{})
	if err != nil {
		t.Fatal(err)
	}
	_, at, ok, _, err := q.Take(r.ID, time.Minute, queue.LaneInteractive)
	if err != nil || !ok {
		t.Fatalf("take: %v %v", ok, err)
	}
	if _, err := q.End(r.ID, at.ID, at.Number, queue.Finish{Status: queue.Failed, Unreached: true}); err != nil {
		t.Fatal(err)
	}
	pending, err := q.Waiting(queue.DefaultTeam)
	if err != nil || len(pending) != 1 || pending[0].Links.Retry == nil {
		t.Fatalf("retry: %+v %v", pending, err)
	}
	retry := pending[0]
	if _, _, err := q.Create(queue.DefaultTeam, queue.KindClose, "", queue.Spec{Workspace: "ws_a"}, queue.Links{}); err != nil {
		t.Fatal(err)
	}
	_, at, ok, _, err = q.Take(r.ID, time.Minute, queue.LaneInteractive)
	if err != nil || !ok {
		t.Fatalf("take Close: %v %v", ok, err)
	}
	if _, err := q.End(r.ID, at.ID, at.Number, queue.Finish{Status: queue.Finished}); err != nil {
		t.Fatal(err)
	}
	if err := q.Close(); err != nil {
		t.Fatal(err)
	}
	q, err = queue.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := q.Get(queue.DefaultTeam, retry.ID)
	if err != nil || got.State != queue.Cancelled || got.Reason != "workspace_closed" || got.Ended == nil || got.Attempt != "" {
		t.Fatalf("reopened retry: %+v %v", got, err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i, want := range []int{2, 0} {
		n, _, err := RecordTurnEnds(q, st, nil, time.Now().Add(time.Minute), 100)
		if err != nil || n != want {
			t.Fatalf("reconcile %d: %d %v, want %d", i, n, err, want)
		}
	}
	e, ok, err := st.EventByID("", retry.Turn, endedID(retry.ID))
	if err != nil || !ok || e.Kind != event.TurnEnded || e.State != "stopped" || e.Error != "workspace_closed" || e.Session != "" {
		t.Fatalf("recorded stop: %+v %v %v", e, ok, err)
	}
	if e, ok, err := st.EventByID("", first.Turn, endedID(first.ID)); err != nil || !ok || e.Error != queue.ReasonContinued {
		t.Fatalf("original failure changed: %+v %v %v", e, ok, err)
	}
}
