package store

// Fork-only probe for #128, not part of the patch. On the stores of
// holds_bench_test.go it compares three index choices for a session's holds:
// the existing indexes only, events_session_kind (session, kind), and a
// partial index of the run events alone. It logs each query's plan and each
// index's size and build time, and times the session's hold lookup and the
// events API's page of a session's kinds, which the new index could change.
//
//	AGENTBUS_HOLDS_PROBE=1 go test ./store -run TestHoldsProbe -v
//	go test ./store -run '^$' -bench Probe -benchmem -count 6

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/staysup/agentbus/event"
)

type probeIndex struct{ name, ddl string }

var probeIndexes = []probeIndex{
	{"existing", ``},
	{"session_kind", `CREATE INDEX events_session_kind ON events(session, kind)`},
	{"partial", `CREATE INDEX events_session_runs ON events(session, seq) WHERE kind IN ('run.started', 'run.ended')`},
}

// useIndex leaves the store with its existing indexes and ix.
func useIndex(tb testing.TB, s *Store, ix probeIndex) time.Duration {
	tb.Helper()
	for _, q := range []string{`DROP INDEX IF EXISTS events_session_kind`, `DROP INDEX IF EXISTS events_session_runs`} {
		if _, err := s.w.Exec(q); err != nil {
			tb.Fatal(err)
		}
	}
	if ix.ddl == "" {
		return 0
	}
	start := time.Now()
	if _, err := s.w.Exec(ix.ddl); err != nil {
		tb.Fatal(err)
	}
	return time.Since(start)
}

var probeQueries = []struct {
	name, sql string
	args      []any
}{
	{"OpenHolds (sweep, snapshot, start)", openHoldsWhere(`seq <= ?`), []any{1}},
	{"openHoldsOfSession (next turn)", openHoldsWhere(`session = ? AND seq <= ?`), []any{"s", 1}},
	{"Continuation: latest agent", `SELECT data FROM events WHERE session = ?1 AND ` + agentFrom + ` ORDER BY seq DESC LIMIT 1`, []any{"s"}},
	{"Continuation: resume_id", `SELECT json_extract(data, '$.resume_id') FROM events
		WHERE session = ?1 AND kind = 'run.ended' AND json_extract(data, '$.resume_id') IS NOT NULL
		ORDER BY seq DESC LIMIT 1`, []any{"s"}},
	{"Page: one kind", `SELECT seq, kind, data FROM events WHERE session = ? AND kind IN (?) AND seq > ? ORDER BY seq LIMIT ?`, []any{"s", "k", 0, 101}},
	{"Page: two kinds", `SELECT seq, kind, data FROM events WHERE session = ? AND kind IN (?,?) AND seq > ? ORDER BY seq LIMIT ?`, []any{"s", "k", "l", 0, 101}},
	{"SessionTurns", `SELECT turn FROM events WHERE session = ? AND kind = 'turn.started' AND turn <> ''
		ORDER BY seq DESC`, []any{"s"}},
	{"SessionWorkspace", `SELECT json_extract(data, '$.workspace'), json_extract(data, '$.title') FROM events
		WHERE kind = ? AND session = ? ORDER BY seq LIMIT 1`, []any{"session.created", "s"}},
}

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
		plan = append(plan, detail)
	}
	return strings.Join(plan, "; ")
}

// indexSizes is each events index's bytes, from dbstat, and the pages in use.
func indexSizes(tb testing.TB, s *Store) string {
	tb.Helper()
	var used, size int64
	if err := s.r.QueryRow(`SELECT (SELECT page_count FROM pragma_page_count()) - (SELECT freelist_count FROM pragma_freelist_count()),
		(SELECT page_size FROM pragma_page_size())`).Scan(&used, &size); err != nil {
		tb.Fatal(err)
	}
	out := fmt.Sprintf("pages in use %.1f MB", float64(used*size)/1e6)
	rows, err := s.r.Query(`SELECT name, SUM(pgsize) FROM dbstat WHERE name LIKE 'events%' GROUP BY name ORDER BY name`)
	if err != nil {
		return out + "; dbstat unavailable"
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var n int64
		if err := rows.Scan(&name, &n); err != nil {
			tb.Fatal(err)
		}
		out += fmt.Sprintf("; %s %.2f MB", name, float64(n)/1e6)
	}
	return out
}

func TestHoldsProbe(t *testing.T) {
	if os.Getenv("AGENTBUS_HOLDS_PROBE") == "" {
		t.Skip("AGENTBUS_HOLDS_PROBE is not set")
	}
	for _, w := range []struct{ turns, inner int }{{10_000, 0}, {50_000, 0}, {10_000, 50_000}} {
		s := seedHolds(t, w.turns, w.inner)
		var events, target int
		if err := s.r.QueryRow(`SELECT COUNT(*), SUM(session = ?) FROM events`, benchTarget).Scan(&events, &target); err != nil {
			t.Fatal(err)
		}
		t.Logf("== turns=%d inner=%d: %d events, %d in the target session", w.turns, w.inner, events, target)
		for _, ix := range probeIndexes {
			took := useIndex(t, s, ix)
			t.Logf("-- index=%s: built in %v; %s", ix.name, took.Round(time.Millisecond), indexSizes(t, s))
			for _, q := range probeQueries {
				t.Logf("   %-36s %s", q.name, queryPlan(t, s, q.sql, q.args...))
			}
			holds, err := s.openHoldsOfSession(benchTarget, s.Last())
			if want := (OpenHold{Session: benchTarget, Hold: "h_trn_open", Turn: "trn_open"}); err != nil || len(holds) != 1 || holds[0] != want {
				t.Fatalf("index=%s: session holds %+v err %v, want %+v", ix.name, holds, err, want)
			}
		}
	}
}

// BenchmarkProbeSessionHolds is the next turn's hold lookup alone, under each
// index choice, on one store per workload.
func BenchmarkProbeSessionHolds(b *testing.B) {
	for _, w := range holdsWorkloads {
		b.Run(fmt.Sprintf("turns=%d/inner=%d", w.turns, w.inner), func(b *testing.B) {
			s := seedHolds(b, w.turns, w.inner)
			for _, ix := range probeIndexes {
				useIndex(b, s, ix)
				b.Run("index="+ix.name, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						if holds, err := s.openHoldsOfSession(benchTarget, s.Last()); err != nil || len(holds) != 1 {
							b.Fatalf("session holds %+v err %v, want one", holds, err)
						}
					}
				})
			}
		})
	}
}

// BenchmarkProbePage is GET /api/v0/events?session=&kind=, the first page of
// 100, in a session of 50k model calls: the query an index on (session, kind)
// may take over from events_session.
func BenchmarkProbePage(b *testing.B) {
	s := seedHolds(b, 10_000, 50_000)
	for _, ix := range probeIndexes {
		useIndex(b, s, ix)
		for _, kinds := range [][]string{{string(event.RunEnded)}, {string(event.ModelRequested)},
			{string(event.ModelRequested), string(event.RunEnded)}} {
			b.Run(fmt.Sprintf("index=%s/kinds=%s", ix.name, strings.Join(kinds, "+")), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if recs, _, err := s.Page(0, Filter{Session: benchTarget, Only: true, Kinds: kinds}, 100, PageBytes); err != nil || len(recs) == 0 {
						b.Fatalf("page %d err %v", len(recs), err)
					}
				}
			})
		}
	}
}

// BenchmarkProbeAppend is one model call stored, under each index choice.
func BenchmarkProbeAppend(b *testing.B) {
	for _, ix := range probeIndexes {
		b.Run("index="+ix.name, func(b *testing.B) {
			s := seedHolds(b, 10_000, 0)
			useIndex(b, s, ix)
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := s.Append(event.Event{ID: "evt_b", Kind: event.ModelRequested, Session: benchTarget, Turn: "trn_open", Time: t0}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
