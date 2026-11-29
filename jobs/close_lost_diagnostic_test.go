package jobs

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/staysup/agentbus/event"
	"github.com/staysup/agentbus/queue"
	"github.com/staysup/agentbus/store"
)

const closeLostDiagnosticToken = "close-lost-test-runner"

func closeLostDiagnosticQueue(t testing.TB, path string, now func() time.Time) *queue.Queue {
	t.Helper()
	q, err := queue.Open(path, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Close() })
	return q
}

func closeLostDiagnosticStore(t testing.TB, path string) *store.Store {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func closeLostDiagnosticAttempt(t testing.TB, q *queue.Queue) (queue.Job, queue.Attempt, queue.Runner) {
	t.Helper()
	rn, err := q.RegisterRunner(queue.DefaultTeam, "close-lost", nil, 1, queue.HashToken(closeLostDiagnosticToken), nil)
	if err != nil {
		t.Fatal(err)
	}
	makeSpec := queue.Spec{Harness: "claude", Folder: "/x", Prompt: "hi"}
	if _, _, err := q.Create(queue.DefaultTeam, queue.KindTurn, "", makeSpec, queue.Links{}); err != nil {
		t.Fatal(err)
	}
	j, a, ok, _, err := q.Take(rn.ID, time.Minute, queue.LaneInteractive)
	if err != nil || !ok {
		t.Fatalf("take: %v %v", ok, err)
	}
	if _, cancel, err := q.Start(rn.ID, a.ID, a.Number, time.Minute); err != nil || cancel {
		t.Fatalf("start: cancel=%v err=%v", cancel, err)
	}
	return j, a, rn
}

type closeLostLateRecord struct {
	*store.Store
	beforeRunStarted func() error
}

func (r closeLostLateRecord) AppendOnce(e event.Event) (bool, error) {
	if e.Kind == event.RunStarted {
		if err := r.beforeRunStarted(); err != nil {
			return false, err
		}
	}
	return r.Store.AppendOnce(e)
}

// /record has already passed Current when its append begins. That request
// can still put a run.started on the record after the lease expires and
// after a sweep finds nothing to close. The following sweep must see it.
func TestCloseLostAfterAdmittedRecord(t *testing.T) {
	for _, mode := range []string{"same_store", "reopened_store"} {
		t.Run(mode, func(t *testing.T) {
			now := time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)
			dir := t.TempDir()
			q := closeLostDiagnosticQueue(t, filepath.Join(dir, "jobs.db"), func() time.Time { return now })
			eventsPath := filepath.Join(dir, "events.db")
			st := closeLostDiagnosticStore(t, eventsPath)
			j, a, _ := closeLostDiagnosticAttempt(t, q)
			swept := false
			rec := closeLostLateRecord{
				Store: st,
				beforeRunStarted: func() error {
					now = now.Add(2 * time.Minute)
					if n, err := q.Sweep(); err != nil || n != 1 {
						return fmt.Errorf("expire attempt: got %d, want 1: %v", n, err)
					}
					if n, err := CloseLost(q, st, now); err != nil || n != 0 {
						return fmt.Errorf("close lost before the batch writes: got %d, want 0: %v", n, err)
					}
					swept = true
					return nil
				},
			}
			s, err := New(Config{Queue: q, Token: mainTok, EnrollToken: enrollTok, Record: rec})
			if err != nil {
				t.Fatal(err)
			}
			const hold = "hold_late_start"
			raw, err := json.Marshal(event.Event{
				ID: "evt_late_start", Kind: event.RunStarted, Time: now,
				Session: j.Session, Turn: j.Turn, Hold: hold,
			})
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(RecordBatch{Number: a.Number, Events: []json.RawMessage{raw}})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v0/runner/attempts/"+a.ID+"/record", bytes.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+closeLostDiagnosticToken)
			res := httptest.NewRecorder()
			s.ServeHTTP(res, req)
			var ack RecordAck
			if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &ack) != nil || ack.Stored != 1 || !swept {
				t.Fatalf("record after lease expiry: status=%d swept=%v body=%s", res.Code, swept, res.Body)
			}
			holds, err := st.OpenHolds(st.Last())
			if err != nil || len(holds) != 1 || holds[0].Hold != hold {
				t.Fatalf("late batch did not open its hold: %+v %v", holds, err)
			}
			if mode == "reopened_store" {
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
				st = closeLostDiagnosticStore(t, eventsPath)
			}
			if n, err := CloseLost(q, st, now); err != nil || n != 1 {
				t.Fatalf("close late hold: got %d, want 1: %v", n, err)
			}
			if n, err := CloseLost(q, st, now); err != nil || n != 0 {
				t.Fatalf("close late hold again: got %d, want 0: %v", n, err)
			}
			c, err := st.Continuation(j.Session)
			if err != nil || c.Open {
				t.Fatalf("session still open: %+v %v", c, err)
			}
			recs, err := st.After(0, store.Filter{Session: j.Session, Only: true}, 100)
			if err != nil || len(recs) != 2 || recs[0].Kind != event.RunStarted || recs[1].Kind != event.RunEnded {
				t.Fatalf("want one start and one end: %+v %v", recs, err)
			}
			var end event.Event
			if err := json.Unmarshal(recs[1].Data, &end); err != nil {
				t.Fatal(err)
			}
			if end.Hold != hold || end.Turn != j.Turn || !end.Unsettled || end.Error != RunnerLostText {
				t.Fatalf("wrong run.ended: %+v", end)
			}
		})
	}
}

// seedCloseLostHistory bypasses the append path only for completed fixture
// turns. The timed sweep uses the normal event store and queue on disk.
func seedCloseLostHistory(b *testing.B, path, hot string, turns int, oneSession bool, now time.Time) {
	b.Helper()
	st := closeLostDiagnosticStore(b, path)
	if err := st.Close(); err != nil {
		b.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare("INSERT INTO events(seq, session, turn, kind, time, client, data) VALUES(?, ?, ?, ?, ?, ?, ?)")
	if err != nil {
		b.Fatal(err)
	}
	defer stmt.Close()

	var seq int64
	for i := range turns {
		session := hot
		if !oneSession {
			session = fmt.Sprintf("ses_bench_%06d", i/10)
		}
		turn := fmt.Sprintf("trn_bench_%08d", i)
		for _, kind := range []event.Kind{event.TurnStarted, event.RunStarted, event.ModelRequested, event.RunEnded} {
			seq++
			e := event.Event{
				ID: fmt.Sprintf("evt_%016x", seq), Seq: seq, Kind: kind, Time: now,
				Session: session, Turn: turn, Harness: "claude",
			}
			if kind == event.RunStarted || kind == event.RunEnded {
				e.Hold = "hold_" + turn
			}
			raw, err := json.Marshal(e)
			if err != nil {
				b.Fatal(err)
			}
			if _, err := stmt.Exec(e.Seq, e.Session, e.Turn, string(e.Kind), e.Time.UnixNano(), e.Client, string(raw)); err != nil {
				b.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
}

func seedCloseLostAttempts(b *testing.B, path, runner string, count int, now time.Time) {
	b.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	t := now.Add(-time.Hour).UnixNano()
	for i := range count {
		job, turn := fmt.Sprintf("job_bench_%08d", i), fmt.Sprintf("trn_bench_%08d", i)
		if _, err := tx.Exec("INSERT INTO jobs(id, team, kind, state, request_hash, spec, links, turn, created, updated, ended) VALUES(?, ?, 'turn', 'failed', '', '{}', '{}', ?, ?, ?, ?)",
			job, queue.DefaultTeam, turn, t, t, t); err != nil {
			b.Fatal(err)
		}
		if _, err := tx.Exec("INSERT INTO attempts(id, job, number, runner, state, lease_until, taken, started, ended) VALUES(?, ?, 1, ?, 'lost', ?, ?, ?, ?)",
			"att_"+job, job, runner, t, t, t, t); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkCloseLostSweep(b *testing.B) {
	for _, c := range []struct {
		name       string
		turns      int
		active     bool
		oneSession bool
		lost       int
	}{
		{name: "idle_10k", turns: 10_000},
		{name: "idle_50k", turns: 50_000},
		{name: "idle_100k", turns: 100_000},
		{name: "active_50k", turns: 50_000, active: true},
		{name: "active_50k_one_session", turns: 50_000, active: true, oneSession: true},
		{name: "active_50k_with_5k_lost", turns: 50_000, active: true, lost: 5_000},
	} {
		b.Run(c.name, func(b *testing.B) {
			now := time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)
			dir := b.TempDir()
			queuePath := filepath.Join(dir, "jobs.db")
			q := closeLostDiagnosticQueue(b, queuePath, func() time.Time { return now })
			hot := "ses_bench_hot"
			var j queue.Job
			if c.active {
				job, _, rn := closeLostDiagnosticAttempt(b, q)
				j, hot = job, job.Session
				if c.lost > 0 {
					seedCloseLostAttempts(b, queuePath, rn.ID, c.lost, now)
				}
			}
			path := filepath.Join(dir, "events.db")
			seedCloseLostHistory(b, path, hot, c.turns, c.oneSession, now)
			st := closeLostDiagnosticStore(b, path)
			if c.active {
				_, stored, err := st.Append(event.Event{
					ID: "evt_active", Kind: event.RunStarted, Time: now,
					Session: j.Session, Turn: j.Turn, Hold: "hold_active",
				})
				if err != nil || !stored {
					b.Fatalf("seed live hold: stored=%v err=%v", stored, err)
				}
			}
			if n, err := CloseLost(q, st, now); err != nil || n != 0 {
				b.Fatalf("warm-up: closed=%d err=%v", n, err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if n, err := CloseLost(q, st, now); err != nil || n != 0 {
					b.Fatalf("sweep: closed=%d err=%v", n, err)
				}
			}
		})
	}
}

// closeLostBenchStore is a store of turns of history, closed, beside an empty
// queue, swept once: the warm-up a running control has already done.
func closeLostBenchStore(b *testing.B, turns int, oneSession bool) (*queue.Queue, *store.Store, string, time.Time) {
	b.Helper()
	now := time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)
	dir := b.TempDir()
	q := closeLostDiagnosticQueue(b, filepath.Join(dir, "jobs.db"), func() time.Time { return now })
	path := filepath.Join(dir, "events.db")
	seedCloseLostHistory(b, path, "ses_bench_hot", turns, oneSession, now)
	st := closeLostDiagnosticStore(b, path)
	if n, err := CloseLost(q, st, now); err != nil || n != 0 {
		b.Fatalf("warm-up: closed=%d err=%v", n, err)
	}
	return q, st, path, now
}

// closeLostBenchRun stores a run's events the way a runner's /record does.
func closeLostBenchRun(b *testing.B, st *store.Store, session string, i int, now time.Time, kinds ...event.Kind) {
	b.Helper()
	turn, hold := fmt.Sprintf("trn_new_%08d", i), fmt.Sprintf("hold_new_%08d", i)
	for _, kind := range kinds {
		e := event.Event{ID: fmt.Sprintf("evt_new_%08d_%s", i, kind), Kind: kind, Time: now,
			Session: session, Turn: turn, Harness: "claude"}
		if kind == event.RunStarted || kind == event.RunEnded {
			e.Hold = hold
		}
		if stored, err := st.AppendOnce(e); err != nil || !stored {
			b.Fatalf("append %s: stored=%v err=%v", kind, stored, err)
		}
	}
}

// One turn's run as the sweep sees it: its run.started and a model call
// stored since the sweep before, a sweep, its run.ended, a sweep. An op is
// the two sweeps; the appends are not timed.
func BenchmarkCloseLostNewRun(b *testing.B) {
	for _, c := range []struct {
		name       string
		turns      int
		oneSession bool
	}{
		{name: "50k", turns: 50_000},
		{name: "100k", turns: 100_000},
		{name: "50k_one_session", turns: 50_000, oneSession: true},
	} {
		b.Run(c.name, func(b *testing.B) {
			q, st, _, now := closeLostBenchStore(b, c.turns, c.oneSession)
			session := "ses_bench_000000"
			if c.oneSession {
				session = "ses_bench_hot"
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				b.StopTimer()
				closeLostBenchRun(b, st, session, i, now, event.RunStarted, event.ModelRequested)
				b.StartTimer()
				if n, err := CloseLost(q, st, now); err != nil || n != 0 {
					b.Fatalf("sweep after run.started: closed=%d err=%v", n, err)
				}
				b.StopTimer()
				closeLostBenchRun(b, st, session, i, now, event.RunEnded)
				b.StartTimer()
				if n, err := CloseLost(q, st, now); err != nil || n != 0 {
					b.Fatalf("sweep after run.ended: closed=%d err=%v", n, err)
				}
			}
		})
	}
}

// The first sweep after control opens its store again.
func BenchmarkCloseLostCold(b *testing.B) {
	for _, c := range []struct {
		name  string
		turns int
	}{
		{name: "50k", turns: 50_000},
		{name: "100k", turns: 100_000},
	} {
		b.Run(c.name, func(b *testing.B) {
			q, st, path, now := closeLostBenchStore(b, c.turns, false)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				b.StopTimer()
				if err := st.Close(); err != nil {
					b.Fatal(err)
				}
				st = closeLostDiagnosticStore(b, path)
				b.StartTimer()
				if n, err := CloseLost(q, st, now); err != nil || n != 0 {
					b.Fatalf("cold sweep: closed=%d err=%v", n, err)
				}
			}
		})
	}
}

// A run's three events as /record stores them, on a store the sweep has
// read: what the sweep's view costs an append, if anything.
func BenchmarkCloseLostAppend(b *testing.B) {
	_, st, _, now := closeLostBenchStore(b, 50_000, false)
	b.ReportAllocs()
	b.ResetTimer()
	for i := range b.N {
		closeLostBenchRun(b, st, "ses_bench_000000", i, now, event.RunStarted, event.ModelRequested, event.RunEnded)
	}
}
