package queue

// Diagnostics for StaysUp/agentbus#219, run against upstream main 8c6a983 on
// a fork-only branch; not for merging. The first test is Muhammad Umar
// Farooq's (umar418) reproduction from #219, written against 98c9545. Since
// then RegisterWatchOn takes a report (OnReportDone, OnReportEvery); the only
// change to his test is that argument, and a subtest per report.

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// Every ask_agent, review_turn and run_command opens a session, and opening it
// registers an on over it for the opener (api.reportToOpener). Nothing ever
// removes that on. Control's tick (FireWatchOns, once a second) must not cost
// more for each session an agent ever opened: an idle tick reads the record
// once, and one turn that ends is one read and one write, whatever the number
// of ons that do not watch its session.
func TestWatchOnsCostDoesNotGrowWithEverySessionEverOpened(t *testing.T) {
	for _, report := range []string{OnReportDone, OnReportEvery} {
		t.Run("report="+report, func(t *testing.T) {
			q, _ := open(t)
			r := runner(t, q, 5)
			record, last := endedRecord(t, q)
			reads := 0
			read := func(kind string, after int64, limit int) ([]RecordEvent, error) {
				reads++
				return record(kind, after, limit)
			}
			coord := job(t, q, "")
			_, ca := take(t, q, r)
			if _, _, err := q.Start(r.ID, ca.ID, ca.Number, lease); err != nil {
				t.Fatal(err)
			}
			// What 200 asks leave behind: 200 sessions, each with its standing on.
			const opened = 200
			for i := range opened {
				s := fmt.Sprintf("asked%04d", i)
				if _, err := q.RegisterWatchOn(DefaultTeam, OnTurnCompleted, OnFilter{Session: s}, coord.Session, report, "session/"+s,
					Maker{Session: coord.Session, Turn: coord.Turn}, &testLimits, last()); err != nil {
					t.Fatal(err)
				}
			}
			fire := func() {
				t.Helper()
				if _, err := q.FireWatchOns(DefaultTeam, read, nil, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			writes := func() int64 {
				t.Helper()
				var n int64
				if err := q.db.QueryRow(`SELECT total_changes()`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}

			// An idle tick: nothing ended.
			reads = 0
			fire()
			t.Logf("an idle tick with %d standing ons read the record %d times", opened, reads)
			if reads > 2 {
				t.Errorf("an idle tick read the record %d times for %d standing ons, want it not to grow with them", reads, opened)
			}

			// One turn of a session none of them watches ends.
			other := job(t, q, "")
			runEnd(t, q, r, other)
			reads = 0
			before := writes()
			start := time.Now()
			fire()
			took := time.Since(start)
			rows := writes() - before
			t.Logf("one turn that no on watches ended: %d record reads, %d rows written to jobs.db, %s", reads, rows, took.Round(time.Millisecond))
			if rows > 2 {
				t.Errorf("one turn's end wrote %d rows for %d standing ons that do not watch its session, want it not to grow with them", rows, opened)
			}
		})
	}
}

// counted wraps a RecordReader, counting its calls and the time spent in it,
// so a sweep's time can be told apart from the test record's own.
type counted struct {
	reads int
	spent time.Duration
}

func (c *counted) wrap(read RecordReader) RecordReader {
	return func(kind string, after int64, limit int) ([]RecordEvent, error) {
		c.reads++
		start := time.Now()
		evs, err := read(kind, after, limit)
		c.spent += time.Since(start)
		return evs, err
	}
}

// standing sets q up as the reproduction does: a coordinator's turn running,
// and n standing ons into it over sessions that never run here, each made as
// reportToOpener makes one.
func standing(t *testing.T, n int, report string) (*Queue, Runner, Job, RecordReader, func() int64) {
	t.Helper()
	q, _ := open(t)
	r := runner(t, q, 5)
	record, last := endedRecord(t, q)
	coord := job(t, q, "")
	_, ca := take(t, q, r)
	if _, _, err := q.Start(r.ID, ca.ID, ca.Number, lease); err != nil {
		t.Fatal(err)
	}
	for i := range n {
		s := fmt.Sprintf("asked%04d", i)
		if _, err := q.RegisterWatchOn(DefaultTeam, OnTurnCompleted, OnFilter{Session: s}, coord.Session, report, "session/"+s,
			Maker{Session: coord.Session, Turn: coord.Turn}, &testLimits, last()); err != nil {
			t.Fatal(err)
		}
	}
	return q, r, coord, record, last
}

// totalChanges is the rows written on the queue's one connection so far.
func totalChanges(t *testing.T, q *Queue) int64 {
	t.Helper()
	var n int64
	if err := q.db.QueryRow(`SELECT total_changes()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// cursorOf is on id's cursor.
func cursorOf(t *testing.T, q *Queue, id string) int64 {
	t.Helper()
	var c int64
	if err := q.db.QueryRow(`SELECT COALESCE(cursor, 0) FROM ons WHERE id = ?`, id).Scan(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

// sweep is one measured FireWatchOns.
type sweep struct {
	reads      int
	rows       int64
	took, side time.Duration // side: took less the time in the reader
}

func measure(t *testing.T, q *Queue, record RecordReader) sweep {
	t.Helper()
	c := &counted{}
	read := c.wrap(record)
	before := totalChanges(t, q)
	start := time.Now()
	if _, err := q.FireWatchOns(DefaultTeam, read, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	return sweep{reads: c.reads, rows: totalChanges(t, q) - before, took: took, side: took - c.spent}
}

// spread is median p10 p90 min max of ds.
func spread(ds []time.Duration) string {
	s := slices.Clone(ds)
	slices.Sort(s)
	at := func(p float64) time.Duration { return s[int(p*float64(len(s)-1))] }
	r := func(d time.Duration) string { return fmt.Sprintf("%.3fms", float64(d)/float64(time.Millisecond)) }
	return fmt.Sprintf("median=%s p10=%s p90=%s min=%s max=%s", r(at(0.5)), r(at(0.1)), r(at(0.9)), r(s[0]), r(s[len(s)-1]))
}

// reportCell logs one cell and checks its counts did not vary between reps.
func reportCell(t *testing.T, n int, report, phase string, sw []sweep) {
	t.Helper()
	var took, side []time.Duration
	for _, s := range sw {
		took = append(took, s.took)
		side = append(side, s.side)
		if s.reads != sw[0].reads || s.rows != sw[0].rows {
			t.Errorf("n=%d report=%s phase=%s: counts vary between reps: %+v", n, report, phase, sw)
			break
		}
	}
	t.Logf("ISSUE219 measure n=%d report=%s phase=%s reps=%d reads=%d rows=%d elapsed %s | less-reader %s",
		n, report, phase, len(sw), sw[0].reads, sw[0].rows, spread(took), spread(side))
}

// What one sweep costs, as the number of standing ons grows: an idle sweep,
// and a sweep after one turn no on watches ended. Measurement only.
func TestIssue219Measure(t *testing.T) {
	const reps = 15
	for _, report := range []string{OnReportDone, OnReportEvery} {
		for _, n := range []int{1, 20, 200, 1000} {
			t.Run(fmt.Sprintf("report=%s/n=%d", report, n), func(t *testing.T) {
				q, r, _, record, _ := standing(t, n, report)
				measure(t, q, record) // warm up
				var idle, ended []sweep
				for range reps {
					idle = append(idle, measure(t, q, record))
				}
				for range reps {
					runEnd(t, q, r, job(t, q, ""))
					ended = append(ended, measure(t, q, record))
				}
				reportCell(t, n, report, "idle", idle)
				reportCell(t, n, report, "unrelated-end", ended)
			})
		}
	}
}

// The positive control: with 200 standing ons beside it, an opener's on over
// a session it asked hears that session's result exactly once, and later
// sweeps make no second delivery.
func TestIssue219PositiveControl(t *testing.T) {
	for _, report := range []string{OnReportDone, OnReportEvery} {
		t.Run("report="+report, func(t *testing.T) {
			q, r, coord, record, last := standing(t, 200, report)
			q.ReadReplyWith(func(session, turn string) (string, error) { return "reply of " + turn, nil })
			builder, err := askTurn(q, asked(coord.Session, coord.Turn, coord.Session, 1), "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := q.RegisterWatchOn(DefaultTeam, OnTurnCompleted, OnFilter{Session: builder.Session}, coord.Session, report, "",
				Maker{Session: coord.Session, Turn: coord.Turn}, &testLimits, last()); err != nil {
				t.Fatal(err)
			}
			check := func(what string, want int) {
				t.Helper()
				c := &counted{}
				n, err := q.FireWatchOns(DefaultTeam, c.wrap(record), nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				got := deliveriesOf(t, q, coord.Session)
				t.Logf("ISSUE219 control report=%s sweep=%q queued=%d results_in_opener=%d reads=%d", report, what, n, len(got), c.reads)
				if n != want || len(got) != 1 || got[0].Links.ResultOf == nil || got[0].Links.ResultOf.Turn != builder.Turn {
					t.Fatalf("%s: queued %d (want %d), the opener holds %d results (want exactly 1, of %s): %+v", what, n, want, len(got), builder.Turn, got)
				}
			}
			runEnd(t, q, r, builder)
			check("the watched session finished", 1)
			check("the next sweep", 0)
			runEnd(t, q, r, job(t, q, ""))
			check("a sweep after an unrelated turn ended", 0)
		})
	}
}

// Two ons more than a page of the record apart: an older one, behind, and a
// newer one made at the record's end, whose session then finishes. Today each
// on reads its own page from its own cursor, so the newer on's result goes out
// in the first sweep. The test also works out, from the same record, in which
// sweep that result would be read if a sweep read one page from the oldest
// cursor and fanned it out (the direction proposed in #219).
func TestIssue219MixedCursor(t *testing.T) {
	for _, report := range []string{OnReportDone, OnReportEvery} {
		for _, gap := range []int{201, 450} {
			t.Run(fmt.Sprintf("report=%s/gap=%d", report, gap), func(t *testing.T) {
				q, r, coord, record, last := standing(t, 0, report)
				q.ReadReplyWith(func(session, turn string) (string, error) { return "reply of " + turn, nil })
				maker := Maker{Session: coord.Session, Turn: coord.Turn}
				older, err := q.RegisterWatchOn(DefaultTeam, OnTurnCompleted, OnFilter{Session: "s_lagging"}, coord.Session, report, "", maker, &testLimits, last())
				if err != nil {
					t.Fatal(err)
				}
				// gap turns end with no sweep between: the older on falls behind.
				for range gap {
					runEnd(t, q, r, job(t, q, ""))
				}
				builder, err := askTurn(q, asked(coord.Session, coord.Turn, coord.Session, 1), "")
				if err != nil {
					t.Fatal(err)
				}
				newer, err := q.RegisterWatchOn(DefaultTeam, OnTurnCompleted, OnFilter{Session: builder.Session}, coord.Session, report, "", maker, &testLimits, last())
				if err != nil {
					t.Fatal(err)
				}
				runEnd(t, q, r, builder)
				oldC, newC := cursorOf(t, q, older.ID), cursorOf(t, q, newer.ID)
				if newC-oldC != int64(gap) {
					t.Fatalf("cursors %d and %d, want %d apart", oldC, newC, gap)
				}
				// One page from the oldest cursor per sweep: in which sweep is the
				// builder's turn.ended read?
				var seq int64
				oneFromOldest := 0
				for after := min(oldC, newC); seq == 0; {
					oneFromOldest++
					page, err := record("turn.ended", after, recordPage)
					if err != nil {
						t.Fatal(err)
					}
					if len(page) == 0 {
						t.Fatalf("the builder's turn %s is not on the record", builder.Turn)
					}
					if i := slices.IndexFunc(page, func(e RecordEvent) bool { return e.Turn == builder.Turn }); i >= 0 {
						seq = page[i].Seq
					}
					after = page[len(page)-1].Seq
				}
				// Today: one sweep.
				n, err := q.FireWatchOns(DefaultTeam, record, nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				got := deliveriesOf(t, q, coord.Session)
				oldAfter, newAfter := cursorOf(t, q, older.ID), cursorOf(t, q, newer.ID)
				today := "not delivered"
				if n == 1 && len(got) == 1 && got[0].Links.ResultOf != nil && got[0].Links.ResultOf.Turn == builder.Turn {
					today = "1"
				}
				t.Logf("ISSUE219 mixed report=%s gap=%d older_cursor=%d->%d newer_cursor=%d->%d builder_seq=%d today_sweeps=%s one_page_from_oldest_sweeps=%d",
					report, gap, oldC, oldAfter, newC, newAfter, seq, today, oneFromOldest)
				if today != "1" {
					t.Errorf("today's first sweep queued %d and the opener holds %d results, want the builder's one result", n, len(got))
				}
				if oldAfter != oldC+recordPage || newAfter != seq {
					t.Errorf("after one sweep the cursors are %d and %d, want %d (one page) and %d", oldAfter, newAfter, oldC+recordPage, seq)
				}
			})
		}
	}
}
