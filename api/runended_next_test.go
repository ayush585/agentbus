package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/staysup/agentbus/event"
	"github.com/staysup/agentbus/jobs"
	"github.com/staysup/agentbus/queue"
	"github.com/staysup/agentbus/store"
)

// TestEndedTurnWithoutRunEndedTakesNextTurn's turns, carried one turn on:
// the next turn its session takes runs and ends as any turn does, and each
// turn reads as its job ended. Every check is reported on its own.
func TestEndedTurnWithoutRunEndedNextTurnCompletes(t *testing.T) {
	for name, recorded := range map[string]bool{"run.ended recorded": true, "run.ended never arrived": false} {
		t.Run(name, func(t *testing.T) {
			e := newJobsEnv(t)
			const machine, ref = "con_0123456789abcdef", "fld_0123456789abcdef"
			r, err := e.q.RegisterRunner(queue.DefaultTeam, "studio mac", nil, 4, queue.HashToken(queue.NewID("tok_")), &queue.Capabilities{Connector: machine})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := e.q.Create(queue.DefaultTeam, queue.KindTurn, "k-first", queue.Spec{Harness: "claude", Prompt: "add a test",
				FolderRef: ref, Machine: machine, Isolate: true}, queue.Links{}); err != nil {
				t.Fatal(err)
			}
			exit := 0
			// run takes the queue's next job and runs its turn: the turn's
			// start and run.started, its run.ended when ended, and the finish
			// control accepts for an agent that exited 0 in its copy.
			run := func(n int, key, prompt string, ended bool) queue.Job {
				t.Helper()
				j, a, ok, _, err := e.q.Take(r.ID, time.Minute, queue.LaneInteractive)
				if err != nil || !ok {
					t.Fatalf("take turn %d: %v %v", n, ok, err)
				}
				if _, _, err := e.q.Start(r.ID, a.ID, 1, time.Minute); err != nil {
					t.Fatal(err)
				}
				if n == 1 {
					seedWorkspaceOn(t, e.store, j.Session, "", ref, machine, true)
				}
				now, hold := time.Now().UTC(), "hold_"+strings.Repeat(string(rune('a'+n)), 16)
				id := func(c byte) string { return "evt_000000000000" + string(rune('0'+n)) + "0a" + string(c) }
				evs := []event.Event{
					{ID: id('1'), Kind: event.TurnStarted, Time: now, Session: j.Session, Turn: j.Turn, Text: prompt,
						Harness: "claude", FolderRef: ref, IdempotencyKey: key},
					{ID: id('2'), Kind: event.RunStarted, Time: now, Session: j.Session, Turn: j.Turn, Hold: hold,
						Harness: "claude", FolderRef: ref},
				}
				if ended {
					evs = append(evs, event.Event{ID: id('3'), Kind: event.RunEnded, Time: now.Add(time.Second),
						Session: j.Session, Turn: j.Turn, Hold: hold, ExitCode: &exit})
				}
				appendAll(t, e.store, evs...)
				if _, err := jobs.EndAs(e.store, e.q, r.ID, a.ID, 1, j, queue.Finish{Status: queue.Finished, Session: j.Session,
					Workspace: &queue.Workspace{Kind: queue.WorkspaceCopy, Space: j.Session, Snapshot: strings.Repeat("3", 64)},
					Result:    []byte(`{"session":"` + j.Session + `","exit_code":0,"state":"finished","changeset":"` + strings.Repeat("1", 64) + `"}`)}); err != nil {
					t.Fatalf("finish turn %d: %v", n, err)
				}
				if _, err := jobs.CloseLost(e.q, e.store, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
				return j
			}
			read := func(turn string) Turn {
				t.Helper()
				resp, raw := do(t, e.req(t, "GET", "/api/v0/turns/"+turn, nil))
				var one OneTurn
				if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(raw), &one) != nil {
					t.Fatalf("GET /api/v0/turns/%s: %d %s", turn, resp.StatusCode, raw)
				}
				ec := "none"
				if one.Turn.ExitCode != nil {
					ec = fmt.Sprint(*one.Turn.ExitCode)
				}
				t.Logf("GET %s: state=%s exit=%s unsettled=%v error=%q", turn, one.Turn.State, ec, one.Turn.Unsettled, one.Turn.Error)
				return one.Turn
			}

			first := run(1, "k-first", "add a test", recorded)
			if got := read(first.Turn); got.State != store.TurnFinished {
				t.Errorf("turn 1 reads %s, want %s", got.State, store.TurnFinished)
			}

			body := `{"agent":"claude","session":"` + first.Session + `","prompt":"now run it","idempotency_key":"k-next"}`
			resp, raw := do(t, e.req(t, "POST", "/api/v0/turns", strings.NewReader(body)))
			if resp.StatusCode != http.StatusAccepted {
				t.Fatalf("POST /api/v0/turns with a new key: %d %s, want 202", resp.StatusCode, raw)
			}
			var st Started
			if err := json.Unmarshal([]byte(raw), &st); err != nil || st.Turn == "" {
				t.Fatalf("POST /api/v0/turns: %s", raw)
			}

			second := run(2, "k-next", "now run it", true)
			if second.Turn != st.Turn || second.Session != first.Session {
				t.Fatalf("the runner took turn %s of %s, want %s of %s", second.Turn, second.Session, st.Turn, first.Session)
			}
			if got, err := e.q.Get(queue.DefaultTeam, second.ID); err != nil || got.Ended == nil || got.State != queue.Finished {
				t.Errorf("turn 2's job: %s ended %v (%v), want finished", got.State, got.Ended, err)
			}
			if got := read(second.Turn); got.State != store.TurnFinished || got.Unsettled {
				t.Errorf("turn 2 reads %s unsettled %v, want %s, settled", got.State, got.Unsettled, store.TurnFinished)
			}
			if got := read(first.Turn); got.State != store.TurnFinished {
				t.Errorf("turn 1, after turn 2, reads %s, want %s", got.State, store.TurnFinished)
			}
			body = `{"agent":"claude","session":"` + first.Session + `","prompt":"and again","idempotency_key":"k-third"}`
			if resp, raw := do(t, e.req(t, "POST", "/api/v0/turns", strings.NewReader(body))); resp.StatusCode != http.StatusAccepted {
				t.Errorf("POST a third turn: %d %s, want 202", resp.StatusCode, raw)
			}
		})
	}
}
