//go:build integration

package replay

// Diagnostic only, overlaid onto unchanged main. The fake model deliberately
// defines one "kiwi " item as one token. This measures the bytes really sent
// through Gateway, not a real provider's tokenizer or a paid model call.
import (
	ctxpkg "context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/staysup/agentbus/adapter/chatcompletions"
	"github.com/staysup/agentbus/event"
	"github.com/staysup/agentbus/gateway"
	"github.com/staysup/agentbus/models"
	"github.com/staysup/agentbus/settings"
	"github.com/staysup/agentbus/store"
)

func TestDiagnosticOpenRouterWindow(t *testing.T) {
	const model = "fixture/small-32k"
	const window = 32768
	for _, tc := range []struct {
		name            string
		historyItems    int
		correctedBudget bool
		wantStatus      int
	}{
		{"main_over_window", 40000, false, http.StatusBadRequest},
		{"main_within_window_control", 16000, false, http.StatusOK},
		{"same_main_smaller_budget_control", 40000, true, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type observed struct {
				bytes, historyItems, estimatedTokens int
			}
			got := make(chan observed, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if req.URL.Path == "/v1/models" {
					fmt.Fprintf(w, `{"data":[{"id":%q,"name":"Small fixture","context_length":%d}]}`, model, window)
					return
				}
				b, err := io.ReadAll(req.Body)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				var request struct {
					Messages []json.RawMessage `json:"messages"`
				}
				if err := json.Unmarshal(b, &request); err != nil {
					t.Error(err)
				}
				estimated := 0
				for _, m := range request.Messages {
					estimated += approxTokens(m)
				}
				items := strings.Count(string(b), "kiwi ")
				got <- observed{len(b), items, estimated}
				if items > window {
					w.WriteHeader(http.StatusBadRequest)
					io.WriteString(w, `{"error":{"message":"fake model context window exceeded","type":"invalid_request_error","code":"context_length_exceeded"}}`)
					return
				}
				io.WriteString(w, `{"id":"chatcmpl-fixture","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
			}))
			defer upstream.Close()
			list, err := models.OpenRouter(ctxpkg.Background(), upstream.Client(), upstream.URL, "")
			if err != nil || len(list) != 1 || list[0].ID != model {
				t.Fatalf("fake catalog: %v %v", list, err)
			}
			catalog, _ := json.Marshal(list)
			if strings.Contains(string(catalog), "context_length") {
				t.Fatal("diagnostic expects unchanged main to omit the catalog window")
			}

			src := newSource()
			src.addTurn("t1", chatP1, "")
			answer := `{"role":"assistant","content":` + jsonQuote(strings.Repeat("kiwi ", tc.historyItems)) + `}`
			src.addChatCall(t, "t1", "x1", chatReq(model, chatSysMsg(chatSys), chatUser(chatP1)), chatStop, answer)
			src.setEnd("t1", store.TurnEnd{Closed: true, ExitCode: intp(0)})
			src.addTurn("t2", chatP2, "t1")
			r := NewChatCompletions(src)
			if tc.correctedBudget {
				// Existing public knob only: a contrast, not a proposed fix.
				r.SetBudget(func() float64 {
					return settings.DefaultHistoryBudget * float64(window) / float64(settings.ModelWindow(model))
				})
			}
			u, _ := url.Parse(upstream.URL)
			mem := &event.Memory{}
			g := gateway.New(u, chatcompletions.Adapter{}, mem)
			g.SetRewriter(r)
			srv := httptest.NewServer(g)
			defer func() { srv.Close(); g.Close() }()
			fresh := strings.ReplaceAll(chatReq(model, chatSysMsg(chatSys), chatUser(chatP2)), `"stream":true`, `"stream":false`)
			resp, err := srv.Client().Post(srv.URL+"/s/s/t/t2/v1/chat/completions", "application/json", strings.NewReader(fresh))
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			sent := <-got
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status %d, want %d: %s", resp.StatusCode, tc.wantStatus, body)
			}
			if !tc.correctedBudget && sent.historyItems != tc.historyItems {
				t.Fatalf("history items %d, want all %d", sent.historyItems, tc.historyItems)
			}
			correctBudget := settings.DefaultHistoryBudget * float64(window)
			if tc.correctedBudget && sent.estimatedTokens > int(correctBudget) {
				t.Fatalf("control still over budget: %+v", sent)
			}
			t.Logf("catalog=%s declared_window=%d assumed_window=%d outgoing_bytes=%d fake_history_tokens=%d outgoing_estimated_tokens=%d response=%d",
				catalog, window, settings.ModelWindow(model), sent.bytes, sent.historyItems, sent.estimatedTokens, resp.StatusCode)
		})
	}
}
