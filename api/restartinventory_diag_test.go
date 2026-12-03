package api

// Diagnostics for the runner restart inventory gap, run against upstream main
// 8c6a983 on a fork-only branch; not for merging.
//
// A runner that restarts with its saved identity checks it (generation 0),
// then, before its harness probe ends, sends a full report of what it knows:
// no CLIs, not probed (runner.New, beat(ctx, false)). Control replaces the
// caps and keeps reported (queue.RunnerBeat), so GET /api/v0/harnesses may
// read that runner as reported, with no harness on it, instead of waiting for
// its probe as it waits for a runner that has just enrolled.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/staysup/agentbus/jobs"
	"github.com/staysup/agentbus/queue"
)

const (
	machineA = "con_0123456789abcdef"
	machineB = "con_fedcba9876543210"
	// pendingWindow is how long a GET is watched while a probe is held back.
	// The clock is frozen, so HarnessReportWait never runs out: a GET that
	// waits can only answer once a report comes, and one that answers in the
	// window did not wait.
	pendingWindow = 1500 * time.Millisecond
	// releaseWait bounds the wait for the answer once the probe is sent.
	releaseWait = 10 * time.Second
)

// restartEnv is the jobs fixture on a clock that does not move, for the queue
// and the API both.
func restartEnv(t *testing.T) *env {
	t.Helper()
	at := time.Now()
	now := func() time.Time { return at }
	e := newJobsEnvAt(t, now)
	e.api.cfg.Now = now
	return e
}

// enrollRunner registers a runner on machine as runner.New does, with the
// caps it knows before any probe.
func enrollRunner(t *testing.T, e *env, name, machine string) jobs.Enrolled {
	t.Helper()
	r := e.req(t, "POST", "/api/v0/runner/register", strings.NewReader(
		`{"name":"`+name+`","capacity":4,"labels":["agentbus"],"protocol":9,"capabilities":`+capsBody(machine, "")+`}`))
	r.Header.Set("Authorization", "Bearer "+enrollTok)
	resp, raw := do(t, r)
	var run jobs.Enrolled
	if resp.StatusCode != http.StatusCreated || json.Unmarshal([]byte(raw), &run) != nil || run.Token == "" {
		t.Fatalf("register %s: %d %s", name, resp.StatusCode, raw)
	}
	return run
}

// capsBody is a runner's caps on machine; clis "" leaves the CLIs out, as a
// report sent before the harness probe ends does.
func capsBody(machine, clis string) string {
	c := `{"os":"linux","arch":"amd64","connector":"` + machine + `","inventory":{"turns":{"total":4},"folder_jobs":{"total":4}}`
	if clis != "" {
		c += `,"clis":` + clis
	}
	return c + `}`
}

const codexInstalled = `[{"name":"claude","installed":false},{"name":"codex","installed":true,"version":"0.130.0","login":"yes"}]`

// heartbeat sends body as tok's heartbeat and wants 200.
func heartbeat(t *testing.T, e *env, tok, what, body string) jobs.RunnerBeatReply {
	t.Helper()
	r := e.req(t, "POST", "/api/v0/runner/heartbeat", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+tok)
	resp, raw := do(t, r)
	var rep jobs.RunnerBeatReply
	if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(raw), &rep) != nil {
		t.Fatalf("%s: %d %s", what, resp.StatusCode, raw)
	}
	return rep
}

// probedReport is the full report a runner sends when its probe ends.
func probedReport(t *testing.T, e *env, run jobs.Enrolled, gen int64, machine string) {
	t.Helper()
	heartbeat(t, e, run.Token, fmt.Sprintf("probed report gen %d", gen),
		fmt.Sprintf(`{"capacity":4,"labels":["agentbus"],"protocol":9,"generation":%d,"probed":true,"capabilities":%s}`, gen, capsBody(machine, codexInstalled)))
}

// unprobedReport is the full report sent before the probe ends: no CLIs.
func unprobedReport(t *testing.T, e *env, run jobs.Enrolled, gen int64, machine string) {
	t.Helper()
	heartbeat(t, e, run.Token, fmt.Sprintf("unprobed report gen %d", gen),
		fmt.Sprintf(`{"capacity":4,"labels":["agentbus"],"protocol":9,"generation":%d,"capabilities":%s}`, gen, capsBody(machine, "")))
}

// restartRunner is what runner.New sends for a saved identity: the identity
// check (generation 0), then the report of a process that has probed
// nothing, one generation past control's. It returns that generation.
func restartRunner(t *testing.T, e *env, run jobs.Enrolled, machine string) int64 {
	t.Helper()
	rep := heartbeat(t, e, run.Token, "identity check", `{"capacity":4,"labels":["agentbus"],"protocol":9}`)
	gen := rep.Generation + 1
	unprobedReport(t, e, run, gen, machine)
	return gen
}

type answer struct {
	code int
	raw  string
	took time.Duration
}

// getHarnesses sends GET /api/v0/harnesses from a goroutine; the request ends
// when the test does, so a GET still waiting never holds the server open.
func getHarnesses(t *testing.T, e *env) <-chan answer {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(ctx, "GET", e.srv.URL+"/api/v0/harnesses", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	ch := make(chan answer, 1)
	go func() {
		start := time.Now()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			ch <- answer{raw: err.Error(), took: time.Since(start)}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		ch <- answer{code: resp.StatusCode, raw: string(b), took: time.Since(start)}
	}()
	return ch
}

func within(ch <-chan answer, d time.Duration) (answer, bool) {
	select {
	case a := <-ch:
		return a, true
	case <-time.After(d):
		return answer{}, false
	}
}

// codexOf is the codex entry of an answer, as sent, and as read.
func codexOf(t *testing.T, a answer) (string, Harness) {
	t.Helper()
	var list struct {
		Harnesses []json.RawMessage `json:"harnesses"`
	}
	if a.code != http.StatusOK || json.Unmarshal([]byte(a.raw), &list) != nil {
		t.Fatalf("GET /api/v0/harnesses: %d %s", a.code, a.raw)
	}
	for _, raw := range list.Harnesses {
		var h Harness
		if err := json.Unmarshal(raw, &h); err != nil {
			t.Fatal(err)
		}
		if h.Name == "codex" {
			return string(raw), h
		}
	}
	t.Fatalf("no codex in %s", a.raw)
	return "", Harness{}
}

func runnersOf(h Harness) []string {
	var out []string
	for _, r := range h.Runners {
		out = append(out, fmt.Sprintf("%s(found=%t)", r.Name, r.Found))
	}
	return out
}

// logRunner logs what control holds of runner id.
func logRunner(t *testing.T, e *env, what, id string) {
	t.Helper()
	all, err := e.q.Runners(queue.DefaultTeam)
	if err != nil {
		t.Fatal(err)
	}
	for _, rn := range all {
		if rn.ID == id {
			clis := -1
			if rn.Caps != nil {
				clis = len(rn.Caps.CLIs)
			}
			t.Logf("RESTARTINV %s: runner %s generation=%d reported_zero=%t caps_nil=%t clis=%d", what, rn.Name, rn.Generation, rn.Reported.IsZero(), rn.Caps == nil, clis)
		}
	}
}

// The control for first startup: a runner that has enrolled and sent the
// report it makes before its probe ends has not reported, and the GET waits
// for its probe, then finds codex.
func TestRestartInventoryFirstStartupWaits(t *testing.T) {
	e := restartEnv(t)
	a := enrollRunner(t, e, "alpha", machineA)
	unprobedReport(t, e, a, 1, machineA) // the wall probe's report, before the harness probe
	logRunner(t, e, "first startup, probe pending", a.Runner.ID)

	ch := getHarnesses(t, e)
	if got, early := within(ch, pendingWindow); early {
		raw, _ := codexOf(t, got)
		t.Errorf("first startup: GET /api/v0/harnesses answered %d in %s with the probe pending, codex %s; want it to wait", got.code, got.took, raw)
		ch = nil // asked again once the probe is sent, so it cannot race the probe
	} else {
		t.Logf("RESTARTINV first startup: GET still waiting after %s with the probe pending", pendingWindow)
	}
	probedReport(t, e, a, 2, machineA)
	if ch == nil {
		ch = getHarnesses(t, e)
	}
	got, ok := within(ch, releaseWait)
	if !ok {
		t.Fatalf("first startup: no answer %s after the probe was sent", releaseWait)
	}
	raw, codex := codexOf(t, got)
	t.Logf("RESTARTINV first startup, probe released: %d after %s codex %s", got.code, got.took.Round(time.Millisecond), raw)
	if !codex.Found || codex.Version != "0.130.0" {
		t.Errorf("first startup, probe released: codex %s, want found with version 0.130.0", raw)
	}
}

// A runner with codex reported restarts. While its new probe is pending, the
// GET should wait for it as on first startup, not answer that codex is not
// found. Once the probe is sent, codex is found again.
func TestRestartInventoryRestartWaits(t *testing.T) {
	e := restartEnv(t)
	a := enrollRunner(t, e, "alpha", machineA)
	probedReport(t, e, a, 1, machineA)
	got, ok := within(getHarnesses(t, e), releaseWait)
	if !ok {
		t.Fatal("before the restart: no answer")
	}
	raw, codex := codexOf(t, got)
	t.Logf("RESTARTINV before restart: %d after %s codex %s", got.code, got.took.Round(time.Millisecond), raw)
	if !codex.Found {
		t.Fatalf("before the restart: codex %s, want found", raw)
	}

	gen := restartRunner(t, e, a, machineA)
	logRunner(t, e, fmt.Sprintf("restarted, unprobed report gen %d, probe pending", gen), a.Runner.ID)
	ch := getHarnesses(t, e)
	if got, early := within(ch, pendingWindow); early {
		raw, codex := codexOf(t, got)
		t.Logf("RESTARTINV restart, probe pending: %d after %s body %s", got.code, got.took.Round(time.Millisecond), got.raw)
		t.Errorf("after a restart, with the new probe pending, GET /api/v0/harnesses answered %d in %s with codex found=%t: %s; want it to wait for the new report as on first startup",
			got.code, got.took.Round(time.Millisecond), codex.Found, raw)
		ch = nil // asked again once the probe is sent, so it cannot race the probe
	} else {
		t.Logf("RESTARTINV restart, probe pending: GET still waiting after %s", pendingWindow)
	}

	probedReport(t, e, a, gen+1, machineA)
	if ch == nil {
		ch = getHarnesses(t, e)
	}
	got, ok = within(ch, releaseWait)
	if !ok {
		t.Fatalf("after the restart: no answer %s after the probe was sent", releaseWait)
	}
	raw, codex = codexOf(t, got)
	t.Logf("RESTARTINV restart, probe released: %d after %s codex %s", got.code, got.took.Round(time.Millisecond), raw)
	if !codex.Found || codex.Version != "0.130.0" {
		t.Errorf("after the restart's probe: codex %s, want found again with version 0.130.0", raw)
	}
}

// The control with a second runner: beta is healthy, with codex reported,
// while alpha restarts. The GET answers at once from beta, before alpha's
// probe, and lists both once alpha's probe is sent.
func TestRestartInventorySecondRunnerAnswers(t *testing.T) {
	e := restartEnv(t)
	a := enrollRunner(t, e, "alpha", machineA)
	b := enrollRunner(t, e, "beta", machineB)
	probedReport(t, e, a, 1, machineA)
	probedReport(t, e, b, 1, machineB)

	gen := restartRunner(t, e, a, machineA)
	logRunner(t, e, "alpha restarted, probe pending", a.Runner.ID)
	logRunner(t, e, "beta healthy", b.Runner.ID)
	got, ok := within(getHarnesses(t, e), pendingWindow)
	if !ok {
		t.Fatalf("with beta healthy and alpha's probe pending: no answer in %s, want one at once", pendingWindow)
	}
	raw, codex := codexOf(t, got)
	t.Logf("RESTARTINV beta healthy, alpha pending: %d after %s codex %s", got.code, got.took.Round(time.Millisecond), raw)
	if !codex.Found || !strings.Contains(strings.Join(runnersOf(codex), " "), "beta(found=true)") {
		t.Errorf("with beta healthy: codex %s, want found on beta", raw)
	}

	probedReport(t, e, a, gen+1, machineA)
	got, ok = within(getHarnesses(t, e), releaseWait)
	if !ok {
		t.Fatal("after alpha's probe: no answer")
	}
	raw, codex = codexOf(t, got)
	t.Logf("RESTARTINV alpha released: %d after %s codex runners %v", got.code, got.took.Round(time.Millisecond), runnersOf(codex))
	rs := strings.Join(runnersOf(codex), " ")
	if !codex.Found || !strings.Contains(rs, "alpha(found=true)") || !strings.Contains(rs, "beta(found=true)") {
		t.Errorf("after alpha's probe: codex %s, want found on alpha and beta", raw)
	}
}
