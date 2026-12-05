//go:build integration

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/staysup/agentbus/testwait"
)

// A finished agent can still hold its workspace while its runner's finish is
// travelling to control. Ahead must describe that lane until the job ends on
// control, as Take does, even after run.ended has reached the record.
func TestXProcAheadUntilRunnerFinishAccepted(t *testing.T) {
	x := startServer(t, "claude")
	x.setAgentEnv("AGENTBUS_FAKE_STDOUT=done")
	target, err := url.Parse(x.base)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	free := func() { releaseOnce.Do(func() { close(release) }) }
	defer free()
	t.Cleanup(free)
	var held atomic.Bool
	rp := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(target) }, FlushInterval: -1}
	px := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v0/runner/attempts/") &&
			strings.HasSuffix(r.URL.Path, "/finish") && held.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		rp.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { free(); px.CloseClientConnections(); px.Close() })
	x.addRunnerVia(px.URL, "far", t.TempDir())
	fs := x.folders()
	code, first := x.startTurnX(map[string]any{"agent": "claude", "folder_ref": fs[0].Ref,
		"machine": fs[0].Machine, "prompt": "first", "isolate": true})
	if code != http.StatusAccepted || first.Turn == "" {
		t.Fatalf("first: %d %+v", code, first)
	}
	testwait.Recv(t, "runner reaches finish", entered)
	waitFor(t, "run.ended reaches control before finish", func() bool {
		return hasKind(x.recordKinds(first.Session), "run.ended")
	})
	type view struct {
		ID      string `json:"id"`
		State   string `json:"state"`
		Ahead   int    `json:"ahead"`
		Session string `json:"session"`
	}
	read := func(id string) view {
		t.Helper()
		code, raw := x.get("/api/v0/turns/" + id)
		var one struct {
			Turn view `json:"turn"`
		}
		if code != 200 || json.Unmarshal(raw, &one) != nil {
			t.Fatalf("read: %d %s", code, raw)
		}
		return one.Turn
	}
	if got := read(first.Turn); got.State != "running" {
		t.Fatalf("finish not accepted: %+v, want running", got)
	}
	// A client can wait on this state for as long as finish transport stalls,
	// rather than only the moment between process exit and queue completion.
	code, raw := x.get("/api/v0/sessions/" + first.Session)
	var session struct {
		Session struct {
			Workspace string `json:"workspace"`
		} `json:"session"`
	}
	if code != 200 || json.Unmarshal(raw, &session) != nil || session.Session.Workspace == "" {
		t.Fatalf("session workspace: %d %s", code, raw)
	}
	ws := session.Session.Workspace
	code, raw = x.post("/api/v0/sessions", map[string]any{"workspace": ws})
	var sibling struct {
		Session string `json:"session"`
	}
	if code != 201 || json.Unmarshal(raw, &sibling) != nil || sibling.Session == "" {
		t.Fatalf("sibling session: %d %s", code, raw)
	}
	post := func(session, prompt string, want int) string {
		t.Helper()
		code, raw := x.post("/api/v0/turns", map[string]any{"session": session, "agent": "claude", "prompt": prompt})
		var out struct {
			Turn  string `json:"turn"`
			State string `json:"state"`
			Ahead int    `json:"ahead"`
		}
		if code != 202 || json.Unmarshal(raw, &out) != nil || out.Turn == "" || out.State != "queued" {
			t.Fatalf("post: %d %s", code, raw)
		}
		t.Logf("AHEAD post prompt=%q state=%s ahead=%d want=%d", prompt, out.State, out.Ahead, want)
		if out.Ahead != want {
			t.Errorf("AHEAD_FINISH_MISSING: post ahead=%d, want %d", out.Ahead, want)
		}
		got := read(out.Turn)
		if got.State != "queued" || got.Ahead != want {
			t.Errorf("AHEAD_FINISH_MISSING: detail %+v, want queued ahead=%d", got, want)
		}
		code, raw = x.get("/api/v0/turns?session=" + session)
		var page struct {
			Turns []view `json:"turns"`
		}
		if code != 200 || json.Unmarshal(raw, &page) != nil {
			t.Fatalf("list: %d %s", code, raw)
		}
		found := false
		for _, got := range page.Turns {
			if got.ID == out.Turn {
				found = true
				if got.State != "queued" || got.Ahead != want {
					t.Errorf("AHEAD_FINISH_MISSING: list %+v, want queued ahead=%d", got, want)
				}
			}
		}
		if !found {
			t.Fatal("queued turn missing from list")
		}
		return out.Turn
	}
	same := post(first.Session, "same session", 1)
	other := post(sibling.Session, "another session, same workspace", 2)
	// A queued workspace action is a blocker too: clients must not describe
	// this count as only the session's turns.
	code, raw = x.post("/api/v0/workspaces/"+ws+"/close", nil)
	if code != 202 {
		t.Fatalf("queue close: %d %s", code, raw)
	}
	afterClose := post(sibling.Session, "manual turn after queued close", 4)
	// Another workspace on the very same runner still makes progress while
	// the first one's finish is held. No artificial global runner stall.
	code, independent := x.startTurnX(map[string]any{"agent": "claude", "folder_ref": fs[0].Ref,
		"machine": fs[0].Machine, "prompt": "independent", "isolate": true})
	if code != 202 || independent.Turn == "" {
		t.Fatalf("independent: %d %+v", code, independent)
	}
	waitFor(t, "independent workspace finishes", func() bool {
		return read(independent.Turn).State == "finished"
	})
	t.Log("AHEAD independent workspace finished while the first finish was held")
	for _, id := range []string{same, other, afterClose} {
		if got := read(id); got.State != "queued" {
			t.Fatalf("same workspace passed the held finish: %+v", got)
		}
	}
	free()
	for _, id := range []string{first.Turn, same, other, afterClose} {
		waitFor(t, "workspace work finishes after release", func() bool {
			return read(id).State == "finished"
		})
		if got := read(id); got.Ahead != 0 {
			t.Errorf("finished turn still has work ahead: %+v", got)
		}
	}
	t.Log("AHEAD accepted finish: all waiting turns finished and ahead cleared")
	// The manual turn after Close rebuilt the copy on its existing path.
	x.act(ws, "close", nil)
	code, raw = x.get("/api/v0/sessions/" + independent.Session)
	if code != 200 || json.Unmarshal(raw, &session) != nil {
		t.Fatalf("independent workspace: %d %s", code, raw)
	}
	x.act(session.Session.Workspace, "close", nil)
}
