package replay

import (
	"errors"
	"strings"
	"testing"
)

// A remote turn whose run.ended never reached control (#98): the runner's
// own record holds it, settled, while control's record holds the finisher's
// fallback, unsettled (store.TurnIncomplete). Own replay of a remote turn
// reads the runner's record: in cmd/agentbus a runner's gateways get
// replay.New of its own store, and control's relay gateways get no rewriter.
// The same two turns read from each record: what Base plans and what turn
// 2's first request carries.
func TestEndedTurnHistoryByWhichRecord(t *testing.T) {
	for name, incomplete := range map[string]bool{"the runner's record": false, "control's record after the fallback": true} {
		t.Run(name, func(t *testing.T) {
			src := newSource()
			src.addTurn("t1", "remember the word kiwi", "")
			src.addCall(t, "t1", "x-1", t1Last, t1Reply, "end_turn")
			ft := src.turns["t1"]
			ft.incomplete = incomplete
			src.turns["t1"] = ft
			r := New(src)
			p, err := r.Base("s")
			t.Logf("Base: turn %q, failed %q, err %v (unusable %v)", p.Turn, p.Failed, err, errors.Is(err, ErrUnusable))

			src.addTurn("t2", "which word?", "t1")
			rw := r.Rewrite("s", "t2", []byte(t2First("which word?")))
			carries := rw.Body != nil && strings.Contains(string(rw.Body), "remember the word kiwi") && strings.Contains(string(rw.Body), "Noted: kiwi.")
			t.Logf("turn 2's first request: refused %v, carries turn 1 %v", rw.Refuse != nil, carries)

			if incomplete {
				if !errors.Is(err, ErrUnusable) {
					t.Errorf("Base over control's record: %+v %v, want ErrUnusable", p, err)
				}
				return
			}
			if err != nil || p.Turn != "t1" || p.Failed != "" {
				t.Errorf("Base over the runner's record: %+v %v, want t1", p, err)
			}
			if rw.Refuse != nil || !carries {
				t.Errorf("turn 2's first request does not carry turn 1's history")
			}
		})
	}
}
