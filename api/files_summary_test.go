package api

import (
	"encoding/json"
	"testing"

	"github.com/staysup/agentbus/event"
)

// An unreadable checkpoint and a measured empty diff both have count zero,
// but only the latter says the turn made no edits.
func TestFilesSummaryPreservesReadError(t *testing.T) {
	if filesSummary(nil) != nil {
		t.Fatal("a missing record must stay absent")
	}
	for _, why := range []string{"", "the workspace could not be read at the end"} {
		t.Run(why, func(t *testing.T) {
			got := filesSummary(&event.TurnChanges{Error: why})
			if got.Error != why || got.Count != 0 {
				t.Fatalf("summary %+v, want the recorded error %q", got, why)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			var wire map[string]any
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if value, present := wire["error"]; present != (why != "") || present && value != why {
				t.Fatalf("error on the wire: %s", raw)
			}
		})
	}
}
