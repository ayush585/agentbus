//go:build integration

package api

// Fork-only diagnostic for #125, not for upstream: the workflow copies this
// file into api/ of the instrumented tree only, and 125-hooks.patch calls it
// from deliverUntil. It reads the queue's and the record's databases on
// connections of its own, read-only, so the stack's own connections are not
// touched. Each poll it logs the chain's state when it changes, with the time
// since deliverUntil began; on a failure it dumps the tables, the fake agent's
// files and every goroutine, and says which link of the chain is missing:
// the asked turn's end, the queued result, the delivered turn in the session.

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/staysup/agentbus/store"
	_ "modernc.org/sqlite"
)

// diagAskDir is the fake agent's folder of the last askEnvWith.
var diagAskDir string

type diag125 struct {
	t             *testing.T
	e             *env
	session       string
	jobs, events  *sql.DB
	start, pollAt time.Time
	last          string
	polls         int
	slowest       time.Duration
	slowestAt     int
	changes       int
}

func diagOpen(t *testing.T, path string) *sql.DB {
	q := url.Values{}
	q.Add("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Logf("diag125: open %s: %v", path, err)
		return nil
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func newDiag125(t *testing.T, e *env, session string) *diag125 {
	dir := filepath.Dir(e.workdir)
	d := &diag125{t: t, e: e, session: session, start: time.Now(),
		jobs: diagOpen(t, filepath.Join(dir, "jobs.db")), events: diagOpen(t, filepath.Join(dir, "events.db"))}
	t.Logf("diag125: deliverUntil begins for %s", session)
	return d
}

// diagOne is a query's rows joined in one line, or the error.
func diagOne(db *sql.DB, query string, args ...any) string {
	if db == nil {
		return "(no db)"
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return "(" + err.Error() + ")"
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out []string
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return "(" + err.Error() + ")"
		}
		var f []string
		for _, v := range vals {
			if v.Valid {
				f = append(f, v.String)
			} else {
				f = append(f, "-")
			}
		}
		out = append(out, strings.Join(f, ":"))
	}
	if err := rows.Err(); err != nil {
		out = append(out, "("+err.Error()+")")
	}
	return "[" + strings.Join(out, " ") + "]"
}

// diagTable writes every row of query with its column names.
func diagTable(b *strings.Builder, db *sql.DB, name, query string) {
	fmt.Fprintf(b, "-- %s\n", name)
	if db == nil {
		b.WriteString("(no db)\n")
		return
	}
	rows, err := db.Query(query)
	if err != nil {
		fmt.Fprintf(b, "(%v)\n", err)
		return
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	b.WriteString(strings.Join(cols, " | ") + "\n")
	for rows.Next() {
		vals := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			fmt.Fprintf(b, "(%v)\n", err)
			return
		}
		var f []string
		for _, v := range vals {
			if v.Valid {
				f = append(f, v.String)
			} else {
				f = append(f, "NULL")
			}
		}
		b.WriteString(strings.Join(f, " | ") + "\n")
	}
}

// state is the chain in one line: every job's kind and state, each on over a
// session's cursor, its fires, and the record's turn events.
func (d *diag125) state(results int) string {
	return fmt.Sprintf("jobs=%s ons=%s fires=%s record=%s results=%d",
		diagOne(d.jobs, `SELECT kind, state, COALESCE(NULLIF(reason, ''), '-') FROM jobs ORDER BY created, id`),
		diagOne(d.jobs, `SELECT COALESCE(cursor, 0), CASE WHEN off IS NULL THEN 'live' ELSE 'off' END FROM ons WHERE filter IS NOT NULL ORDER BY created, id`),
		diagOne(d.jobs, `SELECT CASE WHEN job = '' THEN 'nojob' ELSE 'job' END, COALESCE(NULLIF(error, ''), '-') FROM on_fires ORDER BY created`),
		diagOne(d.events, `SELECT seq, kind FROM events WHERE kind IN ('turn.started', 'turn.ended', 'run.ended', 'turn.completed', 'delivery.refused') ORDER BY seq`),
		results)
}

func (d *diag125) pollStart() { d.pollAt = time.Now() }

// poll logs the state when it changed since the last poll.
func (d *diag125) poll(results int) {
	took := time.Since(d.pollAt)
	d.polls++
	if took > d.slowest {
		d.slowest, d.slowestAt = took, d.polls
	}
	if s := d.state(results); s != d.last {
		d.changes++
		d.t.Logf("diag125: +%.2fs poll %d (took %s): %s", time.Since(d.start).Seconds(), d.polls, took.Round(time.Millisecond), s)
		d.last = s
	}
}

func (d *diag125) done() {
	d.t.Logf("diag125: delivered after %.2fs, %d polls, slowest poll %s (poll %d)",
		time.Since(d.start).Seconds(), d.polls, d.slowest.Round(time.Millisecond), d.slowestAt)
}

// fail says which link is missing and dumps everything to $DIAG125_OUT.
func (d *diag125) fail() {
	t := d.t
	t.Logf("diag125: NOT delivered after %.2fs, %d polls, slowest poll %s (poll %d)",
		time.Since(d.start).Seconds(), d.polls, d.slowest.Round(time.Millisecond), d.slowestAt)
	// The asked session: the one an on over a session watches for d.session.
	asked := diagOne(d.jobs, `SELECT json_extract(filter, '$.session') FROM ons WHERE filter IS NOT NULL AND session = ? ORDER BY created LIMIT 1`, d.session)
	asked = strings.Trim(asked, "[]")
	t.Logf("diag125: asked session %s", asked)
	t.Logf("diag125: 1. the asked session's turn jobs (id:turn:state:reason:ended): %s",
		diagOne(d.jobs, `SELECT id, turn, state, COALESCE(NULLIF(reason, ''), '-'), COALESCE(ended, '-') FROM jobs WHERE session = ? AND kind = 'turn' ORDER BY created`, asked))
	t.Logf("diag125: 1. their turn.ended in the record (seq:turn): %s",
		diagOne(d.events, `SELECT seq, turn FROM events WHERE kind = 'turn.ended' AND session = ? ORDER BY seq`, asked))
	t.Logf("diag125: 2. the on's cursor and fires (cursor; key:job:error): %s; %s",
		diagOne(d.jobs, `SELECT COALESCE(cursor, 0) FROM ons WHERE filter IS NOT NULL AND session = ?`, d.session),
		diagOne(d.jobs, `SELECT f.key, COALESCE(NULLIF(f.job, ''), '-'), COALESCE(NULLIF(f.error, ''), '-') FROM on_fires f JOIN ons o ON o.id = f.on_id WHERE o.session = ?`, d.session))
	t.Logf("diag125: 2. jobs in the receiving session (id:kind:state:reason:turn): %s",
		diagOne(d.jobs, `SELECT id, kind, state, COALESCE(NULLIF(reason, ''), '-'), COALESCE(turn, '-') FROM jobs WHERE session = ? ORDER BY created`, d.session))
	list, err := d.e.store.Turns(store.TurnQuery{Session: d.session, Limit: 100})
	var turns []string
	for _, tn := range list.Turns {
		o := "-"
		if tn.Origin != nil {
			o = string(tn.Origin.Kind)
		}
		turns = append(turns, fmt.Sprintf("%s:%s:%s", tn.ID, tn.State, o))
	}
	t.Logf("diag125: 3. the receiving session's turns in the record (id:state:origin): %v %v", turns, err)

	var b strings.Builder
	fmt.Fprintf(&b, "test %s, now %d (unix nanos), deliverUntil began %d\n", t.Name(), time.Now().UnixNano(), d.start.UnixNano())
	diagTable(&b, d.jobs, "jobs", `SELECT id, kind, state, reason, turn, session, tree, cancel, created, updated, ended, not_before, attempt, substr(links, 1, 300) AS links FROM jobs ORDER BY created, id`)
	diagTable(&b, d.jobs, "attempts", `SELECT id, job, number, runner, state, lease_until, taken, started, ended, reason, last_seq, expected_seq FROM attempts ORDER BY taken`)
	diagTable(&b, d.jobs, "ons", `SELECT * FROM ons ORDER BY created`)
	diagTable(&b, d.jobs, "on_fires", `SELECT * FROM on_fires ORDER BY created`)
	diagTable(&b, d.jobs, "deliveries", `SELECT * FROM deliveries ORDER BY created`)
	diagTable(&b, d.jobs, "copies", `SELECT * FROM copies ORDER BY created`)
	diagTable(&b, d.events, "events", `SELECT seq, session, turn, kind, time, client, substr(data, 1, 400) AS data FROM events ORDER BY seq`)
	b.WriteString("-- the fake agent's folder\n")
	if ents, err := os.ReadDir(diagAskDir); err == nil {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		slices.Sort(names)
		b.WriteString(strings.Join(names, "\n") + "\n")
		for _, n := range names {
			if strings.HasPrefix(n, "delivered-") {
				c, _ := os.ReadFile(filepath.Join(diagAskDir, n))
				fmt.Fprintf(&b, "%s: %.300q\n", n, c)
			}
		}
	} else {
		fmt.Fprintf(&b, "(%v)\n", err)
	}
	b.WriteString("-- goroutines\n")
	pprof.Lookup("goroutine").WriteTo(&b, 1)
	out := os.Getenv("DIAG125_OUT")
	if out == "" {
		t.Log(b.String())
		return
	}
	p := filepath.Join(out, fmt.Sprintf("dump-%d.txt", time.Now().UnixNano()))
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Logf("diag125: write the dump: %v", err)
		t.Log(b.String())
		return
	}
	t.Logf("diag125: dump in %s", p)
}
