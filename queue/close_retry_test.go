package queue

import (
	"testing"
	"time"

	"github.com/staysup/agentbus/ids"
)

// Queue an actual automatic continuation through End, not a hand-written job.
func pendingCloseRetry(t *testing.T, q *Queue, r Runner, ws, session string) Job {
	t.Helper()
	first := wsTurn(t, q, ws, session, "", false)
	j, a := take(t, q, r)
	if j.ID != first.ID {
		t.Fatalf("took %s, want first turn %s", j.ID, first.ID)
	}
	if _, _, err := q.Start(r.ID, a.ID, a.Number, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := q.End(r.ID, a.ID, a.Number, Finish{Status: Failed, Unreached: true}); err != nil {
		t.Fatal(err)
	}
	waiting, err := q.Waiting(DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range waiting {
		if j.Links.Retry != nil && j.Links.Retry.Of == first.Turn {
			return j
		}
	}
	t.Fatal("failed turn made no retry")
	return Job{}
}

func closeRetryAction(t *testing.T, q *Queue, kind, ws string) Job {
	t.Helper()
	j, _, err := q.create(DefaultTeam, kind, "", Spec{Workspace: ids.WorkspaceID(ws)}, Links{}, nil, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestCloseStopsOnlyPendingAutomaticRetries(t *testing.T) {
	for _, tc := range []struct {
		name, kind, status string
		stop               bool
	}{
		{"explicit success", KindClose, Finished, true},
		{"failed close", KindClose, Failed, false},
		{"stopped close", KindClose, Cancelled, false},
		{"automatic put-away", KindPutAway, Finished, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q, _ := open(t)
			r := runner(t, q, 8)
			a := pendingCloseRetry(t, q, r, "ws_a", "s_a")
			b := pendingCloseRetry(t, q, r, "ws_a", "s_b")
			other := pendingCloseRetry(t, q, r, "ws_other", "s_other")
			action := closeRetryAction(t, q, tc.kind, "ws_a")
			// A manual turn behind the close must remain queued.
			manual := wsTurn(t, q, "ws_a", "s_a", "", false)
			j, at := take(t, q, r)
			if j.ID != action.ID {
				t.Fatalf("took %s, want workspace action %s", j.ID, action.ID)
			}
			finish := Finish{Status: tc.status}
			if _, err := q.End(r.ID, at.ID, at.Number, finish); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{a.ID, b.ID} {
				got := state(t, q, id)
				if tc.stop {
					if got.State != Cancelled || got.Reason != ReasonWorkspaceClosed || got.Ended == nil || !got.CancelRequested || got.Attempt != "" {
						t.Fatalf("retry after successful close: %+v", got)
					}
				} else if got.State != Queued || got.Ended != nil || got.Reason != "" || got.CancelRequested {
					t.Fatalf("action changed pending retry: %+v", got)
				}
			}
			for _, id := range []string{manual.ID, other.ID} {
				if got := state(t, q, id); got.State != Queued || got.CancelRequested || got.Ended != nil {
					t.Fatalf("unrelated turn changed: %+v", got)
				}
			}
			// A repeated finish is idempotent. It cannot cancel new work
			// queued after that Close completed.
			newRetry, _, err := q.create(DefaultTeam, KindTurn, "", Spec{Workspace: "ws_a", Session: "s_a", Harness: "claude"},
				Links{Retry: &Retry{Of: a.Turn, First: a.Turn, Try: 2}}, nil, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := q.End(r.ID, at.ID, at.Number, finish); err != nil {
				t.Fatal(err)
			}
			if got := state(t, q, newRetry.ID); got.State != Queued {
				t.Fatalf("repeated finish cancelled later work: %+v", got)
			}
		})
	}
}

func TestCloseRetryEligibilityOrder(t *testing.T) {
	for _, retryFirst := range []bool{false, true} {
		name := "close holds lane as retry becomes eligible"
		if retryFirst {
			name = "eligible retry takes lane first"
		}
		t.Run(name, func(t *testing.T) {
			q, clock := open(t)
			q.SetRetry(RetryPolicy{First: time.Second, Most: time.Second, Tries: 2})
			r := runner(t, q, 8)
			retry := pendingCloseRetry(t, q, r, "ws_a", "s_a")
			closing := closeRetryAction(t, q, KindClose, "ws_a")
			if retryFirst {
				clock.add(time.Second) // equality at not_before is eligible
				j, at := take(t, q, r)
				if j.ID != retry.ID {
					t.Fatalf("took %s, want eligible retry", j.ID)
				}
				// Taken is already active for lane ownership; Close must
				// not steal it even before turn.started.
				if _, _, ok, _, err := q.Take(r.ID, lease, LaneInteractive); err != nil || ok {
					t.Fatalf("Close passed a taken retry: %v %v", ok, err)
				}
				if _, _, err := q.Start(r.ID, at.ID, at.Number, lease); err != nil {
					t.Fatal(err)
				}
				if _, _, ok, _, err := q.Take(r.ID, lease, LaneInteractive); err != nil || ok {
					t.Fatalf("Close passed a running retry: %v %v", ok, err)
				}
				if _, err := q.End(r.ID, at.ID, at.Number, Finish{Status: Finished}); err != nil {
					t.Fatal(err)
				}
				j, ca := take(t, q, r)
				if j.ID != closing.ID {
					t.Fatalf("took %s, want Close", j.ID)
				}
				endJobOf(t, q, r, ca)
				if got := state(t, q, retry.ID); got.State != Finished || got.CancelRequested {
					t.Fatalf("Close changed the completed retry: %+v", got)
				}
				return
			}
			j, ca := take(t, q, r)
			if j.ID != closing.ID {
				t.Fatalf("took %s, want Close during backoff", j.ID)
			}
			clock.add(time.Second)
			if _, _, ok, _, err := q.Take(r.ID, lease, LaneInteractive); err != nil || ok {
				t.Fatalf("retry passed a taken Close: %v %v", ok, err)
			}
			// Race End with Take at the exact due clock. Whichever write
			// wins, Take sees either the held Close or the cancelled retry.
			type answer struct {
				ok  bool
				err error
			}
			start := make(chan struct{})
			taken := make(chan answer, 1)
			ended := make(chan error, 1)
			go func() {
				<-start
				_, _, ok, _, err := q.Take(r.ID, lease, LaneInteractive)
				taken <- answer{ok, err}
			}()
			go func() {
				<-start
				_, err := q.End(r.ID, ca.ID, ca.Number, Finish{Status: Finished})
				ended <- err
			}()
			close(start)
			if err := <-ended; err != nil {
				t.Fatal(err)
			}
			if got := <-taken; got.err != nil || got.ok {
				t.Fatalf("retry escaped successful Close: %+v", got)
			}
			if got := state(t, q, retry.ID); got.State != Cancelled || got.Reason != ReasonWorkspaceClosed {
				t.Fatalf("retry after race: %+v", got)
			}
		})
	}
}

func TestCloseRetryCancellationRollsBackWithClose(t *testing.T) {
	q, _ := open(t)
	r := runner(t, q, 8)
	retry := pendingCloseRetry(t, q, r, "ws_a", "s_a")
	action := closeRetryAction(t, q, KindClose, "ws_a")
	_, at := take(t, q, r)
	if _, err := q.db.Exec(`CREATE TRIGGER fail_retry_stop BEFORE UPDATE ON jobs
		WHEN NEW.reason = 'workspace_closed' BEGIN SELECT RAISE(ABORT, 'test write failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := q.End(r.ID, at.ID, at.Number, Finish{Status: Finished}); err == nil {
		t.Fatal("injected write failure was ignored")
	}
	if got := state(t, q, action.ID); got.State != Taken || got.Ended != nil {
		t.Fatalf("Close committed without cancelling its retry: %+v", got)
	}
	if got := state(t, q, retry.ID); got.State != Queued || got.Ended != nil {
		t.Fatalf("rollback lost pending retry: %+v", got)
	}
	if _, err := q.db.Exec(`DROP TRIGGER fail_retry_stop`); err != nil {
		t.Fatal(err)
	}
	if _, err := q.End(r.ID, at.ID, at.Number, Finish{Status: Finished}); err != nil {
		t.Fatal(err)
	}
	if got := state(t, q, retry.ID); got.State != Cancelled {
		t.Fatalf("retry after successful finish retry: %+v", got)
	}
}

func TestCloseRetryScopeAndLegacyWorkspace(t *testing.T) {
	q, _ := open(t)
	r := runner(t, q, 8)
	retry := pendingCloseRetry(t, q, r, "", "s_legacy")
	// The same workspace spelling in another team is not this person's
	// workspace. Use an actual failed turn in that team's queue.
	if _, err := q.db.Exec(`INSERT INTO teams(id, created) VALUES('other', 0)`); err != nil {
		t.Fatal(err)
	}
	r2, err := q.RegisterRunner("other", "r", nil, "other-token", &Capabilities{Wall: testWall()})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = q.Create("other", KindTurn, "", Spec{Harness: "claude", Workspace: "s_legacy", Session: "s_other"}, Links{})
	if err != nil {
		t.Fatal(err)
	}
	_, a2 := take(t, q, r2)
	if _, err := q.End(r2.ID, a2.ID, a2.Number, Finish{Status: Failed, Unreached: true}); err != nil {
		t.Fatal(err)
	}
	closeRetryAction(t, q, KindClose, "s_legacy")
	_, ca := take(t, q, r)
	endJobOf(t, q, r, ca)
	if got := state(t, q, retry.ID); got.State != Cancelled || got.Reason != ReasonWorkspaceClosed {
		t.Fatalf("legacy workspace retry not stopped: %+v", got)
	}
	waiting, err := q.Waiting("other")
	if err != nil || len(waiting) != 1 || waiting[0].State != Queued || waiting[0].Links.Retry == nil {
		t.Fatalf("other team's retry changed: %+v %v", waiting, err)
	}
}

func TestCloseStopsContinuationOfAnActiveRetryThatFails(t *testing.T) {
	q, clock := open(t)
	q.SetRetry(RetryPolicy{First: time.Second, Most: time.Second, Tries: 2})
	r := runner(t, q, 8)
	retry := pendingCloseRetry(t, q, r, "ws_a", "s_a")
	clock.add(time.Second)
	j, at := take(t, q, r)
	if j.ID != retry.ID {
		t.Fatal("retry was not taken")
	}
	closing := closeRetryAction(t, q, KindClose, "ws_a")
	if _, err := q.End(r.ID, at.ID, at.Number, Finish{Status: Failed, Unreached: true}); err != nil {
		t.Fatal(err)
	}
	j, ca := take(t, q, r)
	if j.ID != closing.ID {
		t.Fatal("Close did not keep its place ahead of the new backoff")
	}
	endJobOf(t, q, r, ca)
	all, err := q.jobsWhere(`SELECT ` + jobCols + ` FROM jobs WHERE json_extract(links, '$.retry.try') = 2`)
	if err != nil || len(all) != 1 || all[0].State != Cancelled || all[0].Reason != ReasonWorkspaceClosed {
		t.Fatalf("retry made by active failure escaped Close: %+v %v", all, err)
	}
}
