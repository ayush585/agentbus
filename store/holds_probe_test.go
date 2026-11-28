package store

// Fork-only probe for #128, not part of the patch. It is copied into each tree
// the workflow measures (the full (session, kind) index, and the partial index
// of a session's run events) and reads that tree's own schema and queries, on
// the stores of holds_bench_test.go: each query's plan with the driver go.mod
// pins, the session index's size, and what Continuation answers.
//
//	AGENTBUS_HOLDS_PROBE=1 go test ./store -run TestHoldsProbe -v

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/staysup/agentbus/event"
)

// continuationQuery is Continuation's query as store.go has it (the patch does
// not change it): the resume id and ResumeStale are its two run.ended lookups.
const continuationQuery = `WITH latest AS (SELECT data FROM events
				WHERE session = ?1 AND ` + agentFrom + ` ORDER BY seq DESC LIMIT 1)
		SELECT
			EXISTS(SELECT 1 FROM events WHERE session = ?1),
			EXISTS(SELECT 1 FROM events WHERE session = ?1 AND kind IN ('turn.started', 'run.started')),
			(SELECT json_extract(data, '$.agent') FROM latest),
			(SELECT json_extract(data, '$.folder') FROM latest),
			(SELECT json_extract(data, '$.folder_ref') FROM latest),
			(SELECT json_extract(data, '$.agent_id') FROM latest),
			(SELECT json_extract(data, '$.access') FROM latest),
			(SELECT json_extract(data, '$.key_env') FROM latest),
			(SELECT json_extract(data, '$.model') FROM latest),
			(SELECT json_extract(data, '$.resume_id') FROM events
				WHERE session = ?1 AND kind = 'run.ended' AND json_extract(data, '$.resume_id') IS NOT NULL
				ORDER BY seq DESC LIMIT 1),
			EXISTS(SELECT 1 FROM events t WHERE t.session = ?1 AND t.kind = 'turn.started'
				AND json_extract(t.data, '$.continuity') = 'transcript'
				AND t.seq > (SELECT seq FROM events WHERE session = ?1 AND kind = 'run.ended'
					AND json_extract(data, '$.resume_id') IS NOT NULL ORDER BY seq DESC LIMIT 1))`

// The holds query with either kind term, whichever the tree's builder uses.
const (
	holdsIn = `SELECT session, json_extract(data, '$.hold') AS hold, MAX(turn) FROM events
		WHERE %s AND kind IN ('run.started', 'run.ended')
		GROUP BY session, hold
		HAVING SUM(kind = 'run.started') > 0 AND SUM(kind = 'run.ended') = 0
		ORDER BY MIN(seq)`
	holdsOr = `SELECT session, json_extract(data, '$.hold') AS hold, MAX(turn) FROM events
		WHERE %s AND (kind = 'run.started' OR kind = 'run.ended')
		GROUP BY session, hold
		HAVING SUM(kind = 'run.started') > 0 AND SUM(kind = 'run.ended') = 0
		ORDER BY MIN(seq)`
)

func queryPlan(tb testing.TB, s *Store, q string, args ...any) string {
	tb.Helper()
	rows, err := s.r.Query(`EXPLAIN QUERY PLAN `+q, args...)
	if err != nil {
		tb.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			tb.Fatal(err)
		}
		plan = append(plan, fmt.Sprintf("%d<%d %s", id, parent, detail))
	}
	if err := rows.Err(); err != nil {
		tb.Fatal(err)
	}
	return strings.Join(plan, "; ")
}

// sessionIndex is the index of a session's run events the tree's schema makes.
func sessionIndex(tb testing.TB, s *Store) (name, sql string) {
	tb.Helper()
	if err := s.r.QueryRow(`SELECT name, sql FROM sqlite_master WHERE type = 'index'
		AND name IN ('events_session_kind', 'events_session_runs')`).Scan(&name, &sql); err != nil {
		tb.Fatalf("no session index in this tree: %v", err)
	}
	return name, sql
}

// indexBytes is the index's size from dbstat, and the pages in use.
func indexBytes(tb testing.TB, s *Store, name string) string {
	tb.Helper()
	var used, size int64
	if err := s.r.QueryRow(`SELECT (SELECT page_count FROM pragma_page_count()) - (SELECT freelist_count FROM pragma_freelist_count()),
		(SELECT page_size FROM pragma_page_size())`).Scan(&used, &size); err != nil {
		tb.Fatal(err)
	}
	var n int64
	if err := s.r.QueryRow(`SELECT SUM(pgsize) FROM dbstat WHERE name = ?`, name).Scan(&n); err != nil {
		return fmt.Sprintf("pages in use %.1f MB; dbstat unavailable", float64(used*size)/1e6)
	}
	return fmt.Sprintf("pages in use %.1f MB; %s %.2f MB", float64(used*size)/1e6, name, float64(n)/1e6)
}

func TestHoldsProbe(t *testing.T) {
	if os.Getenv("AGENTBUS_HOLDS_PROBE") == "" {
		t.Skip("AGENTBUS_HOLDS_PROBE is not set")
	}
	for _, w := range []struct{ turns, inner int }{{50_000, 0}, {10_000, 50_000}} {
		s := seedHolds(t, w.turns, w.inner)
		ix, ddl := sessionIndex(t, s)
		t.Logf("== turns=%d inner=%d: %s; %s", w.turns, w.inner, strings.Join(strings.Fields(ddl), " "), indexBytes(t, s, ix))

		plan := func(name, want, q string, args ...any) {
			got := queryPlan(t, s, q, args...)
			t.Logf("   %-34s %s", name, got)
			if want != "" && !strings.Contains(got, want) {
				t.Errorf("%s: plan %q, want %q", name, got, want)
			}
		}
		plan("OpenHolds (sweep, snapshot, start)", "USING INDEX events_kind (kind=? AND seq<?)", openHoldsWhere(`seq <= ?`), 1)
		plan("openHoldsOfSession (next turn)", "USING INDEX "+ix+" (session=? AND kind=?", openHoldsWhere(`session = ? AND seq <= ?`), "s", 1)
		plan("  the same, kind IN", "", fmt.Sprintf(holdsIn, `session = ? AND seq <= ?`), "s", 1)
		plan("  the same, kind = OR kind =", "", fmt.Sprintf(holdsOr, `session = ? AND seq <= ?`), "s", 1)
		plan("  OpenHolds, kind IN", "", fmt.Sprintf(holdsIn, `seq <= ?`), 1)
		plan("  OpenHolds, kind = OR kind =", "", fmt.Sprintf(holdsOr, `seq <= ?`), 1)
		got := queryPlan(t, s, continuationQuery, "s")
		t.Logf("   %-34s %s", "Continuation", got)
		if n := strings.Count(got, "USING INDEX "+ix+" (session=? AND kind=?)"); n < 2 {
			t.Errorf("Continuation: %d searches of %s, want its two run.ended lookups: %s", n, ix, got)
		}
		plan("Page: one kind", "", `SELECT seq, kind, data FROM events WHERE session = ? AND kind IN (?) AND seq > ? ORDER BY seq LIMIT ?`, "s", "k", 0, 101)
		plan("Page: two kinds", "", `SELECT seq, kind, data FROM events WHERE session = ? AND kind IN (?,?) AND seq > ? ORDER BY seq LIMIT ?`, "s", "k", "l", 0, 101)

		// What a next turn reads, as the record moves: the open hold with the
		// last completed turn's resume id; a transcript turn after it, which
		// makes that id stale; the hold closed with a new id.
		check := func(when string, open bool, resume string, stale bool) {
			c, err := s.Continuation(benchTarget)
			if err != nil || c.Open != open || c.ResumeID != resume || c.ResumeStale != stale || c.Harness != "claude" {
				t.Errorf("%s: continuation %+v err %v, want open %v, resume_id %q, stale %v", when, c, err, open, resume, stale)
			}
		}
		check("seeded", true, "r_trn_t0049", false)
		mustAppend(t, s, event.Event{ID: "evt_probe_1", Kind: event.TurnStarted, Session: benchTarget, Turn: "trn_next", Harness: "claude", Continuity: "transcript", Time: t0})
		check("after a transcript turn", true, "r_trn_t0049", true)
		mustAppend(t, s, event.Event{ID: "evt_probe_2", Kind: event.RunEnded, Session: benchTarget, Turn: "trn_open", Hold: "h_trn_open", ResumeID: "r_trn_open", Time: t0})
		check("after the hold closed", false, "r_trn_open", false)
	}
}
