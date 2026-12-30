package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func cxOpenStore(t *testing.T) (*sql.DB, *SQLiteStore) {
	t.Helper()
	db, err := sql.Open("sqlite", t.TempDir()+"/agent.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE agent_runs (
		id TEXT PRIMARY KEY, session_id TEXT NOT NULL, status TEXT NOT NULL,
		model TEXT NOT NULL DEFAULT '', data TEXT NOT NULL,
		created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	return db, NewSQLiteStore(db)
}

func TestCXSQLiteStore(t *testing.T) {
	db, store := cxOpenStore(t)
	if err := store.Save(nil); err == nil {
		t.Fatal("expected nil run error")
	}
	if err := store.Save(&Run{ID: "", SessionID: "s"}); err == nil {
		t.Fatal("expected empty id error")
	}
	if err := store.Save(&Run{ID: "x", SessionID: ""}); err == nil {
		t.Fatal("expected empty session error")
	}
	if err := store.Save(&Run{ID: "x", SessionID: "s", Steps: []Step{{Result: make(chan int)}}}); err == nil {
		t.Fatal("expected encode error")
	}
	now := time.Now().UTC()
	run := &Run{ID: "a", SessionID: "s1", Status: StatusRunning, Model: "m", Prompt: "hi", CreatedAt: now, UpdatedAt: now}
	if err := store.Save(run); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get("a")
	if err != nil || got.ID != "a" || got.Steps == nil {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if _, err := store.Get("missing"); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("missing error = %v", err)
	}
	run.Status = StatusCompleted
	run.Reply = "done"
	if err := store.Save(run); err != nil {
		t.Fatal(err)
	}
	got, _ = store.Get("a")
	if got.Status != StatusCompleted || got.Reply != "done" {
		t.Fatalf("updated = %+v", got)
	}

	run2 := &Run{ID: "b", SessionID: "s2", Status: StatusQueued, Prompt: "p2", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second)}
	if err := store.Save(run2); err != nil {
		t.Fatal(err)
	}
	all, err := store.List("", 0)
	if err != nil || len(all) != 2 {
		t.Fatalf("list all = %v %v", all, err)
	}
	if all[0].Steps == nil {
		t.Fatal("steps should be non-nil")
	}
	if _, err := store.List("", 500); err != nil {
		t.Fatal(err)
	}
	list, err := store.List("s1", 10)
	if err != nil || len(list) != 1 || list[0].ID != "a" {
		t.Fatalf("list session = %v %v", list, err)
	}
	if _, err := store.Latest("missing"); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("latest missing = %v", err)
	}
	latest, err := store.Latest("s2")
	if err != nil || latest.ID != "b" {
		t.Fatalf("latest = %v %v", latest, err)
	}

	interrupted := &Run{ID: "c", SessionID: "s3", Status: StatusAwaitingApproval, Pending: []PendingCall{{ID: "p"}},
		Steps: []Step{{CallID: "p", Status: StepPending}, {CallID: "q", Status: StepCompleted}}, CreatedAt: now, UpdatedAt: now}
	if err := store.Save(interrupted); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO agent_runs(id,session_id,status,model,data,created_at,updated_at) VALUES('bad','s','running','',?,1,1)`, "{not json"); err != nil {
		t.Fatal(err)
	}
	if err := store.FailInterrupted(); err != nil {
		t.Fatal(err)
	}
	after, err := store.Get("c")
	if err != nil || after.Status != StatusFailed || after.Pending != nil {
		t.Fatalf("failinterrupted = %+v, %v", after, err)
	}
	if after.Steps[0].Status != StepError || after.Steps[0].Error == "" || after.Steps[1].Status != StepCompleted {
		t.Fatalf("steps = %+v", after.Steps)
	}
	if again, _ := store.Get("a"); again.Status != StatusCompleted {
		t.Fatalf("completed run changed: %+v", again)
	}

	db.Close()
	if err := store.Save(run); err == nil {
		t.Fatal("expected save error on closed db")
	}
	if _, err := store.Get("a"); err == nil {
		t.Fatal("expected get error on closed db")
	}
	if _, err := store.List("", 10); err == nil {
		t.Fatal("expected list error on closed db")
	}
	if _, err := store.Latest("s1"); err == nil {
		t.Fatal("expected latest error on closed db")
	}
	if err := store.FailInterrupted(); err == nil {
		t.Fatal("expected failinterrupted error on closed db")
	}
}

func TestCXSQLiteStoreDecodeErrors(t *testing.T) {
	db, store := cxOpenStore(t)
	if _, err := db.Exec(`INSERT INTO agent_runs(id,session_id,status,model,data,created_at,updated_at) VALUES('x','s','running','',?,1,1)`, "{bad"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("x"); err == nil {
		t.Fatal("expected get decode error")
	}
	if _, err := store.List("", 10); err == nil {
		t.Fatal("expected list decode error")
	}
	if _, err := store.Latest("s"); err == nil {
		t.Fatal("expected latest decode error")
	}
}

func TestCXRegistryExtras(t *testing.T) {
	r := NewRegistry()
	if len(r.List(nil)) != 0 || len(r.Definitions(nil)) != 0 || len(r.FunctionDefinitions(nil)) != 0 {
		t.Fatal("empty registry should list nothing")
	}
	if err := r.Register(Tool{Name: "Bad Name", Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return nil, nil }}); err == nil {
		t.Fatal("invalid name accepted")
	}
	if err := r.Register(Tool{Name: "ok"}); err == nil {
		t.Fatal("nil handler accepted")
	}
	handler := func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }
	if err := r.Register(Tool{Name: "lowtool", Title: "Low", Handler: handler}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(Tool{Name: "lowtool", Handler: handler}); err == nil {
		t.Fatal("duplicate accepted")
	}
	tool, found := r.Get("lowtool")
	if !found || tool.Scope != ScopeRead || tool.Risk != RiskLow {
		t.Fatalf("defaults = %+v", tool)
	}
	if err := r.Register(Tool{Name: "high_a", Title: "HA", Description: "d", Risk: RiskHigh, Scope: ScopeOperate, Handler: handler, Parameters: Object(map[string]any{"n": IntProp("n", 1, 2)})}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(Tool{Name: "deploy_a", Risk: RiskHigh, Scope: ScopeDeploy, Handler: handler}); err != nil {
		t.Fatal(err)
	}
	if def := tool.Definition(); def.RequiresApproval || def.Name != "lowtool" {
		t.Fatalf("definition = %+v", def)
	}
	if def := (Tool{Name: "h", Risk: RiskHigh}).Definition(); !def.RequiresApproval {
		t.Fatal("high risk should require approval")
	}
	if def := (Tool{Name: "h"}).Definition(); def.RequiresApproval {
		t.Fatal("empty risk should not require approval")
	}
	fn := tool.FunctionDefinition()
	if fn["type"] != "function" {
		t.Fatalf("fn = %v", fn)
	}
	list := r.List([]Scope{ScopeRead})
	if len(list) != 1 || list[0].Name != "lowtool" {
		t.Fatalf("scoped list = %+v", list)
	}
	defs := r.Definitions([]Scope{ScopeOperate, ScopeDeploy})
	if len(defs) != 2 {
		t.Fatalf("defs = %+v", defs)
	}
	fns := r.FunctionDefinitions(nil)
	if len(fns) != 3 {
		t.Fatalf("fns = %d", len(fns))
	}
	if _, err := r.ValidateCall("missing", nil); !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("unknown tool = %v", err)
	}
	if _, err := r.ValidateCall("lowtool", nil); err != nil {
		t.Fatalf("nil args should be allowed: %v", err)
	}
	if _, err := r.ValidateCall("high_a", json.RawMessage("{\"n\":9}")); err == nil {
		t.Fatal("invalid args accepted")
	}
	if _, err := r.Execute(context.Background(), "missing", nil); err == nil {
		t.Fatal("execute unknown succeeded")
	}
	var invoked []string
	r.OnInvoke = func(name string, risk Risk, status string) { invoked = append(invoked, name+":"+status) }
	if result, err := r.Execute(context.Background(), "lowtool", nil); err != nil || result != "ok" {
		t.Fatalf("execute = %v %v", result, err)
	}
	if _, err := r.Execute(context.Background(), "high_a", json.RawMessage(`{"n":2}`)); err != nil {
		t.Fatalf("high_a execute = %v", err)
	}
	if err := r.Register(Tool{Name: "failing", Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return nil, errors.New("boom") }}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Execute(context.Background(), "failing", nil); err == nil {
		t.Fatal("expected handler error")
	}
	if len(invoked) != 3 || invoked[0] != "lowtool:completed" || invoked[1] != "high_a:completed" || invoked[2] != "failing:error" {
		t.Fatalf("invoked = %v", invoked)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("MustRegister should panic on duplicate")
			}
		}()
		r.MustRegister(Tool{Name: "lowtool", Handler: handler})
	}()
	for _, name := range []string{"", strings.Repeat("a", 65), "A", "has-dash", "1abc"} {
		if validToolName(name) {
			t.Fatalf("validToolName(%q) should be false", name)
		}
	}
	for _, name := range []string{"a", "a_b", "a1", strings.Repeat("a", 64)} {
		if !validToolName(name) {
			t.Fatalf("validToolName(%q) should be true", name)
		}
	}
	if p := BoolProp("flag"); p["type"] != "boolean" {
		t.Fatalf("BoolProp = %v", p)
	}
	if b := BoundedStringProp("d", 1, 2); b["maxLength"] != 2 {
		t.Fatalf("BoundedStringProp = %v", b)
	}
	if s := StringProp("d", "x", "y"); len(s["enum"].([]string)) != 2 {
		t.Fatalf("StringProp = %v", s)
	}
}

func TestCXValidateArgsExtras(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"items": map[string]any{"type": "array", "minItems": 1, "maxItems": 2, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 3}},
			"num":   map[string]any{"type": "number", "minimum": 1, "maximum": 5},
			"int":   map[string]any{"type": "integer", "minimum": 1},
			"bool":  map[string]any{"type": "boolean"},
			"free":  map[string]any{"type": "object"},
			"any":   map[string]any{},
			"mode":  map[string]any{"type": "string", "enum": []string{"a", "b"}},
		},
	}
	valid := []string{
		`{"items":["a","bc"],"num":2.5,"int":1,"bool":true,"free":{},"any":[1],"mode":"a"}`,
		`{"any":"x"}`,
	}
	for _, v := range valid {
		if err := ValidateArgs(schema, json.RawMessage(v)); err != nil {
			t.Fatalf("valid %s rejected: %v", v, err)
		}
	}
	invalid := []string{
		"not json", `{"items":[]}`, `{"items":["a","b","c"]}`, `{"items":[""]}`, `{"items":["abcd"]}`, `{"items":["a",1]}`, `{"items":"x"}`,
		`{"num":"x"}`, `{"num":0}`, `{"num":6}`, `{"int":1.2}`, `{"int":"x"}`, `{"int":0}`, `{"int":999999999999999999999999}`, `{"bool":"x"}`, `{"free":[]}`, `{"mode":"c"}`, "{} trailing",
	}
	for _, v := range invalid {
		if err := ValidateArgs(schema, json.RawMessage(v)); err == nil {
			t.Fatalf("invalid %s accepted", v)
		}
	}
	if err := ValidateArgs(map[string]any{"type": "number"}, json.RawMessage("1e999")); err == nil {
		t.Fatal("overflow number should be rejected")
	}
	if err := ValidateArgs(Object(map[string]any{"a": map[string]any{"type": "string"}}, "a"), json.RawMessage(`{}`)); err == nil {
		t.Fatal("required property missing should be rejected")
	}
}

func TestCXModelURLAndDecode(t *testing.T) {
	for _, bad := range []string{"", "ftp://example.com", "http://", "http://user:pass@example.com", "http://example.com?x=1", "http://example.com#frag", "://bad"} {
		if _, err := chatCompletionsURL(bad); err == nil {
			t.Fatalf("chatCompletionsURL(%q) should fail", bad)
		}
	}
	if u, err := chatCompletionsURL("https://example.com/v1/"); err != nil || u != "https://example.com/v1/chat/completions" {
		t.Fatalf("url = %q %v", u, err)
	}
	if u, err := chatCompletionsURL("https://example.com/v1/chat/completions"); err != nil || u != "https://example.com/v1/chat/completions" {
		t.Fatalf("existing suffix = %q %v", u, err)
	}
	if decodeContent(nil) != "" || decodeContent(json.RawMessage("null")) != "" || decodeContent(json.RawMessage("123")) != "" {
		t.Fatal("decodeContent empty cases")
	}
	if s := decodeContent(json.RawMessage(`"hello"`)); s != "hello" {
		t.Fatalf("string decode = %q", s)
	}
	blocks := decodeContent(json.RawMessage(`[{"type":"text","text":"a"},{"type":"output_text","text":"b"},{"type":"image","text":"c"}]`))
	if blocks != "ab" {
		t.Fatalf("blocks = %q", blocks)
	}
}

func TestCXOpenAIClientBranches(t *testing.T) {
	if _, err := (&OpenAIClient{BaseURL: "ftp://x", Model: "m"}).Chat(context.Background(), ChatRequest{}); err == nil {
		t.Fatal("invalid url should fail")
	}
	if _, err := (&OpenAIClient{BaseURL: "http://127.0.0.1:1"}).Chat(context.Background(), ChatRequest{}); err == nil {
		t.Fatal("missing model should fail")
	}
	if _, err := (&OpenAIClient{BaseURL: "http://127.0.0.1:1", Model: "m"}).Chat(context.Background(), ChatRequest{Tools: []map[string]any{{"bad": make(chan int)}}}); err == nil {
		t.Fatal("marshal error expected")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := server.URL
	server.Close()
	if _, err := (&OpenAIClient{BaseURL: closedURL, Model: "m"}).Chat(context.Background(), ChatRequest{}); err == nil {
		t.Fatal("connection error expected")
	}
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&OpenAIClient{BaseURL: slow.URL, Model: "m"}).Chat(ctx, ChatRequest{}); err == nil || !strings.Contains(err.Error(), "取消") {
		t.Fatalf("canceled err = %v", err)
	}

	cases := []struct {
		name   string
		status int
		ctype  string
		body   string
		ok     bool
	}{
		{"non-json", 400, "application/json", "oops", false},
		{"api-error", 400, "application/json", `{"error":{"message":"bad request"}}`, false},
		{"long-error", 500, "application/json", `{"error":{"message":"` + strings.Repeat("x", 400) + `"}}`, false},
		{"empty-error-status", 502, "text/plain", "bad", false},
		{"success-error-field", 200, "application/json", `{"error":{"message":"weird"}}`, false},
		{"success-no-choices", 200, "application/json", `{"choices":[]}`, false},
		{"success-invalid-json", 200, "application/json", "not-json", false},
		{"success-text", 200, "application/json", `{"choices":[{"finish_reason":"stop","message":{"content":"hi"}}]}`, true},
		{"success-blocks", 200, "application/json", `{"choices":[{"message":{"content":[{"type":"text","text":"a"}]}}]}`, true},
		{"success-toolcalls", 200, "application/json", `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"1","type":"","function":{"name":"do","arguments":""}},{"id":"2","type":"function","function":{"name":" ","arguments":"{}"}}]}}]}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer key" {
					t.Errorf("auth header = %q", r.Header.Get("Authorization"))
				}
				w.Header().Set("Content-Type", tc.ctype)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			resp, err := (&OpenAIClient{BaseURL: srv.URL + "/v1", APIKey: "key", Model: "m"}).Chat(context.Background(), ChatRequest{})
			if tc.ok {
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if tc.name == "success-toolcalls" {
					calls := resp.Message.ToolCalls
					if len(calls) != 1 || calls[0].ID != "1" || calls[0].Type != "function" || calls[0].Function.Arguments != "{}" {
						t.Fatalf("calls = %+v", calls)
					}
				}
			} else if err == nil {
				t.Fatal("expected error")
			}
		})
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req openAIRequest
		json.NewDecoder(r.Body).Decode(&req)
		if req.Model != "req-model" {
			t.Errorf("model = %q", req.Model)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	if _, err := (&OpenAIClient{BaseURL: srv.URL}).Chat(context.Background(), ChatRequest{Model: "req-model"}); err != nil {
		t.Fatal(err)
	}
}

type cxFailReader struct{}

func (cxFailReader) Read([]byte) (int, error) { return 0, errors.New("read boom") }

func TestCXReadChatStreamBranches(t *testing.T) {
	chunk1 := `{"choices":[{"delta":{"content":"he"}}]}`
	chunk2 := `{"choices":[{"delta":{"content":"llo","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"na","arguments":"{\"a\""}},{"index":1,"function":{"name":"b","arguments":"{}"}}]}}]}`
	chunk3 := `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"me","arguments":":1}"}}]},"finish_reason":"tool_calls"}]}`
	stream := "data: " + chunk1 + "\n\ndata: " + chunk2 + "\n\ndata: " + chunk3 + "\n\n"
	var deltas []string
	resp, err := readChatStream(strings.NewReader(stream), func(s string) { deltas = append(deltas, s) })
	if err != nil {
		t.Fatal(err)
	}
	if resp.Message.Content != "hello" || resp.FinishReason != "tool_calls" || len(resp.Message.ToolCalls) != 2 {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.Message.ToolCalls[0].Function.Name != "name" || resp.Message.ToolCalls[0].Function.Arguments != `{"a":1}` || resp.Message.ToolCalls[1].Function.Name != "b" {
		t.Fatalf("calls = %+v", resp.Message.ToolCalls)
	}
	if len(deltas) != 2 || deltas[0] != "he" || deltas[1] != "llo" {
		t.Fatalf("deltas = %v", deltas)
	}
	resp, err = readChatStream(strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\ndata: [DONE]\n\n"), nil)
	if err != nil || resp.Message.Content != "x" {
		t.Fatalf("done resp = %+v %v", resp, err)
	}
	if _, err := readChatStream(strings.NewReader(": comment\n\ndata: not-json\n\n"), nil); err == nil {
		t.Fatal("malformed expected error")
	}
	if _, err := readChatStream(strings.NewReader("data: {\"error\":{\"message\":\"bad\"}}\n\n"), nil); err == nil {
		t.Fatal("error chunk expected error")
	}
	if _, err := readChatStream(strings.NewReader("data: {\"choices\":[]}\n\n"), nil); err == nil {
		t.Fatal("unfinished stream expected error")
	}
	if _, err := readChatStream(strings.NewReader("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":200}]}}]}\n\n"), nil); err == nil {
		t.Fatal("invalid index expected error")
	}
	if _, err := readChatStream(strings.NewReader("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":-1}]}}]}\n\n"), nil); err == nil {
		t.Fatal("negative index expected error")
	}
	if _, err := readChatStream(strings.NewReader("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"), nil); err != nil {
		t.Fatalf("finish-only stream: %v", err)
	}
	if _, err := readChatStream(cxFailReader{}, nil); err == nil {
		t.Fatal("scanner read error expected")
	}
}

type cxFailingStore struct {
	memoryStore
	failSave   error
	failGet    string
	failList   error
	failLatest error
}

func (s *cxFailingStore) Save(run *Run) error {
	if s.failSave != nil {
		return s.failSave
	}
	return s.memoryStore.Save(run)
}
func (s *cxFailingStore) Get(id string) (*Run, error) {
	if id == s.failGet {
		return nil, errors.New("get boom")
	}
	return s.memoryStore.Get(id)
}
func (s *cxFailingStore) List(sessionID string, limit int) ([]Run, error) {
	if s.failList != nil {
		return nil, s.failList
	}
	return s.memoryStore.List(sessionID, limit)
}
func (s *cxFailingStore) Latest(sessionID string) (*Run, error) {
	if s.failLatest != nil {
		return nil, s.failLatest
	}
	return s.memoryStore.Latest(sessionID)
}

func TestCXRuntimeSmallHelpers(t *testing.T) {
	if _, ok := ExecutionFromContext(nil); ok {
		t.Fatal("nil context should not have execution")
	}
	if _, ok := ExecutionFromContext(context.Background()); ok {
		t.Fatal("plain context should not have execution")
	}
	ctx := withExecution(context.Background(), Execution{RunID: "r", SessionID: "s", Host: "h"})
	if ex, ok := ExecutionFromContext(ctx); !ok || ex.RunID != "r" || ex.Host != "h" {
		t.Fatalf("execution = %+v %v", ex, ok)
	}
	if id := newID(4); len(id) != 8 {
		t.Fatalf("newID = %q", id)
	}
	if id := newID(0); id != "" {
		t.Fatalf("newID(0) = %q", id)
	}
	registry := NewRegistry()
	rt := NewRuntime(newMemoryStore(), registry, func() (Model, string, error) { return &fakeModel{}, "m", nil })
	if rt.Registry() != registry {
		t.Fatal("registry mismatch")
	}
	rt.SetMaxIterations(0)
	if rt.maxIterations != 8 {
		t.Fatalf("max iterations = %d", rt.maxIterations)
	}
	rt.SetMaxIterations(3)
	if rt.maxIterations != 3 {
		t.Fatalf("max iterations = %d", rt.maxIterations)
	}

	if trimHistory(nil, 10) != nil {
		t.Fatal("empty history should be nil")
	}
	msgs := []Message{
		{Role: "tool", ToolCallID: "orphan"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "a"}, {ID: "b"}}},
		{Role: "tool", ToolCallID: "a"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "missing"}}},
		{Role: "user", Content: "later"},
	}
	trimmed := trimHistory(msgs, 10)
	if len(trimmed) != 2 || trimmed[0].Content != "hi" || trimmed[1].Content != "later" {
		t.Fatalf("trimmed = %+v", trimmed)
	}
	if got := trimHistory([]Message{{Role: "assistant", Content: "a"}, {Role: "user", Content: "b"}}, 1); len(got) != 1 || got[0].Content != "b" {
		t.Fatalf("limit trim = %+v", got)
	}
	if got := trimHistory([]Message{{Role: "assistant", Content: "a"}, {Role: "assistant", Content: "b"}}, 1); got != nil {
		t.Fatalf("no user boundary = %+v", got)
	}
	paired := trimHistory([]Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "a"}}},
		{Role: "tool", ToolCallID: "a", Content: "r"},
		{Role: "tool", ToolCallID: "unknown", Content: "u"},
	}, 10)
	if len(paired) != 3 || paired[0].Role != "user" || paired[1].Role != "assistant" || paired[2].Content != "r" {
		t.Fatalf("paired trim = %+v", paired)
	}
	calls := normalizeToolCalls([]ToolCall{
		{ID: "", Function: FunctionCall{Name: "a"}},
		{ID: "dup", Function: FunctionCall{Name: "b", Arguments: " "}},
		{ID: "dup", Function: FunctionCall{Name: "c"}},
	}, 2)
	if len(calls) != 3 || calls[0].ID == "" || calls[0].Function.Arguments != "{}" || calls[1].ID != "dup" || calls[2].ID == "dup" {
		t.Fatalf("calls = %+v", calls)
	}
	if got := encodeToolResult(make(chan int), nil); !strings.Contains(got, "结果无法序列化") {
		t.Fatalf("marshal fail result = %q", got)
	}
	if got := encodeToolResult(strings.Repeat("x", 25000), nil); !strings.Contains(got, "[已截断]") {
		t.Fatalf("truncate result len = %d", len(got))
	}
	if decodePreview(nil) != nil {
		t.Fatal("nil preview")
	}
	if got, ok := decodePreview(map[string]any{"a": 1}).(map[string]any); !ok || got["a"] == nil {
		t.Fatalf("preview map = %v", got)
	}
	if got := decodePreview(make(chan int)); got != nil {
		t.Fatalf("unmarshalable preview = %v", got)
	}
	if got, ok := decodePreview(strings.Repeat("x", 9000)).(map[string]any); !ok || got["truncated"] != true {
		t.Fatalf("large preview = %v", got)
	}
}

type cxBlockingModel struct {
	started chan struct{}
	release chan struct{}
}

func (m *cxBlockingModel) Chat(ctx context.Context, request ChatRequest) (ChatResponse, error) {
	select {
	case m.started <- struct{}{}:
	default:
	}
	<-m.release
	return finalResponse("done"), nil
}

func TestCXStartAndApproveErrors(t *testing.T) {
	store := newMemoryStore()
	modelErr := errors.New("model factory failed")
	rt := NewRuntime(store, NewRegistry(), func() (Model, string, error) { return nil, "", modelErr })
	if _, err := rt.Start(Input{Message: " "}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty message = %v", err)
	}
	if _, err := rt.Start(Input{Message: strings.Repeat("x", 8001)}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("too long = %v", err)
	}
	if _, err := rt.Start(Input{Message: "hi", SessionID: "bad id"}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("bad session = %v", err)
	}
	if _, err := rt.Start(Input{Message: "hi"}); !errors.Is(err, modelErr) {
		t.Fatalf("model error = %v", err)
	}

	blocking := &cxBlockingModel{started: make(chan struct{}), release: make(chan struct{})}
	rt2 := NewRuntime(store, NewRegistry(), func() (Model, string, error) { return blocking, "m", nil })
	run, err := rt2.Start(Input{Message: "hi", SessionID: "session-1"})
	if err != nil {
		t.Fatal(err)
	}
	<-blocking.started
	if _, err := rt2.Start(Input{Message: "again", SessionID: "session-1"}); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("busy err = %v", err)
	}
	close(blocking.release)
	waitForRun(t, rt2, run.ID, func(r *Run) bool { return IsTerminal(r.Status) })

	active := &Run{ID: "active", SessionID: "session-2", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	store.Save(active)
	rtBusy := NewRuntime(store, NewRegistry(), func() (Model, string, error) { return &fakeModel{}, "m", nil })
	if _, err := rtBusy.Start(Input{Message: "x", SessionID: "session-2"}); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("active latest busy = %v", err)
	}

	fs := &cxFailingStore{memoryStore: *newMemoryStore(), failLatest: errors.New("latest boom")}
	rtFail := NewRuntime(fs, NewRegistry(), func() (Model, string, error) { return &fakeModel{}, "m", nil })
	if _, err := rtFail.Start(Input{Message: "x", SessionID: "session-3"}); err == nil || !strings.Contains(err.Error(), "latest boom") {
		t.Fatalf("latest err = %v", err)
	}
	fs2 := &cxFailingStore{memoryStore: *newMemoryStore(), failSave: errors.New("save boom")}
	rtSave := NewRuntime(fs2, NewRegistry(), func() (Model, string, error) { return &fakeModel{}, "m", nil })
	if _, err := rtSave.Start(Input{Message: "x", SessionID: "session-4"}); err == nil || !strings.Contains(err.Error(), "save boom") {
		t.Fatalf("save err = %v", err)
	}
	store.Save(&Run{ID: "old", SessionID: "session-old", Status: StatusCompleted,
		Messages: []Message{{Role: "user", Content: "old q"}, {Role: "assistant", Content: "old a"}},
		CreatedAt: time.Now(), UpdatedAt: time.Now()})
	model := &fakeModel{responses: []ChatResponse{finalResponse("new a")}}
	rtHist := NewRuntime(store, NewRegistry(), func() (Model, string, error) { return model, "m", nil })
	startedRun, err := rtHist.Start(Input{Message: "new q", SessionID: "session-old"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rtHist, startedRun.ID, func(r *Run) bool { return IsTerminal(r.Status) })
	if len(model.requests) == 0 || len(model.requests[0].Messages) < 4 {
		t.Fatalf("history not loaded: %+v", model.requests)
	}
}

func TestCXApproveAndExecuteEdgeBranches(t *testing.T) {
	modelErr := errors.New("no model")
	rt := NewRuntime(newMemoryStore(), NewRegistry(), func() (Model, string, error) { return nil, "", modelErr })
	if _, err := rt.Approve("r", nil, nil); !errors.Is(err, modelErr) {
		t.Fatalf("approve model err = %v", err)
	}
	model := &fakeModel{}
	store := newMemoryStore()
	rt = NewRuntime(store, NewRegistry(), func() (Model, string, error) { return model, "m", nil })
	if _, err := rt.Approve("missing", nil, nil); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("expired = %v", err)
	}
	rt.pending["r1"] = []rawPending{{call: PendingCall{ID: "c1"}}}
	run := &Run{ID: "r1", SessionID: "s", Status: StatusRunning, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	store.Save(run)
	if _, err := rt.Approve("r1", nil, nil); !errors.Is(err, ErrNotAwaiting) {
		t.Fatalf("not awaiting = %v", err)
	}
	run.Status = StatusAwaitingApproval
	store.Save(run)
	if _, err := rt.Approve("r1", map[string]bool{}, nil); !errors.Is(err, ErrInvalidApproval) {
		t.Fatalf("missing decision = %v", err)
	}
	rt.pending["r1"] = []rawPending{{call: PendingCall{ID: "c1", Name: "tool"}, args: json.RawMessage(`{"password":"DOCKDOG_SECRET_DB"}`)}}
	if _, err := rt.Approve("r1", map[string]bool{"c1": true}, nil); !errors.Is(err, ErrInvalidApproval) {
		t.Fatalf("missing secret = %v", err)
	}
	if _, err := rt.Approve("r1", map[string]bool{"c1": true}, map[string]map[string]string{"c1": {"DOCKDOG_SECRET_DB": " "}}); err == nil || !strings.Contains(err.Error(), "tool") {
		t.Fatalf("missing secret label = %v", err)
	}
	fs := &cxFailingStore{memoryStore: *newMemoryStore(), failGet: "r2"}
	rt.store = fs
	rt.pending["r2"] = []rawPending{{call: PendingCall{ID: "c1"}}}
	if _, err := rt.Approve("r2", nil, nil); err == nil || !strings.Contains(err.Error(), "get boom") {
		t.Fatalf("approve get err = %v", err)
	}
	fsSave := &cxFailingStore{memoryStore: *newMemoryStore()}
	rt.store = fsSave
	fsSave.memoryStore.Save(&Run{ID: "r3", SessionID: "s", Status: StatusAwaitingApproval, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	rt.pending["r3"] = []rawPending{{call: PendingCall{ID: "c1"}}}
	fsSave.failSave = errors.New("save boom")
	if _, err := rt.Approve("r3", map[string]bool{"c1": false}, nil); err == nil || !strings.Contains(err.Error(), "save boom") {
		t.Fatalf("approve save err = %v", err)
	}

	items := []rawPending{
		{call: PendingCall{ID: "a", Title: "T"}, args: json.RawMessage(`{"x":"DOCKDOG_SECRET_KNOWN","y":"DOCKDOG_SECRET_NEW"}`), reusable: map[string]string{"DOCKDOG_SECRET_KNOWN": "v"}},
		{call: PendingCall{ID: "b", Name: "n"}, args: json.RawMessage(`{}`)},
	}
	secrets, err := requiredSecrets(items, map[string]bool{"a": true, "b": false}, map[string]map[string]string{"a": {"DOCKDOG_SECRET_NEW": "newv"}})
	if err != nil || secrets["a"]["DOCKDOG_SECRET_NEW"] != "newv" || secrets["a"]["DOCKDOG_SECRET_KNOWN"] != "v" {
		t.Fatalf("secrets = %v %v", secrets, err)
	}
	if ids := decisionsFor(items, map[string]bool{"a": true}); !ids["a"] || ids["b"] {
		t.Fatalf("decisionsFor = %v", ids)
	}

	fsGet := &cxFailingStore{memoryStore: *newMemoryStore(), failGet: "bad"}
	rtGet := NewRuntime(fsGet, NewRegistry(), func() (Model, string, error) { return model, "m", nil })
	if _, err := rtGet.GetRun("bad"); err == nil {
		t.Fatal("getrun error expected")
	}
	fsGet2 := &cxFailingStore{memoryStore: *newMemoryStore()}
	rtGet2 := NewRuntime(fsGet2, NewRegistry(), func() (Model, string, error) { return model, "m", nil })
	fsGet2.Save(&Run{ID: "r", SessionID: "s", Status: StatusRunning, Reply: "stored", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	var builder strings.Builder
	builder.WriteString("live")
	rtGet2.replies["r"] = &builder
	if got, err := rtGet2.GetRun("r"); err != nil || got.Reply != "live" {
		t.Fatalf("live reply = %+v %v", got, err)
	}
	if list, err := rtGet2.ListRuns("", 5); err != nil || len(list) != 1 {
		t.Fatalf("listruns = %v %v", list, err)
	}
}

func TestCXExecuteBranches(t *testing.T) {
	newRT := func(t *testing.T, model Model, register func(*Registry)) (*Runtime, *memoryStore) {
		t.Helper()
		return newTestRuntime(t, model, register)
	}
	rt, store := newRT(t, &fakeModel{}, func(r *Registry) {})
	rt.execute("missing", &fakeModel{}, nil, nil)

	run := &Run{ID: "run-chat", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	store.Save(run)
	rt.execute(run.ID, &fakeModel{err: errors.New("chat boom")}, AllScopes(), nil)
	if got, _ := store.Get(run.ID); got.Status != StatusFailed || !strings.Contains(got.Error, "chat boom") {
		t.Fatalf("chat error run = %+v", got)
	}

	maxModel := &fakeModel{responses: []ChatResponse{toolCallResponse("c1", "lowtool", "{}"), toolCallResponse("c2", "lowtool", "{}")}}
	rt2, store2 := newRT(t, maxModel, func(r *Registry) {
		r.MustRegister(Tool{Name: "lowtool", Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }})
	})
	rt2.SetMaxIterations(1)
	run2 := &Run{ID: "run-max", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	store2.Save(run2)
	rt2.execute(run2.ID, maxModel, AllScopes(), nil)
	if got, _ := store2.Get(run2.ID); got.Status != StatusFailed || !strings.Contains(got.Error, "最大工具调用轮数") {
		t.Fatalf("max iterations run = %+v", got)
	}

	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("c1", "missing", "{}"),
		toolCallResponse("c2", "deploytool", "{}"),
		toolCallResponse("c3", "lowtool", "not-json"),
		toolCallResponse("c4", "risktool", "{}"),
		toolCallResponse("c5", "reuse", `{"password":"DOCKDOG_SECRET_KNOWN","token":"DOCKDOG_SECRET_UNKNOWN"}`),
		finalResponse(""),
	}}
	rt3, store3 := newRT(t, model, func(r *Registry) {
		r.MustRegister(
			Tool{Name: "lowtool", Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }, Parameters: Object(map[string]any{})},
			Tool{Name: "deploytool", Risk: RiskHigh, Scope: ScopeDeploy, Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }},
			Tool{Name: "risktool", Risk: RiskHigh, Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return nil, errors.New("boom") },
				Inspect: func(ctx context.Context, args json.RawMessage) (any, error) { return nil, errors.New("inspect boom") }},
			Tool{Name: "reuse", Risk: RiskHigh, Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil },
				ReuseSecrets: func(ctx context.Context, args json.RawMessage) map[string]string {
					return map[string]string{"DOCKDOG_SECRET_KNOWN": "v", "DOCKDOG_SECRET_UNKNOWN": " "}
				}},
		)
	})
	run3 := &Run{ID: "run-errors", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	store3.Save(run3)
	rt3.execute(run3.ID, model, []Scope{ScopeRead}, nil)
	got, _ := store3.Get(run3.ID)
	if got.Status != StatusAwaitingApproval || len(got.Pending) != 1 {
		t.Fatalf("expected one pending call: %+v", got)
	}
	pending := got.Pending[0]
	if len(pending.Secrets) != 1 || pending.Secrets[0] != "DOCKDOG_SECRET_UNKNOWN" || len(pending.ReusedSecrets) != 1 {
		t.Fatalf("pending secrets = %+v", pending)
	}
	if len(got.Steps) < 4 || got.Steps[0].Error == "" || got.Steps[1].Error == "" || got.Steps[2].Error == "" || got.Steps[3].Error != "inspect boom" {
		t.Fatalf("steps = %+v", got.Steps)
	}
	approved, err := rt3.Approve(run3.ID, map[string]bool{"c5": false}, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt3, approved.ID, func(r *Run) bool { return IsTerminal(r.Status) })
	final, _ := store3.Get(run3.ID)
	if final.Status != StatusCompleted || final.Reply != "任务已处理完成。" {
		t.Fatalf("final = %+v", final)
	}
	rejected := false
	for _, step := range final.Steps {
		if step.Status == StepRejected {
			rejected = true
		}
	}
	if !rejected {
		t.Fatalf("expected rejected step: %+v", final.Steps)
	}

	model4 := &fakeModel{responses: []ChatResponse{
		toolCallResponse("c1", "secretool", `{"password":"DOCKDOG_SECRET_DB"}`),
		finalResponse("ok"),
	}}
	rt4, store4 := newRT(t, model4, func(r *Registry) {
		r.MustRegister(Tool{Name: "secretool", Risk: RiskHigh, Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }})
	})
	run4 := &Run{ID: "run-secret", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	store4.Save(run4)
	rt4.execute(run4.ID, model4, AllScopes(), nil)
	if _, err := rt4.Approve(run4.ID, map[string]bool{"c1": true}, map[string]map[string]string{"c1": {"DOCKDOG_SECRET_DB": "s3cr3t"}}); err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt4, run4.ID, func(r *Run) bool { return IsTerminal(r.Status) })

	model5 := &fakeModel{responses: []ChatResponse{
		toolCallResponse("c1", "secretool", `{"password":"DOCKDOG_SECRET_DB"}`),
		finalResponse("ok"),
	}}
	rt5, store5 := newRT(t, model5, func(r *Registry) {
		r.MustRegister(Tool{Name: "secretool", Risk: RiskHigh, Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }})
	})
	run5 := &Run{ID: "run-missing-decision", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	store5.Save(run5)
	rt5.execute(run5.ID, model5, AllScopes(), nil)
	rt5.execute(run5.ID, model5, AllScopes(), &approvalInput{decisions: map[string]bool{}})
	if got, _ := store5.Get(run5.ID); got.Status != StatusFailed || !strings.Contains(got.Error, "审批决定不完整") {
		t.Fatalf("missing decision = %+v", got)
	}
	rt5.execute(run5.ID, model5, AllScopes(), &approvalInput{decisions: map[string]bool{}})
	if got, _ := store5.Get(run5.ID); got.Status != StatusFailed || !strings.Contains(got.Error, "审批操作已过期") {
		t.Fatalf("expired execute = %+v", got)
	}

	model6 := &fakeModel{responses: []ChatResponse{
		toolCallResponse("c1", "secretool", `{"password":"DOCKDOG_SECRET_DB"}`),
		finalResponse("ok"),
	}}
	rt6, store6 := newRT(t, model6, func(r *Registry) {
		r.MustRegister(Tool{Name: "secretool", Risk: RiskHigh, Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }})
	})
	run6 := &Run{ID: "run-missing-secret", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	store6.Save(run6)
	rt6.execute(run6.ID, model6, AllScopes(), nil)
	rt6.mu.Lock()
	rt6.pending[run6.ID] = []rawPending{{call: PendingCall{ID: "c1", Name: "secretool"}, args: json.RawMessage(`{"password":"DOCKDOG_SECRET_DB"}`)}}
	rt6.mu.Unlock()
	rt6.execute(run6.ID, model6, AllScopes(), &approvalInput{decisions: map[string]bool{"c1": true}, secrets: nil})
	got6, _ := store6.Get(run6.ID)
	if got6.Status != StatusCompleted {
		t.Fatalf("missing secrets run = %+v", got6)
	}
	foundSecretErr := false
	for _, step := range got6.Steps {
		if strings.Contains(step.Error, "审批未提供所需的密钥") {
			foundSecretErr = true
		}
	}
	if !foundSecretErr {
		t.Fatalf("expected missing secret tool error: %+v", got6.Steps)
	}

	fs := &cxFailingStore{memoryStore: *newMemoryStore()}
	rt7 := NewRuntime(fs, NewRegistry(), func() (Model, string, error) { return &fakeModel{}, "m", nil })
	fs.memoryStore.Save(&Run{ID: "run-save-fail", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	fs.failSave = errors.New("save fail")
	rt7.execute("run-save-fail", &fakeModel{responses: []ChatResponse{finalResponse("ok")}}, AllScopes(), nil)
	rt7.mu.Lock()
	if rt7.busy["s"] {
		t.Fatal("busy should be released")
	}
	rt7.mu.Unlock()

	approvalFail := &cxSwitchStore{memoryStore: *newMemoryStore(), failAt: 2}
	rt9 := NewRuntime(approvalFail, NewRegistry(), func() (Model, string, error) {
		return &fakeModel{responses: []ChatResponse{toolCallResponse("c1", "risky", "{}")}}, "m", nil
	})
	rt9.registry.MustRegister(Tool{Name: "risky", Risk: RiskHigh, Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }})
	approvalFail.memoryStore.Save(&Run{ID: "run-save-approval", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	rt9.execute("run-save-approval", &fakeModel{responses: []ChatResponse{toolCallResponse("c1", "risky", "{}")}}, AllScopes(), nil)
	if got, _ := approvalFail.Get("run-save-approval"); got.Status != StatusFailed || !strings.Contains(got.Error, "保存审批请求失败") {
		t.Fatalf("approval save failure run = %+v", got)
	}

	stepsFail := &cxSwitchStore{memoryStore: *newMemoryStore(), failAt: 2}
	rt10 := NewRuntime(stepsFail, NewRegistry(), func() (Model, string, error) { return &fakeModel{}, "m", nil })
	rt10.registry.MustRegister(Tool{Name: "lowtool", Handler: func(ctx context.Context, args json.RawMessage) (any, error) { return "ok", nil }})
	stepsFail.memoryStore.Save(&Run{ID: "run-save-steps", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	rt10.execute("run-save-steps", &fakeModel{responses: []ChatResponse{toolCallResponse("c1", "lowtool", "{}")}}, AllScopes(), nil)
	if got, _ := stepsFail.Get("run-save-steps"); got.Status != StatusFailed || !strings.Contains(got.Error, "保存运行记录失败") {
		t.Fatalf("steps save failure run = %+v", got)
	}

	completionFail := &cxStatusFailStore{memoryStore: *newMemoryStore()}
	rt11 := NewRuntime(completionFail, NewRegistry(), func() (Model, string, error) { return &fakeModel{}, "m", nil })
	completionFail.memoryStore.Save(&Run{ID: "run-complete-fail", SessionID: "s", Status: StatusQueued, Prompt: "p", CreatedAt: time.Now(), UpdatedAt: time.Now()})
	rt11.execute("run-complete-fail", &fakeModel{responses: []ChatResponse{finalResponse("ok")}}, AllScopes(), nil)
	rt11.mu.Lock()
	if rt11.busy["s"] {
		t.Fatal("busy should be released after completion save failure")
	}
	rt11.mu.Unlock()
}

type cxSwitchStore struct {
	memoryStore
	saves  int
	failAt int
}

func (s *cxSwitchStore) Save(run *Run) error {
	s.saves++
	if s.saves == s.failAt {
		return errors.New("fail at save")
	}
	return s.memoryStore.Save(run)
}

type cxStatusFailStore struct {
	memoryStore
}

func (s *cxStatusFailStore) Save(run *Run) error {
	if run.Status == StatusCompleted {
		return errors.New("complete save failed")
	}
	return s.memoryStore.Save(run)
}

func TestCXTypesCoverage(t *testing.T) {
	if (*Run)(nil).Clone() != nil {
		t.Fatal("nil clone")
	}
	cloned := (&Run{ID: "a", Steps: []Step{{Result: make(chan int)}}}).Clone()
	if cloned == nil || cloned.ID != "a" {
		t.Fatalf("clone with marshal error = %+v", cloned)
	}
	cloned2 := (&Run{ID: "b", Messages: []Message{{Role: "user", Content: "hi"}}}).Clone()
	if cloned2 == nil || cloned2.Steps == nil {
		t.Fatalf("clone = %+v", cloned2)
	}
	if !IsActive(StatusQueued) || !IsActive(StatusRunning) || !IsActive(StatusAwaitingApproval) || IsActive(StatusCompleted) || IsActive(StatusFailed) {
		t.Fatal("IsActive")
	}
	if !IsTerminal(StatusCompleted) || !IsTerminal(StatusFailed) || IsTerminal(StatusRunning) {
		t.Fatal("IsTerminal")
	}
	if string(RedactArguments(nil)) != "{}" || string(RedactArguments(json.RawMessage("bad"))) != "{}" {
		t.Fatal("redact invalid args")
	}
	if got := string(RedactArguments(json.RawMessage(`{"yaml":123,"password":123,"list":[{"token":"x"}],"ok":"v"}`))); !strings.Contains(got, "已隐藏") || !strings.Contains(got, "yaml") {
		t.Fatalf("redact = %s", got)
	}
	if got := string(RedactArguments(json.RawMessage(`{"yaml":"password: DOCKDOG_SECRET_DB"}`))); !strings.Contains(got, "DOCKDOG_SECRET_DB") {
		t.Fatalf("placeholder redaction = %s", got)
	}
	for _, key := range []string{"PASSWORD", "my_secret", "access_token", "api_key", "apikey", "private_key", "access_key", "credential"} {
		if !IsSecretKey(key) {
			t.Fatalf("IsSecretKey(%q) false", key)
		}
	}
	if IsSecretKey("username") || IsSecretKey("tz") {
		t.Fatal("non-secret key detected")
	}
	if !ValidSecretName("DOCKDOG_SECRET_DB_1") || ValidSecretName("DOCKDOG_SECRET_") || ValidSecretName("DOCKDOG_SECRET_db") || ValidSecretName("DOCKDOG_SECRET_"+strings.Repeat("A", 70)) {
		t.Fatal("ValidSecretName")
	}
	if got := SecretPlaceholders([]byte("nothing")); got != nil {
		t.Fatalf("placeholders = %v", got)
	}
	if got := SecretPlaceholders([]byte("DOCKDOG_SECRET_A DOCKDOG_SECRET_B DOCKDOG_SECRET_A")); len(got) != 2 || got[0] != "DOCKDOG_SECRET_A" || got[1] != "DOCKDOG_SECRET_B" {
		t.Fatalf("placeholders = %v", got)
	}
	raw := json.RawMessage(`{"a":"DOCKDOG_SECRET_X","b":"DOCKDOG_SECRET_Y"}`)
	if out, missing := ApplySecrets(json.RawMessage(`{}`), nil); string(out) != "{}" || missing != nil {
		t.Fatalf("no placeholders = %s %v", out, missing)
	}
	if out, missing := ApplySecrets(raw, nil); string(out) != string(raw) || len(missing) != 2 {
		t.Fatalf("all missing = %s %v", out, missing)
	}
	out, missing := ApplySecrets(raw, map[string]string{"DOCKDOG_SECRET_X": "a\"b\n"})
	if len(missing) != 1 || missing[0] != "DOCKDOG_SECRET_Y" {
		t.Fatalf("partial missing = %v", missing)
	}
	var decoded map[string]string
	if err := json.Unmarshal(out, &decoded); err != nil || decoded["a"] != "a\"b\n" {
		t.Fatalf("apply secrets = %s %v", out, err)
	}
	text := strings.Join([]string{
		"", "# comment", "password=plain", `token="DOCKDOG_SECRET_A"`, "API_KEY=${DOCKDOG_SECRET_B}", "list:",
		"- password=plain", "  SECRET: plain", "  TZ: UTC", "  KEY: DOCKDOG_SECRET_C", "normal=value", "- name: x",
	}, "\n")
	red := RedactConfigText(text)
	if strings.Contains(red, "plain") || !strings.Contains(red, "DOCKDOG_SECRET_A") || !strings.Contains(red, "DOCKDOG_SECRET_B") || !strings.Contains(red, "DOCKDOG_SECRET_C") {
		t.Fatalf("redact config:\n%s", red)
	}
	if !strings.Contains(red, "# comment") || !strings.Contains(red, "TZ: UTC") || !strings.Contains(red, "normal=value") {
		t.Fatalf("redact config kept normal lines:\n%s", red)
	}
	if RedactEnvText("A=1") != "A=1" {
		t.Fatal("RedactEnvText")
	}
	sanitized := sanitizeToolCalls([]ToolCall{{Function: FunctionCall{Arguments: `{"password":"x"}`}}})
	if strings.Contains(sanitized[0].Function.Arguments, "x") {
		t.Fatalf("sanitize = %s", sanitized[0].Function.Arguments)
	}
	if truncateText("short", 10) != "short" || truncateText("abc", 0) != "" || truncateText("abcdef", 4) != "abcd…[已截断]" {
		t.Fatal("truncateText basic")
	}
	if got := truncateText("你好", 4); got != "你…[已截断]" {
		t.Fatalf("truncate utf8 = %q", got)
	}
	if got := compactJSON(map[string]any{"a": 1}, 100); string(got) != `{"a":1}` {
		t.Fatalf("compact = %s", got)
	}
	large := compactJSON(strings.Repeat("x", 200), 50)
	if !strings.Contains(string(large), "truncated") {
		t.Fatalf("compact large = %s", large)
	}
	if got := compactJSON(make(chan int), 50); string(got) != "null" {
		t.Fatalf("compact error = %s", got)
	}
	d := Tool{Name: "t", Risk: RiskHigh}.Definition()
	if !d.RequiresApproval || d.Name != "t" {
		t.Fatalf("definition = %+v", d)
	}
	if fd := (Tool{Name: "t"}).FunctionDefinition(); fd["type"] != "function" {
		t.Fatalf("fn def = %v", fd)
	}
	r := NewRegistry()
	if _, err := r.Execute(context.Background(), "none", nil); err == nil {
		t.Fatal("unknown execute")
	}
	_ = fmt.Sprint("done")
}