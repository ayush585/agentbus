package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/staysup/agentbus/event"
	"github.com/staysup/agentbus/queue"
	"github.com/staysup/agentbus/run"
)

const replayMachineA = "con_1111111111111111"
const replayMachineB = "con_2222222222222222"
const replayFolderRef = "fld_1111111111111111"

// No runner takes jobs in this API fixture. Its clock and reports change
// only when the test says so, so a retry cannot race a real-time sweep.
func folderReplayEnv(t *testing.T) (*env, *atomic.Int64, func()) {
	t.Helper()
	at := &atomic.Int64{}
	at.Store(time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC).UnixNano())
	now := func() time.Time { return time.Unix(0, at.Load()) }
	e := newEnv(t)
	path := filepath.Join(t.TempDir(), "jobs.db")
	open := func() {
		t.Helper()
		q, err := queue.Open(path, now)
		if err != nil {
			t.Fatal(err)
		}
		e.q, e.api.cfg.Queue = q, q
	}
	open()
	t.Cleanup(func() { e.q.Close() })
	return e, at, func() {
		t.Helper()
		if err := e.q.Close(); err != nil {
			t.Fatal(err)
		}
		open()
	}
}

func folderReplayRunner(t *testing.T, e *env, machine string) queue.Runner {
	t.Helper()
	caps := &queue.Capabilities{Machine: machine, Inventory: &queue.Inventory{FolderJobs: queue.Class{Total: 1}},
		Folders: []queue.FolderInfo{{Ref: replayFolderRef, Name: "original-name"}}}
	r, err := e.q.RegisterRunner(queue.DefaultTeam, machine, nil, queue.HashToken(queue.NewID("tok_")), caps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.q.RunnerBeat(r.ID, queue.Beat{Generation: 1, Probed: true, Report: caps}); err != nil {
		t.Fatal(err)
	}
	return r
}

func folderReplayPost(t *testing.T, e *env, route string, body map[string]any) (int, FolderCheck, string) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	resp, raw := do(t, e.req(t, "POST", route, strings.NewReader(string(b))))
	var c FolderCheck
	_ = json.Unmarshal([]byte(raw), &c)
	return resp.StatusCode, c, raw
}

func folderReplayOnlyJob(t *testing.T, e *env, id string) {
	t.Helper()
	jobs, err := e.q.List(queue.DefaultTeam, queue.Filter{}, 10)
	if err != nil || len(jobs) != 1 || jobs[0].ID != id || jobs[0].Spec.Machine != replayMachineA {
		t.Fatalf("retry changed the one job: %+v, %v", jobs, err)
	}
}

// The key names the check that already exists, not whichever machines are
// online when a lost POST response is retried.
func TestTypedFolderReplayKeepsMachine(t *testing.T) {
	for _, shape := range []string{"folder", "workspace", "several", "mixed"} {
		for _, explicit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/explicit=%v", shape, explicit), func(t *testing.T) {
				e, at, _ := folderReplayEnv(t)
				folderReplayRunner(t, e, replayMachineA)
				route := "/api/v0/workspaces"
				body := map[string]any{"folder": "~/code", "idempotency_key": "replay"}
				switch shape {
				case "folder":
					route = "/api/v0/folders"
				case "several", "mixed":
					delete(body, "folder")
					second := map[string]string{"folder": "~/other"}
					if shape == "mixed" {
						second = map[string]string{"folder_ref": replayFolderRef}
					}
					body["folders"] = []map[string]string{{"folder": "~/code"}, second}
				}
				if explicit {
					body["machine"] = replayMachineA
				}
				code, first, raw := folderReplayPost(t, e, route, body)
				if code != http.StatusAccepted || first.Job == "" || first.Machine != replayMachineA || first.State != CheckChecking {
					t.Fatalf("initial check: %d %s", code, raw)
				}
				replay := func(stage string) {
					t.Helper()
					code, got, raw := folderReplayPost(t, e, route, body)
					if code != http.StatusAccepted || got.Job != first.Job || got.Machine != first.Machine || got.State != CheckChecking || got.Workspace != first.Workspace {
						t.Fatalf("%s: retry must return original check: %d %s", stage, code, raw)
					}
					folderReplayOnlyJob(t, e, first.Job)
				}
				// A second machine must not make an omitted machine ambiguous.
				b := folderReplayRunner(t, e, replayMachineB)
				replay("A and B online")
				// Nor may an explicit different machine turn into a successful
				// replay. Check this while B is online and again when it is not.
				conflict := func(stage string) {
					t.Helper()
					different := map[string]any{}
					for k, v := range body {
						different[k] = v
					}
					different["machine"] = replayMachineB
					if code, _, raw := folderReplayPost(t, e, route, different); code != http.StatusConflict {
						t.Fatalf("%s: different explicit machine: %d %s", stage, code, raw)
					}
				}
				conflict("B online")
				at.Add(int64(queue.RunnerFresh + time.Second))
				if _, err := e.q.RunnerBeat(b.ID, queue.Beat{}); err != nil {
					t.Fatal(err)
				}
				if seen, err := e.q.MachineSeen(queue.DefaultTeam, replayMachineA); err != nil || seen {
					t.Fatalf("A must be offline: %v %v", seen, err)
				}
				replay("only B online")
				at.Add(int64(queue.RunnerFresh + time.Second))
				conflict("B offline")
				replay("both offline")
				// New work must still refuse an offline explicit or inferred
				// machine. None of these refusals may use the new key.
				for _, machine := range []string{"", replayMachineA} {
					fresh := map[string]any{"folder": "~/fresh", "idempotency_key": "new", "machine": machine}
					if code, _, raw := folderReplayPost(t, e, route, fresh); code != http.StatusServiceUnavailable {
						t.Fatalf("new check on offline machine: %d %s", code, raw)
					}
				}
				changed := map[string]any{"folder": "~/different", "idempotency_key": "replay"}
				if explicit {
					changed["machine"] = replayMachineA
				}
				if code, _, raw := folderReplayPost(t, e, route, changed); code != http.StatusConflict {
					t.Fatalf("different folders under existing key: %d %s", code, raw)
				}
				folderReplayOnlyJob(t, e, first.Job)
			})
		}
	}
}

// A changed folder report must not change a pending workspace's frozen
// folder names, or make an existing reference impossible to retry.
func TestTypedWorkspaceReplayKeepsFolderReport(t *testing.T) {
	e, _, _ := folderReplayEnv(t)
	a := folderReplayRunner(t, e, replayMachineA)
	body := map[string]any{"folders": []map[string]string{{"folder": "~/code"}, {"folder_ref": replayFolderRef}},
		"idempotency_key": "mixed"}
	code, first, raw := folderReplayPost(t, e, "/api/v0/workspaces", body)
	if code != http.StatusAccepted || first.Job == "" {
		t.Fatalf("initial mixed check: %d %s", code, raw)
	}
	before, err := e.q.Get(queue.DefaultTeam, first.Job)
	if err != nil {
		t.Fatal(err)
	}
	for i, folders := range [][]queue.FolderInfo{
		{{Ref: replayFolderRef, Name: "renamed-in-report"}}, {},
	} {
		if _, err := e.q.RunnerBeat(a.ID, queue.Beat{Generation: int64(i + 2), Probed: true,
			Report: &queue.Capabilities{Machine: replayMachineA, Folders: folders}}); err != nil {
			t.Fatal(err)
		}
		if code, got, raw := folderReplayPost(t, e, "/api/v0/workspaces", body); code != http.StatusAccepted || got.Job != first.Job {
			t.Fatalf("retry after changed report %d: %d %s", i, code, raw)
		}
	}
	after, err := e.q.Get(queue.DefaultTeam, first.Job)
	if err != nil || string(after.Spec.MakeWorkspace) != string(before.Spec.MakeWorkspace) {
		t.Fatalf("retry changed the recorded workspace request: %v", err)
	}
	folderReplayOnlyJob(t, e, first.Job)
}

// A restart keeps the check but deliberately loses its typed paths. A retry
// reads the check; it never puts those paths back into the runner's next take.
func TestTypedFolderReplayAfterRestart(t *testing.T) {
	for _, route := range []string{"/api/v0/folders", "/api/v0/workspaces"} {
		t.Run(route, func(t *testing.T) {
			e, at, reopen := folderReplayEnv(t)
			a := folderReplayRunner(t, e, replayMachineA)
			body := map[string]any{"folder": "~/private", "idempotency_key": "restart"}
			code, first, raw := folderReplayPost(t, e, route, body)
			if code != http.StatusAccepted || first.Job == "" {
				t.Fatalf("initial check: %d %s", code, raw)
			}
			reopen()
			if code, got, raw := folderReplayPost(t, e, route, body); code != http.StatusAccepted || got.Job != first.Job {
				t.Fatalf("retry after restart: %d %s", code, raw)
			}
			j, att, ok, _, err := e.q.Take(a.ID, time.Minute, queue.LaneFolders)
			if err != nil || !ok || j.ID != first.Job || j.Spec.Folder != "" || len(j.Spec.TypedFolders) != 0 {
				t.Fatalf("take after restart restored paths: %+v %v %v", j, ok, err)
			}
			const why = "the folder check lost its typed path"
			if _, err := e.q.End(a.ID, att.ID, att.Number, queue.Finish{Status: queue.Failed,
				Reason: queue.ReasonSetup, Result: json.RawMessage(`{"refused":"` + why + `"}`)}); err != nil {
				t.Fatal(err)
			}
			at.Add(int64(queue.RunnerFresh + time.Second))
			reopen()
			code, got, raw := folderReplayPost(t, e, route, body)
			if route == "/api/v0/folders" {
				if code != http.StatusAccepted || got.Job != first.Job || got.State != CheckRefused || got.Refused != why {
					t.Fatalf("persisted folder refusal: %d %s", code, raw)
				}
			} else if code != http.StatusBadRequest || !strings.Contains(raw, why) {
				t.Fatalf("persisted workspace refusal: %d %s", code, raw)
			}
			folderReplayOnlyJob(t, e, first.Job)
		})
	}
}

func TestTypedFolderReplayRetainsKeyAndAuthorityBoundaries(t *testing.T) {
	for _, firstRoute := range []string{"/api/v0/folders", "/api/v0/workspaces"} {
		t.Run(firstRoute, func(t *testing.T) {
			e, at, _ := folderReplayEnv(t)
			folderReplayRunner(t, e, replayMachineA)
			body := map[string]any{"folder": "~/private", "machine": replayMachineA, "idempotency_key": "shared"}
			code, first, raw := folderReplayPost(t, e, firstRoute, body)
			if code != http.StatusAccepted || first.Job == "" {
				t.Fatalf("initial check: %d %s", code, raw)
			}
			at.Add(int64(queue.RunnerFresh + time.Second))
			other := "/api/v0/folders"
			if firstRoute == other {
				other = "/api/v0/workspaces"
			}
			if code, _, raw := folderReplayPost(t, e, other, body); code != http.StatusConflict {
				t.Fatalf("cross-endpoint key reuse: %d %s", code, raw)
			}
			// Current authority is checked even when the owner already made
			// this check. A Copy token and a Direct token on B cannot read it
			// by replaying its key. A's Direct token may read its folder check.
			seedWorkspaceOn(t, e.store, "copy-a", "", replayFolderRef, replayMachineA, true)
			seedWorkspaceOn(t, e.store, "direct-a", "", replayFolderRef, replayMachineA, false)
			seedWorkspaceOn(t, e.store, "direct-b", "", replayFolderRef, replayMachineB, false)
			grants := map[string]run.Grant{}
			for _, session := range []string{"copy-a", "direct-a", "direct-b"} {
				grants["abr_"+session] = run.ForTurn(run.Grant{Session: session, Root: session, Turn: "t_" + session}, "")
			}
			e.api.cfg.RunnerTokens = func(tok string) (run.Grant, bool) { g, ok := grants[tok]; return g, ok }
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			for _, session := range []string{"copy-a", "direct-b"} {
				if code, raw := callAs(t, e, "abr_"+session, "POST", firstRoute, string(b)); code != http.StatusForbidden {
					t.Fatalf("%s replayed check outside authority: %d %s", session, code, raw)
				}
			}
			want := http.StatusAccepted
			if firstRoute == "/api/v0/workspaces" {
				// A workspace's request hash also distinguishes its maker.
				want = http.StatusConflict
			}
			if code, raw := callAs(t, e, "abr_direct-a", "POST", firstRoute, string(b)); code != want {
				t.Fatalf("Direct A replay: %d %s, want %d", code, raw, want)
			}
			folderReplayOnlyJob(t, e, first.Job)
		})
	}
}

// The completed workspace path remains the recorded workspace, even with
// no machine online. A different body still conflicts against its hash.
func TestTypedWorkspaceReplayAfterCompletion(t *testing.T) {
	e, at, _ := folderReplayEnv(t)
	a := folderReplayRunner(t, e, replayMachineA)
	body := map[string]any{"folder": "~/code", "idempotency_key": "complete"}
	code, first, raw := folderReplayPost(t, e, "/api/v0/workspaces", body)
	if code != http.StatusAccepted || first.Workspace == "" {
		t.Fatalf("initial check: %d %s", code, raw)
	}
	j, err := e.q.Get(queue.DefaultTeam, first.Job)
	if err != nil {
		t.Fatal(err)
	}
	var made event.Event
	if err := json.Unmarshal(j.Spec.MakeWorkspace, &made); err != nil {
		t.Fatal(err)
	}
	made.ID, made.Kind, made.Workspace = "wc_"+first.Workspace, event.WorkspaceCreated, first.Workspace
	made.Time, made.FolderRef, made.Machine = time.Unix(0, at.Load()), replayFolderRef, replayMachineA
	if _, _, err := e.store.Append(made); err != nil {
		t.Fatal(err)
	}
	taken, att, ok, _, err := e.q.Take(a.ID, time.Minute, queue.LaneFolders)
	if err != nil || !ok || taken.ID != first.Job {
		t.Fatalf("take to finish check: %+v %v %v", taken, ok, err)
	}
	if _, err := e.q.End(a.ID, att.ID, att.Number, queue.Finish{Status: queue.Finished,
		Result: json.RawMessage(`{"folder_ref":"` + replayFolderRef + `"}`)}); err != nil {
		t.Fatal(err)
	}
	at.Add(int64(queue.RunnerFresh + time.Second))
	if code, _, raw := folderReplayPost(t, e, "/api/v0/workspaces", body); code != http.StatusCreated || !strings.Contains(raw, first.Workspace) {
		t.Fatalf("completed workspace replay: %d %s", code, raw)
	}
	body["folder"] = "~/different"
	if code, _, raw := folderReplayPost(t, e, "/api/v0/workspaces", body); code != http.StatusConflict {
		t.Fatalf("completed workspace conflict: %d %s", code, raw)
	}
	folderReplayOnlyJob(t, e, first.Job)
}

// The pending workspace's original request hash, including raw machine and
// mode fields, applies even when a retry switches to a reference or a fork.
// A standalone folder registration remains a separate namespace for those
// reference-only/fork workspace requests.
func TestTypedWorkspaceReplayAcrossBodyShapes(t *testing.T) {
	e, _, _ := folderReplayEnv(t)
	a := folderReplayRunner(t, e, replayMachineA)
	const secondRef = "fld_2222222222222222"
	if _, err := e.q.RunnerBeat(a.ID, queue.Beat{Generation: 2, Probed: true,
		Report: &queue.Capabilities{Machine: replayMachineA, Folders: []queue.FolderInfo{
			{Ref: replayFolderRef, Name: "one"}, {Ref: secondRef, Name: "two"},
		}}}); err != nil {
		t.Fatal(err)
	}
	source := e.makeWorkspace(t, replayFolderRef, replayMachineA, true)
	body := map[string]any{"folder": "~/code", "idempotency_key": "pending"}
	code, first, raw := folderReplayPost(t, e, "/api/v0/workspaces", body)
	if code != http.StatusAccepted || first.Job == "" {
		t.Fatalf("initial pending workspace: %d %s", code, raw)
	}
	for _, changed := range []map[string]any{
		{"folder": "~/code", "machine": replayMachineA},
		{"folder": "~/code", "mode": "sandbox"},
		{"folder": "~/code", "sandbox": false},
		{"folder_ref": replayFolderRef, "machine": replayMachineA},
		{"folders": []map[string]string{{"folder_ref": replayFolderRef}, {"folder_ref": secondRef}}, "machine": replayMachineA},
		{"from": map[string]string{"workspace": source, "checkpoint": "base"}},
	} {
		changed["idempotency_key"] = "pending"
		if code, _, raw := folderReplayPost(t, e, "/api/v0/workspaces", changed); code != http.StatusConflict {
			t.Fatalf("changed raw fields/body shape: %d %s, body %+v", code, raw, changed)
		}
	}
	workspaces, err := e.store.Workspaces()
	if err != nil || len(workspaces) != 1 || workspaces[0].ID != source {
		t.Fatalf("conflicting retry created a workspace: %+v %v", workspaces, err)
	}
	folderReplayOnlyJob(t, e, first.Job)
	for i, request := range []map[string]any{
		{"folder_ref": replayFolderRef, "machine": replayMachineA},
		{"folders": []map[string]string{{"folder_ref": replayFolderRef}, {"folder_ref": secondRef}}, "machine": replayMachineA},
		{"from": map[string]string{"workspace": source, "checkpoint": "base"}},
	} {
		key := fmt.Sprintf("standalone-%d", i)
		if code, _, raw := folderReplayPost(t, e, "/api/v0/folders",
			map[string]any{"folder": "~/code", "idempotency_key": key}); code != http.StatusAccepted {
			t.Fatalf("standalone folder: %d %s", code, raw)
		}
		request["idempotency_key"] = key
		if code, _, raw := folderReplayPost(t, e, "/api/v0/workspaces", request); code != http.StatusCreated {
			t.Fatalf("standalone folder key changed reference/fork namespace: %d %s", code, raw)
		}
	}
}
