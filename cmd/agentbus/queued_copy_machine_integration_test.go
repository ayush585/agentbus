//go:build integration

package main

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/staysup/agentbus/queue"
	"github.com/staysup/agentbus/testwait"
)

// TestQueuedCopyMachineDiagnostic exercises the public turn reads with real
// control and two separate runners. A already owns an unapplied Copy; B can
// finish its own work but cannot take A's queued turn. A returning starts that
// same turn, and the diagnostic disappears without changing its routing.
//
// The gate advances control's queue clock after A stops, by restarting
// control with AGENTBUS_TEST_CLOCK_SKEW_MS. The API inventory uses its own
// clock, so machine selection, not inventory Online, proves A is offline.
//
// The optional browser demo explicitly sets
// AGENTBUS_QUEUED_DEMO_NATURAL_CLOCK=1, with absolute BIN, PRIVATE and OUT
// paths and EXPECT=published|candidate. It retains the natural inventory
// presence observation and browser pauses. PRIVATE/connection.json is
// secret and must never be uploaded; waiting-captured and running-captured
// release the pauses. OUT holds API evidence and the assertion receipt.
func TestQueuedCopyMachineDiagnostic(t *testing.T) {
	bin := os.Getenv("AGENTBUS_QUEUED_DEMO_BIN")
	expect := os.Getenv("AGENTBUS_QUEUED_DEMO_EXPECT")
	if expect == "" {
		expect = "candidate"
	}
	if expect != "published" && expect != "candidate" {
		t.Fatal("AGENTBUS_QUEUED_DEMO_EXPECT must be published or candidate")
	}
	private, out := os.Getenv("AGENTBUS_QUEUED_DEMO_PRIVATE"), os.Getenv("AGENTBUS_QUEUED_DEMO_OUT")
	if (private == "") != (out == "") {
		t.Fatal("demo PRIVATE and OUT must be set together")
	}
	natural := os.Getenv("AGENTBUS_QUEUED_DEMO_NATURAL_CLOCK")
	if natural != "" && natural != "1" {
		t.Fatal("AGENTBUS_QUEUED_DEMO_NATURAL_CLOCK must be 1 or unset")
	}
	if natural == "1" {
		if bin == "" || private == "" || out == "" || !filepath.IsAbs(bin) || !filepath.IsAbs(private) || !filepath.IsAbs(out) {
			t.Fatal("natural browser demo requires absolute BIN, PRIVATE and OUT paths")
		}
		info, err := os.Stat(bin)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatal("natural browser demo BIN must be an existing regular file")
		}
		if filepath.Clean(private) == filepath.Clean(out) {
			t.Fatal("demo PRIVATE and OUT must be separate directories")
		}
	} else if private != "" {
		t.Fatal("browser pauses require explicit AGENTBUS_QUEUED_DEMO_NATURAL_CLOCK=1")
	}
	clockMode, clockSkew := "injected", 120000
	if natural == "1" {
		clockMode, clockSkew = "natural", 0
	}
	t.Setenv("AGENTBUS_TEST_CLOCK_SKEW_MS", "")
	if bin == "" {
		bin = built(t)
	}
	for _, dir := range []string{private, out} {
		if dir != "" {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	if private != "" {
		for _, name := range []string{"connection.json", "waiting.json", "waiting-captured", "running.json", "running-captured", "finished.json", "done"} {
			if _, err := os.Lstat(filepath.Join(private, name)); !os.IsNotExist(err) {
				t.Fatalf("demo private path must be fresh: %s", name)
			}
		}
	}
	writeJSON := func(dir, name string, value any) {
		t.Helper()
		if dir == "" {
			return
		}
		b, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path+".tmp", append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".tmp", path); err != nil {
			t.Fatal(err)
		}
	}
	pause := func(stage string) {
		t.Helper()
		if private != "" {
			writeJSON(private, stage+".json", map[string]string{"stage": stage})
			testwait.Until(t, "browser captured "+stage, func() bool {
				_, err := os.Stat(filepath.Join(private, stage+"-captured"))
				return err == nil
			})
		}
	}

	// The fake harness makes a real HTTP request through its runner's
	// gateway. Holding this response keeps the returned turn running; no
	// host-path file wait has to cross the agent's mount namespace.
	release, entered := make(chan struct{}), make(chan struct{}, 1)
	var releaseOnce, enteredOnce sync.Once
	letFinish := func() { releaseOnce.Do(func() { close(release) }) }
	defer letFinish()
	var mu sync.Mutex
	calls := map[string]int{}
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if r.Method != "POST" || r.URL.Path != "/v1/messages" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) != 1 {
			http.Error(w, "unexpected fixture request", http.StatusBadRequest)
			return
		}
		prompt := body.Messages[0].Content
		mu.Lock()
		calls[prompt]++
		mu.Unlock()
		switch prompt {
		case "A:prepare A", "B:prove B is available":
		case "A:continue A":
			enteredOnce.Do(func() { entered <- struct{}{} })
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		default:
			http.Error(w, "unexpected fixture prompt", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		reply := streamedReply
		if prompt == "A:continue A" {
			reply = strings.ReplaceAll(reply, "Noted: kiwi.", "QUEUED COPY RESUMED ON A")
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(vendor.Close)
	t.Setenv("AGENTBUS_TEST_UPSTREAM", vendor.URL)
	t.Setenv("AGENTBUS_FAKE_AGENT", "1")
	t.Setenv("AGENTBUS_FAKE_FAIL_5XX", "1")
	t.Setenv("AGENTBUS_FAKE_WRITE", "draft.txt=unapplied work\n")
	t.Setenv("AGENTBUS_FAKE_STDOUT", `{"type":"result","subtype":"success","result":"done","session_id":"queued-copy-machine"}`)
	t.Setenv("CODEX_HOME", t.TempDir())
	bins := fakeAgentDir(t)
	serverHome, addr := t.TempDir(), freeAddr(t)
	server := startProc(t, bin, serverHome, bins, "server", "-listen", addr, "-replay=false")
	c := waitService(t, server, addr, serverHome)
	versionBytes, err := exec.Command(bin, "version").Output()
	if err != nil {
		t.Fatal("supplied binary did not answer version")
	}
	read := func(path string, value any) json.RawMessage {
		t.Helper()
		code, raw := c.call("GET", path, nil, nil)
		if code != http.StatusOK || !json.Valid([]byte(raw)) {
			t.Fatalf("GET %s: HTTP %d or invalid JSON", path, code)
		}
		if value != nil {
			if err := json.Unmarshal([]byte(raw), value); err != nil {
				t.Fatalf("GET %s did not match its API shape", path)
			}
		}
		return json.RawMessage(raw)
	}
	version := read("/api/v0/version", nil)
	if expect == "published" {
		var v struct {
			Version  string `json:"version"`
			Modified bool   `json:"modified"`
		}
		if json.Unmarshal(version, &v) != nil || v.Version != "0.6.11" || v.Modified {
			t.Fatal("published comparison requires unmodified v0.6.11")
		}
	}
	// Force the full Copy backend on both builds so on-disk assertions do
	// not depend on which process owns an overlay's mount namespace.
	req, err := http.NewRequest("PATCH", c.base+"/api/v0/settings/permissions", strings.NewReader(`{"isolation":"copy"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", "*")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal("setting full Copy failed")
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("setting full Copy: HTTP %d", resp.StatusCode)
	}
	var permissions struct {
		Isolation string `json:"isolation"`
	}
	permissionsRaw := read("/api/v0/settings/permissions", &permissions)
	if permissions.Isolation != "copy" {
		t.Fatal("control did not retain the full Copy setting")
	}
	writeJSON(out, "permissions-api.json", permissionsRaw)

	folderA, folderB := personFolder(t), personFolder(t)
	homeA, homeB := t.TempDir(), t.TempDir()
	signInRunner(t, c.base, c.token, homeA, "Machine A")
	signInRunner(t, c.base, c.token, homeB, "Machine B")
	startRunner := func(home, folder, name, tag string) *proc {
		t.Helper()
		t.Setenv("AGENTBUS_FAKE_BODY", `{"model":"claude-x","max_tokens":32,"messages":[{"role":"user","content":"`+tag+`:@PROMPT@"}],"stream":true}`)
		return startProc(t, bin, home, bins, "runner", "-server", c.base, "-name", name, "-folder", folder, "-replay=false")
	}
	b := startRunner(homeB, folderB, "Machine B", "B")
	a := startRunner(homeA, folderA, "Machine A", "A")
	processLogs := map[string]*proc{"control.log": server, "runner-b.log": b, "runner-a-initial.log": a}
	stop := func(p *proc) {
		t.Helper()
		select {
		case <-p.done:
			t.Fatal("a fixture process exited before it was stopped")
		default:
		}
		if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal("could not stop fixture process")
		}
		testwait.Recv(t, "fixture process to stop", p.done)
	}
	runners := func() (queuedMachineRunner, queuedMachineRunner, json.RawMessage) {
		t.Helper()
		var list struct {
			Runners []queuedMachineRunner `json:"runners"`
		}
		raw := read("/api/v0/runners", &list)
		var ra, rb queuedMachineRunner
		for _, r := range list.Runners {
			switch r.Name {
			case "Machine A":
				ra = r
			case "Machine B":
				rb = r
			}
		}
		return ra, rb, raw
	}
	var ra, rb queuedMachineRunner
	testwait.Until(t, "both runner machines online", func() bool {
		ra, rb, _ = runners()
		return ra.Online && rb.Online && ra.Machine != "" && rb.Machine != ""
	})
	if ra.ID == rb.ID || ra.Machine == rb.Machine {
		t.Fatal("the two runners must have distinct identities and machines")
	}
	machineA, runnerA, machineB, runnerB := ra.Machine, ra.ID, rb.Machine, rb.ID
	sessionA := c.newWorkspaceSession(map[string]any{"folder": folderA, "machine": machineA, "isolate": true})
	sessionB := c.newWorkspaceSession(map[string]any{"folder": folderB, "machine": machineB, "isolate": true})
	if code, _ := c.call("PATCH", "/api/v0/sessions/"+sessionA, map[string]string{"title": "Queued Copy on A"}, nil); code != http.StatusOK {
		t.Fatalf("name target session: HTTP %d", code)
	}
	wsA, wsB := c.ws[sessionA], c.ws[sessionB]
	if wsA == wsB || sessionA == sessionB {
		t.Fatal("the control workspace must be independent")
	}
	prepared := c.turn(map[string]any{"session": sessionA, "agent": "claude", "prompt": "prepare A"})
	copyA := filepath.Join(newCopies(homeA), wsA)
	copyOnB := filepath.Join(newCopies(homeB), wsA)
	assertCopy := func() {
		t.Helper()
		if got := fileText(t, filepath.Join(copyA, "draft.txt")); got != "unapplied work\n" {
			t.Fatalf("A's existing Copy lost its unapplied draft: %q", got)
		}
		if _, err := os.Lstat(copyOnB); !os.IsNotExist(err) {
			t.Fatal("B acquired A's Copy or its absence could not be verified")
		}
		for _, folder := range []string{folderA, folderB} {
			if got := fileText(t, filepath.Join(folder, "a.txt")); got != "one\n" {
				t.Fatal("the person's base folder changed without Apply")
			}
			if _, err := os.Lstat(filepath.Join(folder, "draft.txt")); !os.IsNotExist(err) {
				t.Fatal("unapplied work reached the person's folder")
			}
		}
	}
	assertCopy()
	var ws struct {
		Machine     string     `json:"machine"`
		Closed      *time.Time `json:"closed"`
		HeadTurn    string     `json:"head_turn"`
		AppliedTurn string     `json:"applied_turn"`
	}
	read("/api/v0/workspaces/"+wsA, &ws)
	if ws.Machine != machineA || ws.Closed != nil || ws.HeadTurn != prepared.Turn || ws.AppliedTurn != "" {
		t.Fatal("A must own an open workspace with recorded unapplied work")
	}
	stop(a)
	if natural == "1" {
		// Explicit browser-only mode observes inventory presence on its
		// natural clock, as the original published/candidate demo did.
		testwait.Until(t, "A offline while B remains online", func() bool {
			ra, rb, _ = runners()
			return !ra.Online && rb.Online
		})
	} else {
		// The gate moves time through the supported clock instead of
		// waiting out RunnerFresh. Stop idle B too, then reconnect its
		// same identity after control's restart.
		stop(b)
		stop(server)
		processLogs["control-initial.log"] = server
		processLogs["runner-b-initial.log"] = b
		t.Setenv("AGENTBUS_TEST_CLOCK_SKEW_MS", "120000")
		server = startProc(t, bin, serverHome, bins, "server", "-listen", addr, "-replay=false")
		oldWS := c.ws
		c = waitService(t, server, addr, serverHome)
		c.ws = oldWS
		b = startRunner(homeB, folderB, "Machine B", "B")
		processLogs["control.log"], processLogs["runner-b.log"] = server, b
		testwait.Until(t, "B to report after control's queue clock advances", func() bool {
			ra, rb, _ = runners()
			return ra.ID == runnerA && rb.ID == runnerB && ra.Machine == machineA && rb.Machine == machineB &&
				!ra.LastSeen.IsZero() && rb.LastSeen.Sub(ra.LastSeen) > queue.RunnerFresh
		})
		var offline struct {
			Error string `json:"error"`
		}
		code, raw := c.call("POST", "/api/v0/folders", map[string]string{
			"folder": "~/queued-copy-clock-probe", "machine": machineA, "idempotency_key": "queued-copy-clock-probe",
		}, &offline)
		if code != http.StatusServiceUnavailable || !strings.Contains(offline.Error, machineA) || !strings.Contains(offline.Error, "offline") {
			t.Fatalf("advanced queue clock did not mark A offline for machine selection: HTTP %d", code)
		}
		writeJSON(out, "clock-api.json", map[string]any{
			"queue_clock_skew_ms": clockSkew, "machine_a": ra, "machine_b": rb,
			"machine_selection_status": code, "machine_selection_reply": json.RawMessage(raw),
		})
	}
	var pending started
	if code, _ := c.call("POST", "/api/v0/turns", map[string]any{"session": sessionA, "agent": "claude", "prompt": "continue A"}, &pending); code != http.StatusAccepted || pending.Turn == "" || pending.Session != sessionA {
		t.Fatalf("queue A turn: HTTP %d", code)
	}
	// A completed job on B proves that B is not merely an enrolled row.
	control := c.turn(map[string]any{"session": sessionB, "agent": "claude", "prompt": "prove B is available"})
	if got := fileText(t, filepath.Join(newCopies(homeB), wsB, "draft.txt")); got != "unapplied work\n" {
		t.Fatal("B's positive control did not make its own Copy")
	}
	waiting := queuedMachineWait{Reason: "copy_machine_offline", Machine: machineA, Runner: runnerA, Name: "Machine A"}
	snapshot := func(stage, state string) queuedMachineTurn {
		t.Helper()
		var one struct {
			Store string            `json:"store"`
			Turn  queuedMachineTurn `json:"turn"`
		}
		raw := read("/api/v0/turns/"+pending.Turn, &one)
		if one.Store == "" || one.Turn.ID != pending.Turn || one.Turn.Session != sessionA || one.Turn.State != state {
			t.Fatalf("%s did not retain the same turn/session/state", stage)
		}
		if state == "queued" && (!one.Turn.Started.IsZero() || one.Turn.Ended != nil) {
			t.Fatal("offline turn already started or ended")
		}
		want := (*queuedMachineWait)(nil)
		if state == "queued" && expect == "candidate" {
			want = &waiting
		}
		if !reflect.DeepEqual(one.Turn.WaitingFor, want) {
			t.Fatalf("%s waiting_for = %+v, want %+v", stage, one.Turn.WaitingFor, want)
		}
		var list struct {
			Turns []queuedMachineTurn `json:"turns"`
		}
		listRaw := read("/api/v0/turns?session="+sessionA, &list)
		n := 0
		for _, turn := range list.Turns {
			if turn.ID == pending.Turn {
				n++
				if turn.State != state || !reflect.DeepEqual(turn.WaitingFor, want) {
					t.Fatalf("%s list and detail disagree", stage)
				}
			}
		}
		if n != 1 {
			t.Fatal("turn list did not contain the pending turn exactly once")
		}
		ra, rb, runnerRaw := runners()
		if ra.ID != runnerA || rb.ID != runnerB || ra.Machine != machineA || rb.Machine != machineB || !rb.Online {
			t.Fatalf("%s changed machine identity or B's online state", stage)
		}
		if natural == "1" && ra.Online != (state != "queued") {
			t.Fatalf("%s did not retain the natural inventory presence observation", stage)
		}
		workspaceRaw := read("/api/v0/workspaces/"+wsA, &ws)
		if ws.Machine != machineA || ws.Closed != nil {
			t.Fatal("the same open workspace must remain on A")
		}
		assertCopy()
		writeJSON(out, stage+"-api.json", raw)
		writeJSON(out, stage+"-list.json", listRaw)
		writeJSON(out, stage+"-runners.json", runnerRaw)
		writeJSON(out, stage+"-workspace.json", workspaceRaw)
		t.Logf("QUEUED_COPY_MACHINE %s", queuedMachineJSON(t, map[string]any{
			"stage": stage, "expect": expect, "clock_mode": clockMode, "queue_clock_skew_ms": clockSkew, "turn": one.Turn,
			"machine_a": ra, "machine_b": rb, "workspace": wsA, "control_turn": control.Turn,
		}))
		return one.Turn
	}
	writeJSON(out, "version-api.json", version)
	writeJSON(out, "provenance.json", map[string]any{
		"binary_version": strings.TrimSpace(string(versionBytes)), "expect": expect,
		"clock_mode": clockMode, "queue_clock_skew_ms": clockSkew,
	})
	snapshot("waiting", "queued")
	writeJSON(private, "connection.json", map[string]string{
		"address": c.base, "token": c.token, "session": sessionA, "turn": pending.Turn,
		"workspace": wsA, "runner_a": runnerA, "runner_b": runnerB,
	})
	pause("waiting")
	a = startRunner(homeA, folderA, "Machine A", "A")
	processLogs["runner-a-returned.log"] = a
	testwait.Recv(t, "A's same queued turn to reach the vendor", entered)
	testwait.Until(t, "the returned turn to read running", func() bool {
		var one struct {
			Turn queuedMachineTurn `json:"turn"`
		}
		read("/api/v0/turns/"+pending.Turn, &one)
		if one.Turn.State == "failed" || one.Turn.State == "stopped" || one.Turn.State == "finished" {
			t.Fatalf("returned turn ended before its running capture: %s", one.Turn.State)
		}
		return one.Turn.State == "running"
	})
	running := snapshot("running", "running")
	if running.Started.IsZero() || running.Ended != nil {
		t.Fatal("running capture must have a start and no end")
	}
	pause("running")
	letFinish()
	testwait.Until(t, "the same turn to finish", func() bool {
		var one struct {
			Turn queuedMachineTurn `json:"turn"`
		}
		read("/api/v0/turns/"+pending.Turn, &one)
		if one.Turn.State == "failed" || one.Turn.State == "stopped" {
			t.Fatalf("returned turn ended %s", one.Turn.State)
		}
		return one.Turn.State == "finished"
	})
	var diffRaw json.RawMessage
	testwait.Until(t, "the returned turn's checkpoint to be recorded", func() bool {
		var diff struct {
			Files *struct{} `json:"files"`
		}
		diffRaw = read("/api/v0/turns/"+pending.Turn+"/diff", &diff)
		return diff.Files != nil
	})
	writeJSON(out, "finished-diff.json", diffRaw)
	finished := snapshot("finished", "finished")
	if finished.Started != running.Started || finished.Ended == nil || finished.Ended.Before(running.Started) {
		t.Fatal("same turn did not retain its lifecycle times")
	}
	var finalReply struct {
		Turn struct {
			Reply string `json:"reply"`
		} `json:"turn"`
	}
	read("/api/v0/turns/"+pending.Turn, &finalReply)
	if finalReply.Turn.Reply != "QUEUED COPY RESUMED ON A" {
		t.Fatalf("returned turn reply = %q", finalReply.Turn.Reply)
	}
	mu.Lock()
	gotCalls := make(map[string]int, len(calls))
	for k, v := range calls {
		gotCalls[k] = v
	}
	mu.Unlock()
	if !reflect.DeepEqual(gotCalls, map[string]int{"A:prepare A": 1, "B:prove B is available": 1, "A:continue A": 1}) {
		t.Fatalf("unexpected harness requests: %v", gotCalls)
	}
	writeJSON(private, "finished.json", map[string]string{"stage": "finished", "turn": pending.Turn})
	if private != "" {
		testwait.Until(t, "browser completed final capture", func() bool {
			_, err := os.Stat(filepath.Join(private, "done"))
			return err == nil
		})
	}
	stop(a)
	stop(b)
	stop(server)
	if out != "" {
		for name, p := range processLogs {
			log, err := os.ReadFile(p.log) // done closes only after the writer closes.
			if err != nil {
				t.Fatal("could not retain stopped process log")
			}
			if strings.Contains(string(log), c.token) || strings.Contains(string(log), fakeSubscription) {
				t.Fatal("process log contains a fixture credential; refusing to export it")
			}
			if err := os.WriteFile(filepath.Join(out, name), log, 0o600); err != nil {
				t.Fatal("could not export stopped process log")
			}
		}
	}
	// The public reads above prove the user behavior. This final read-only
	// assertion of the stopped control's durable queue rules out a transient
	// take by B as well as a surviving second copy.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(serverHome, "jobs.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var clockProbeJobs int
	if err := db.QueryRow(`SELECT COUNT(*) FROM jobs WHERE idem_key = ?`,
		queue.FolderKeyPrefix+"queued-copy-clock-probe").Scan(&clockProbeJobs); err != nil || clockProbeJobs != 0 {
		t.Fatalf("offline machine-selection probe created %d jobs: %v", clockProbeJobs, err)
	}
	for turn, owner := range map[string]string{prepared.Turn: runnerA, pending.Turn: runnerA, control.Turn: runnerB} {
		var total, onOwner int
		if err := db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(a.runner = ?), 0)
			FROM attempts a JOIN jobs j ON j.id = a.job WHERE j.turn = ?`, owner, turn).Scan(&total, &onOwner); err != nil {
			t.Fatal(err)
		}
		if total != 1 || onOwner != 1 {
			t.Fatalf("turn %s: %d attempts, %d on its owning runner", turn, total, onOwner)
		}
	}
	var copyOwner string
	var closed sql.NullInt64
	if err := db.QueryRow(`SELECT runner, closed FROM copies WHERE id = ?`, wsA).Scan(&copyOwner, &closed); err != nil {
		t.Fatal(err)
	}
	if copyOwner != runnerA || closed.Valid {
		t.Fatal("A's durable Copy ownership changed")
	}
	writeJSON(out, "assertions.json", map[string]any{
		"passed": true, "same_turn": pending.Turn, "copy_owner": runnerA,
		"b_positive_control": control.Turn, "vendor_calls": gotCalls,
		"one_attempt_per_turn_on_owner": true, "base_folders_unchanged": true,
		"clock_mode": clockMode, "queue_clock_skew_ms": clockSkew, "clock_probe_jobs": clockProbeJobs,
	})
	t.Log("QUEUED_COPY_MACHINE_ASSERTIONS_PASSED")
}

type queuedMachineWait struct {
	Reason  string `json:"reason"`
	Machine string `json:"machine"`
	Runner  string `json:"runner"`
	Name    string `json:"name"`
}

type queuedMachineTurn struct {
	ID         string             `json:"id"`
	Session    string             `json:"session"`
	State      string             `json:"state"`
	Started    time.Time          `json:"started"`
	Ended      *time.Time         `json:"ended"`
	WaitingFor *queuedMachineWait `json:"waiting_for,omitempty"`
}

type queuedMachineRunner struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Machine  string    `json:"machine"`
	Online   bool      `json:"online"`
	LastSeen time.Time `json:"last_seen"`
}

func queuedMachineJSON(t *testing.T, value any) string {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
