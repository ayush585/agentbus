package queue

import (
	"errors"
	"testing"
)

// A folder check key stays inside its team and kind. A similarly named
// ordinary job must never supply a machine for replay.
func TestFolderByKeyBoundaries(t *testing.T) {
	q, _ := open(t)
	if _, err := q.db.Exec(`INSERT INTO teams(id, created) VALUES ('other', ?)`, nanos(q.now())); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ team, machine string }{
		{DefaultTeam, conA}, {"other", conB},
	} {
		want, _, err := q.RegisterFolder(tc.team, FolderRequest{Machine: tc.machine, Paths: []string{"~/private"}, Key: "same"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := q.FolderByKey(tc.team, "same")
		if err != nil || got.ID != want.ID || got.Team != tc.team || got.Kind != KindFolder || got.Spec.Machine != tc.machine {
			t.Fatalf("team %s: %+v, %v", tc.team, got, err)
		}
		// The path is held in memory for Take only, never returned by a
		// read of the persisted check.
		if got.Spec.Folder != "" || len(got.Spec.TypedFolders) != 0 {
			t.Fatal("lookup returned a typed path")
		}
	}
	for _, key := range []string{"", "absent", FolderKeyPrefix + "same"} {
		if _, err := q.FolderByKey(DefaultTeam, key); !errors.Is(err, ErrNotFound) {
			t.Fatalf("key %q: %v, want not found", key, err)
		}
	}
	if _, _, err := q.Create(DefaultTeam, KindTurn, FolderKeyPrefix+"ordinary", Spec{Harness: "claude", Prompt: "hello"}, Links{}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.FolderByKey(DefaultTeam, "ordinary"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ordinary turn supplied a folder check: %v", err)
	}
}
