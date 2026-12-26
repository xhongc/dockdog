package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunShowsReplyBeforeModelFinishes(t *testing.T) {
	finish := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request openAIRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || !request.Stream {
			t.Error("expected a streaming request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			return
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\" world\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	store := newMemoryStore()
	runtime := NewRuntime(store, NewRegistry(), func() (Model, string, error) {
		return &OpenAIClient{BaseURL: server.URL}, "test-model", nil
	})
	run, err := runtime.Start(Input{Message: "hi", Scopes: AllScopes()})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, runtime, run.ID, func(run *Run) bool {
		return run.Status == StatusRunning && run.Reply == "Hello"
	})
	close(finish)
	completed := waitForRun(t, runtime, run.ID, func(run *Run) bool { return IsTerminal(run.Status) })
	if completed.Status != StatusCompleted || completed.Reply != "Hello world" {
		t.Fatalf("completed run = %+v", completed)
	}
}

type memoryStore struct {
	mu   sync.Mutex
	runs map[string]*Run
}

func newMemoryStore() *memoryStore { return &memoryStore{runs: map[string]*Run{}} }

func (s *memoryStore) Save(run *Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs[run.ID] = run.Clone()
	return nil
}

func (s *memoryStore) Get(id string) (*Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	run, ok := s.runs[id]
	if !ok {
		return nil, ErrRunNotFound
	}
	return run.Clone(), nil
}

func (s *memoryStore) List(sessionID string, limit int) ([]Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	items := make([]Run, 0)
	for _, run := range s.runs {
		if sessionID == "" || run.SessionID == sessionID {
			items = append(items, *run.Clone())
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UpdatedAt.Before(items[j].UpdatedAt) })
	if len(items) > limit && limit > 0 {
		items = items[len(items)-limit:]
	}
	return items, nil
}

func (s *memoryStore) Latest(sessionID string) (*Run, error) {
	items, _ := s.List(sessionID, 1)
	if len(items) == 0 {
		return nil, ErrRunNotFound
	}
	return &items[0], nil
}

func (s *memoryStore) FailInterrupted() error { return nil }

type fakeModel struct {
	mu        sync.Mutex
	responses []ChatResponse
	requests  []ChatRequest
	err       error
}

func (m *fakeModel) Chat(_ context.Context, request ChatRequest) (ChatResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = append(m.requests, request)
	if m.err != nil {
		return ChatResponse{}, m.err
	}
	if len(m.responses) == 0 {
		return ChatResponse{}, errors.New("no fake response left")
	}
	response := m.responses[0]
	m.responses = m.responses[1:]
	return response, nil
}

func toolCallResponse(id, name, arguments string) ChatResponse {
	return ChatResponse{Message: Message{Role: "assistant", ToolCalls: []ToolCall{{
		ID: id, Type: "function", Function: FunctionCall{Name: name, Arguments: arguments},
	}}}}
}

func finalResponse(text string) ChatResponse {
	return ChatResponse{Message: Message{Role: "assistant", Content: text}}
}

func waitForRun(t *testing.T, runtime *Runtime, id string, predicate func(*Run) bool) *Run {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		run, err := runtime.GetRun(id)
		if err == nil && predicate(run) {
			return run
		}
		time.Sleep(5 * time.Millisecond)
	}
	run, _ := runtime.GetRun(id)
	t.Fatalf("run did not reach expected state: %+v", run)
	return nil
}

func newTestRuntime(t *testing.T, model Model, register func(*Registry)) (*Runtime, *memoryStore) {
	t.Helper()
	registry := NewRegistry()
	register(registry)
	store := newMemoryStore()
	runtime := NewRuntime(store, registry, func() (Model, string, error) { return model, "fake-model", nil })
	return runtime, store
}

func TestValidateArgsAndRedaction(t *testing.T) {
	schema := Object(map[string]any{
		"name":  BoundedStringProp("name", 1, 10),
		"count": IntProp("count", 1, 3),
		"mode":  StringProp("mode", "a", "b"),
	}, "name")
	valid := []string{`{"name":"ok","count":2,"mode":"a"}`, `{"name":"ok"}`}
	for _, input := range valid {
		if err := ValidateArgs(schema, json.RawMessage(input)); err != nil {
			t.Fatalf("valid args rejected: %s: %v", input, err)
		}
	}
	invalid := []string{`[]`, `{"count":1}`, `{"name":"ok","extra":1}`, `{"name":"ok","count":4}`, `{"name":"ok","count":1.5}`, `{"name":"ok","mode":"c"}`, `{"name":""}`, `{"name":"ok"} {}`}
	for _, input := range invalid {
		if err := ValidateArgs(schema, json.RawMessage(input)); err == nil {
			t.Fatalf("invalid args accepted: %s", input)
		}
	}

	redacted := RedactArguments(json.RawMessage(`{"name":"db","password":"top-secret","nested":{"apiKey":"abc"},"environment":"DB_PASSWORD=plain\nTZ=UTC","yaml":"services:\n  db:\n    environment:\n      MYSQL_ROOT_PASSWORD: plain\n      TZ: UTC"}`))
	text := string(redacted)
	for _, secret := range []string{"top-secret", `"abc"`, "DB_PASSWORD=plain", "MYSQL_ROOT_PASSWORD: plain"} {
		if strings.Contains(text, secret) {
			t.Fatalf("redaction leaked %q in %s", secret, text)
		}
	}
	if !strings.Contains(text, "TZ=UTC") || !strings.Contains(text, "TZ: UTC") || !strings.Contains(text, `"name":"db"`) {
		t.Fatalf("redaction removed non-secret data: %s", text)
	}
}

func TestRuntimeExecutesReadToolsThenReplies(t *testing.T) {
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-1", "system_status", `{}`),
		finalResponse("一切正常。"),
	}}
	var calls int
	runtime, _ := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "system_status", Title: "系统状态", Description: "status", Risk: RiskLow, Scope: ScopeRead,
			Parameters: Object(map[string]any{}),
			Handler: func(context.Context, json.RawMessage) (any, error) {
				calls++
				return map[string]any{"running": 2}, nil
			},
		})
	})
	run, err := runtime.Start(Input{Message: "检查 NAS", Scopes: AllScopes()})
	if err != nil {
		t.Fatal(err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if finished.Status != StatusCompleted || finished.Reply != "一切正常。" || calls != 1 {
		t.Fatalf("unexpected run: %+v calls=%d", finished, calls)
	}
	if len(finished.Steps) != 1 || finished.Steps[0].Status != StepCompleted {
		t.Fatalf("unexpected steps: %+v", finished.Steps)
	}
	if len(model.requests) != 2 {
		t.Fatalf("model request count = %d", len(model.requests))
	}
	first := model.requests[0]
	if len(first.Messages) == 0 || first.Messages[0].Role != "system" || len(first.Tools) != 1 {
		t.Fatalf("model request missing system prompt or tools: %+v", first)
	}
	second := model.requests[1]
	if last := second.Messages[len(second.Messages)-1]; last.Role != "tool" || !strings.Contains(last.Content, `"running":2`) {
		t.Fatalf("tool result not sent back to model: %+v", last)
	}
}

func TestRuntimePausesForApprovalAndKeepsSecretsOutOfPersistence(t *testing.T) {
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-danger", "dangerous_change", `{"target":"db","password":"raw-secret"}`),
		finalResponse("变更已执行。"),
	}}
	var gotPassword string
	runtime, _ := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "dangerous_change", Title: "危险操作", Description: "changes", Risk: RiskHigh, Scope: ScopeOperate,
			Parameters: Object(map[string]any{
				"target": StringProp("target"), "password": StringProp("password"),
			}, "target", "password"),
			Inspect: func(context.Context, json.RawMessage) (any, error) {
				return map[string]any{"target": "db", "impact": "重启数据库"}, nil
			},
			Handler: func(_ context.Context, raw json.RawMessage) (any, error) {
				var args map[string]string
				_ = json.Unmarshal(raw, &args)
				gotPassword = args["password"]
				return map[string]any{"changed": args["target"]}, nil
			},
		})
	})
	run, err := runtime.Start(Input{Message: "修改数据库", Scopes: AllScopes()})
	if err != nil {
		t.Fatal(err)
	}
	waiting := waitForRun(t, runtime, run.ID, func(item *Run) bool { return item.Status == StatusAwaitingApproval })
	if gotPassword != "" {
		t.Fatal("high-risk handler ran before approval")
	}
	if len(waiting.Pending) != 1 || waiting.Pending[0].ID != "call-danger" {
		t.Fatalf("pending calls = %+v", waiting.Pending)
	}
	if strings.Contains(string(waiting.Pending[0].Arguments), "raw-secret") {
		t.Fatalf("pending arguments leaked secret: %s", waiting.Pending[0].Arguments)
	}
	for _, message := range waiting.Messages {
		if strings.Contains(message.Content, "raw-secret") {
			t.Fatal("persisted message leaked secret")
		}
		for _, call := range message.ToolCalls {
			if strings.Contains(call.Function.Arguments, "raw-secret") {
				t.Fatal("persisted tool call leaked secret")
			}
		}
	}
	if _, err := runtime.Start(Input{SessionID: run.SessionID, Message: "再来一次", Scopes: AllScopes()}); !errors.Is(err, ErrSessionBusy) {
		t.Fatalf("busy session accepted concurrent start: %v", err)
	}
	if _, err := runtime.Approve(run.ID, map[string]bool{}, nil); !errors.Is(err, ErrInvalidApproval) {
		t.Fatalf("incomplete decisions accepted: %v", err)
	}
	if _, err := runtime.Approve(run.ID, map[string]bool{"call-danger": true}, nil); err != nil {
		t.Fatal(err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if finished.Status != StatusCompleted || finished.Reply != "变更已执行。" || gotPassword != "raw-secret" {
		t.Fatalf("approved run failed: %+v password=%q", finished, gotPassword)
	}
	if len(finished.Steps) != 1 || finished.Steps[0].Status != StepCompleted {
		t.Fatalf("approved step = %+v", finished.Steps)
	}

	// A follow-up turn in the same session receives the prior conversation.
	model.responses = []ChatResponse{finalResponse("继续完成。")}
	next, err := runtime.Start(Input{SessionID: run.SessionID, Message: "继续", Scopes: AllScopes()})
	if err != nil {
		t.Fatalf("session was not released after completion: %v", err)
	}
	waitForRun(t, runtime, next.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	model.mu.Lock()
	defer model.mu.Unlock()
	last := model.requests[len(model.requests)-1]
	if len(last.Messages) < 5 || last.Messages[1].Role != "user" || last.Messages[1].Content != "修改数据库" {
		t.Fatalf("follow-up did not include session history: %+v", last.Messages)
	}
}

func TestRuntimeRejectedApprovalDoesNotExecuteTool(t *testing.T) {
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-stop", "dangerous_change", `{"target":"web","password":"x"}`),
		finalResponse("已取消，没有修改。"),
	}}
	executed := false
	runtime, _ := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "dangerous_change", Title: "危险操作", Description: "changes", Risk: RiskHigh, Scope: ScopeOperate,
			Parameters: Object(map[string]any{"target": StringProp("target"), "password": StringProp("password")}, "target", "password"),
			Inspect:    func(context.Context, json.RawMessage) (any, error) { return map[string]any{"impact": "停止"}, nil },
			Handler: func(context.Context, json.RawMessage) (any, error) {
				executed = true
				return map[string]any{"ok": true}, nil
			},
		})
	})
	run, _ := runtime.Start(Input{Message: "停止服务", Scopes: AllScopes()})
	waitForRun(t, runtime, run.ID, func(item *Run) bool { return item.Status == StatusAwaitingApproval })
	if _, err := runtime.Approve(run.ID, map[string]bool{"call-stop": false}, nil); err != nil {
		t.Fatal(err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if executed || finished.Steps[0].Status != StepRejected || finished.Status != StatusCompleted {
		t.Fatalf("rejected call outcome = executed:%v run:%+v", executed, finished)
	}
}

func TestRuntimeScopeAndInspectFailuresBecomeToolErrors(t *testing.T) {
	model := &fakeModel{responses: []ChatResponse{
		{Message: Message{Role: "assistant", ToolCalls: []ToolCall{
			{ID: "call-scope", Function: FunctionCall{Name: "dangerous_change", Arguments: `{"target":"web"}`}},
			{ID: "call-invalid", Function: FunctionCall{Name: "preflight", Arguments: `{"name":""}`}},
		}}},
		finalResponse("无法执行这些操作。"),
	}}
	runtime, _ := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "dangerous_change", Title: "危险操作", Description: "changes", Risk: RiskHigh, Scope: ScopeOperate,
			Parameters: Object(map[string]any{"target": StringProp("target")}, "target"),
			Handler:    func(context.Context, json.RawMessage) (any, error) { return nil, errors.New("must not run") },
		})
		registry.MustRegister(Tool{
			Name: "preflight", Title: "预检", Description: "preflight", Risk: RiskLow, Scope: ScopeRead,
			Parameters: Object(map[string]any{"name": BoundedStringProp("name", 1, 10)}, "name"),
			Handler:    func(context.Context, json.RawMessage) (any, error) { return nil, errors.New("must not run") },
		})
	})
	run, _ := runtime.Start(Input{Message: "测试", Scopes: []Scope{ScopeRead}})
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if finished.Status != StatusCompleted || len(finished.Steps) != 2 {
		t.Fatalf("run = %+v", finished)
	}
	if finished.Steps[0].Status != StepError || !strings.Contains(finished.Steps[0].Error, "operate") || finished.Steps[1].Status != StepError {
		t.Fatalf("tool errors = %+v", finished.Steps)
	}
	model.mu.Lock()
	defer model.mu.Unlock()
	if len(model.requests[0].Tools) != 1 {
		t.Fatalf("tools outside caller scope were offered to the model: %+v", model.requests[0].Tools)
	}
}

func TestApprovalExpiresWhenRuntimeRestarts(t *testing.T) {
	store := newMemoryStore()
	registry := NewRegistry()
	registry.MustRegister(Tool{
		Name: "dangerous_change", Title: "危险操作", Description: "changes", Risk: RiskHigh, Scope: ScopeOperate,
		Parameters: Object(map[string]any{"target": StringProp("target")}, "target"),
		Inspect:    func(context.Context, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil },
		Handler:    func(context.Context, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil },
	})
	model := &fakeModel{responses: []ChatResponse{toolCallResponse("call-1", "dangerous_change", `{"target":"db"}`)}}
	first := NewRuntime(store, registry, func() (Model, string, error) { return model, "fake-model", nil })
	run, _ := first.Start(Input{Message: "操作", Scopes: AllScopes()})
	waitForRun(t, first, run.ID, func(item *Run) bool { return item.Status == StatusAwaitingApproval })

	restarted := NewRuntime(store, registry, func() (Model, string, error) { return model, "fake-model", nil })
	if _, err := restarted.Approve(run.ID, map[string]bool{"call-1": true}, nil); !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("approval after restart = %v", err)
	}
}

func TestOpenAIClientSendsToolsAndParsesToolCalls(t *testing.T) {
	var path string
	var requestBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("authorization header = %q", r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&requestBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_abc","type":"function","function":{"name":"system_status","arguments":"{}"}}]}}]}`))
	}))
	defer server.Close()
	client := &OpenAIClient{BaseURL: server.URL + "/v1/", APIKey: "test-key", Model: "test-model"}
	response, err := client.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}, Tools: []map[string]any{{"type": "function", "function": map[string]any{"name": "system_status"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/v1/chat/completions" || requestBody["model"] != "test-model" || requestBody["tools"] == nil {
		t.Fatalf("request path=%q body=%+v", path, requestBody)
	}
	if len(response.Message.ToolCalls) != 1 || response.Message.ToolCalls[0].Function.Name != "system_status" || response.Message.ToolCalls[0].ID != "call_abc" {
		t.Fatalf("tool calls = %+v", response.Message.ToolCalls)
	}

	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"bad key"}}`, http.StatusUnauthorized)
	})
	if _, err := client.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("HTTP error was not surfaced: %v", err)
	}
}

func TestSecretPlaceholderRedactionAndSubstitution(t *testing.T) {
	if !ValidSecretName("DOCKDOG_SECRET_DB_PASSWORD") || ValidSecretName("DOCKDOG_SECRET_db") || ValidSecretName("password") || ValidSecretName("DOCKDOG_SECRET_"+strings.Repeat("A", 80)) {
		t.Fatal("ValidSecretName accepted invalid placeholder names or rejected valid ones")
	}
	raw := json.RawMessage(`{"name":"db","environment":"MYSQL_ROOT_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\nMYSQL_PASSWORD=${DOCKDOG_SECRET_DB_PASSWORD}\nTZ=UTC","yaml":"services:\n  db:\n    environment:\n      MYSQL_ROOT_PASSWORD: \"DOCKDOG_SECRET_DB_PASSWORD\"\n      MYSQL_PASSWORD: ${DOCKDOG_SECRET_DB_PASSWORD}\n      TZ: UTC","note":"only DOCKDOG_SECRET_TIMEOUT left"}`)
	if got := SecretPlaceholders(raw); !slices.Equal(got, []string{"DOCKDOG_SECRET_DB_PASSWORD", "DOCKDOG_SECRET_TIMEOUT"}) {
		t.Fatalf("SecretPlaceholders = %v", got)
	}
	if got := SecretPlaceholders([]byte(`MYSQL_PASSWORD=dockdog_secret_x MY_DOCKDOG_SECRET_Y DOCKDOG_SECRET_Z_lower`)); len(got) != 0 {
		t.Fatalf("SecretPlaceholders matched non-placeholders: %v", got)
	}

	redacted := string(RedactArguments(raw))
	for _, want := range []string{"DOCKDOG_SECRET_DB_PASSWORD", "DOCKDOG_SECRET_TIMEOUT", `MYSQL_PASSWORD=${DOCKDOG_SECRET_DB_PASSWORD}`, `"name":"db"`, "TZ=UTC"} {
		if !strings.Contains(redacted, want) {
			t.Fatalf("redaction dropped %q in %s", want, redacted)
		}
	}
	if strings.Contains(redacted, "[已隐藏]") {
		t.Fatalf("placeholder-only config was hidden: %s", redacted)
	}

	secret := `p@ss"w\o$r'd`
	args, missing := ApplySecrets(raw, map[string]string{"DOCKDOG_SECRET_DB_PASSWORD": secret})
	if !slices.Equal(missing, []string{"DOCKDOG_SECRET_TIMEOUT"}) {
		t.Fatalf("missing placeholders = %v", missing)
	}
	var decoded struct {
		Name        string `json:"name"`
		Environment string `json:"environment"`
		YAML        string `json:"yaml"`
		Note        string `json:"note"`
	}
	if err := json.Unmarshal(args, &decoded); err != nil {
		t.Fatalf("substituted arguments are not valid JSON: %v", err)
	}
	if decoded.Name != "db" || decoded.Note != "only DOCKDOG_SECRET_TIMEOUT left" {
		t.Fatalf("unexpected substitution result: %+v", decoded)
	}
	wantEnv := "MYSQL_ROOT_PASSWORD=" + secret + "\nMYSQL_PASSWORD=${" + secret + "}\nTZ=UTC"
	if decoded.Environment != wantEnv {
		t.Fatalf("environment = %q, want %q", decoded.Environment, wantEnv)
	}
	if !strings.Contains(decoded.YAML, `MYSQL_ROOT_PASSWORD: "`+secret+`"`) || !strings.Contains(decoded.YAML, "MYSQL_PASSWORD: ${"+secret+"}") || !strings.Contains(decoded.YAML, "TZ: UTC") {
		t.Fatalf("yaml = %q", decoded.YAML)
	}
	if encoded, _ := json.Marshal(secret); strings.Contains(string(args), "DOCKDOG_SECRET_DB_PASSWORD") || !strings.Contains(string(args), string(encoded[1:len(encoded)-1])) {
		t.Fatalf("placeholder substitution did not happen: %s", args)
	}

	untouched, missing := ApplySecrets(raw, nil)
	if string(untouched) != string(raw) || !slices.Equal(missing, []string{"DOCKDOG_SECRET_DB_PASSWORD", "DOCKDOG_SECRET_TIMEOUT"}) {
		t.Fatalf("empty secrets changed arguments: %s missing=%v", untouched, missing)
	}
}

func TestRuntimeApprovalCollectsSecretPlaceholdersAndSubstitutesInMemory(t *testing.T) {
	const placeholder = "DOCKDOG_SECRET_DB_PASSWORD"
	const secret = "s3cr3t-P@ssw0rd-9x"
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-secret", "deploy_stub", `{"target":"db","password":"DOCKDOG_SECRET_DB_PASSWORD","environment":"DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\nTZ=UTC"}`),
		finalResponse("部署完成。"),
	}}
	var got map[string]string
	var host string
	runtime, store := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "deploy_stub", Title: "部署数据库", Description: "deploys", Risk: RiskHigh, Scope: ScopeDeploy,
			Parameters: Object(map[string]any{
				"target": StringProp("target"), "password": StringProp("password"), "environment": StringProp("environment"),
			}, "target", "password"),
			Inspect: func(ctx context.Context, _ json.RawMessage) (any, error) {
				execution, _ := ExecutionFromContext(ctx)
				host = execution.Host
				return map[string]any{"impact": "部署数据库"}, nil
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				execution, ok := ExecutionFromContext(ctx)
				if !ok || execution.RunID == "" || execution.Host != "nas.local:3000" {
					t.Errorf("tool context missing execution details: %+v", execution)
				}
				got = map[string]string{}
				_ = json.Unmarshal(raw, &got)
				return map[string]any{"ok": true}, nil
			},
		})
	})
	run, err := runtime.Start(Input{Message: "部署数据库", Scopes: AllScopes(), Host: "nas.local:3000"})
	if err != nil {
		t.Fatal(err)
	}
	waiting := waitForRun(t, runtime, run.ID, func(item *Run) bool { return item.Status == StatusAwaitingApproval })
	if host != "nas.local:3000" {
		t.Fatalf("inspect did not receive the caller host: %q", host)
	}
	if len(waiting.Pending) != 1 || !slices.Equal(waiting.Pending[0].Secrets, []string{placeholder}) {
		t.Fatalf("pending call secrets = %+v", waiting.Pending)
	}
	if !strings.Contains(string(waiting.Pending[0].Arguments), placeholder) {
		t.Fatalf("placeholder was not preserved in pending arguments: %s", waiting.Pending[0].Arguments)
	}

	decisions := map[string]bool{"call-secret": true}
	if _, err := runtime.Approve(run.ID, decisions, nil); !errors.Is(err, ErrInvalidApproval) {
		t.Fatalf("approval without secrets = %v", err)
	}
	if _, err := runtime.Approve(run.ID, decisions, map[string]map[string]string{"call-secret": {placeholder: "   "}}); !errors.Is(err, ErrInvalidApproval) {
		t.Fatalf("approval with blank secret = %v", err)
	}
	if got != nil {
		t.Fatal("handler ran for an invalid approval")
	}
	still, _ := runtime.GetRun(run.ID)
	if still.Status != StatusAwaitingApproval {
		t.Fatalf("run left awaiting_approval after a rejected approval: %s", still.Status)
	}
	if _, err := runtime.Approve(run.ID, decisions, map[string]map[string]string{"call-secret": {placeholder: secret}}); err != nil {
		t.Fatal(err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if finished.Status != StatusCompleted || finished.Reply != "部署完成。" {
		t.Fatalf("approved run failed: %+v", finished)
	}
	if got["target"] != "db" || got["password"] != secret || got["environment"] != "DB_PASSWORD="+secret+"\nTZ=UTC" {
		t.Fatalf("handler did not receive substituted arguments: %+v", got)
	}

	persisted, err := store.Get(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(persisted)
	if strings.Contains(string(data), secret) {
		t.Fatalf("persisted run leaked the secret value: %s", data)
	}
	if !strings.Contains(string(data), placeholder) {
		t.Fatalf("persisted run lost the placeholder for display: %s", data)
	}
	model.mu.Lock()
	defer model.mu.Unlock()
	sent, _ := json.Marshal(model.requests)
	if strings.Contains(string(sent), secret) {
		t.Fatalf("secret value was sent to the model: %s", sent)
	}
}

func TestRuntimeRejectedCallDoesNotRequireSecrets(t *testing.T) {
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-reject", "deploy_stub", `{"password":"DOCKDOG_SECRET_DB_PASSWORD"}`),
		finalResponse("已取消。"),
	}}
	executed := false
	runtime, _ := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "deploy_stub", Title: "部署", Description: "deploys", Risk: RiskHigh, Scope: ScopeDeploy,
			Parameters: Object(map[string]any{"password": StringProp("password")}, "password"),
			Inspect:    func(context.Context, json.RawMessage) (any, error) { return map[string]any{"impact": "部署"}, nil },
			Handler: func(context.Context, json.RawMessage) (any, error) {
				executed = true
				return map[string]any{"ok": true}, nil
			},
		})
	})
	run, err := runtime.Start(Input{Message: "部署", Scopes: AllScopes()})
	if err != nil {
		t.Fatal(err)
	}
	waiting := waitForRun(t, runtime, run.ID, func(item *Run) bool { return item.Status == StatusAwaitingApproval })
	if len(waiting.Pending) != 1 || !slices.Equal(waiting.Pending[0].Secrets, []string{"DOCKDOG_SECRET_DB_PASSWORD"}) {
		t.Fatalf("pending = %+v", waiting.Pending)
	}
	if _, err := runtime.Approve(run.ID, map[string]bool{"call-reject": false}, nil); err != nil {
		t.Fatalf("rejected call demanded secrets: %v", err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if executed || finished.Status != StatusCompleted || finished.Steps[0].Status != StepRejected {
		t.Fatalf("rejected call outcome = executed:%v run:%+v", executed, finished)
	}
}

func TestRuntimeReusesKnownSecretsWithoutAsking(t *testing.T) {
	const keptPlaceholder = "DOCKDOG_SECRET_DB_PASSWORD"
	const keptSecret = "existing-db-secret-77"
	const newPlaceholder = "DOCKDOG_SECRET_DB_PASSWORD_NEW"
	const newSecret = "rotated-db-secret-88"
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-update", "deploy_stub", `{"environment":"DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\nDB_PASSWORD_NEW=DOCKDOG_SECRET_DB_PASSWORD_NEW"}`),
		finalResponse("更新完成。"),
	}}
	var got map[string]string
	runtime, store := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "deploy_stub", Title: "更新项目", Description: "updates", Risk: RiskHigh, Scope: ScopeDeploy,
			Parameters: Object(map[string]any{"environment": StringProp("environment")}, "environment"),
			ReuseSecrets: func(_ context.Context, _ json.RawMessage) map[string]string {
				// DOCKDOG_SECRET_UNUSED is not in the arguments and must be ignored.
				return map[string]string{keptPlaceholder: keptSecret, "DOCKDOG_SECRET_UNUSED": "unused"}
			},
			Handler: func(_ context.Context, raw json.RawMessage) (any, error) {
				got = map[string]string{}
				_ = json.Unmarshal(raw, &got)
				return map[string]any{"ok": true}, nil
			},
		})
	})
	run, err := runtime.Start(Input{Message: "更新项目", Scopes: AllScopes()})
	if err != nil {
		t.Fatal(err)
	}
	waiting := waitForRun(t, runtime, run.ID, func(item *Run) bool { return item.Status == StatusAwaitingApproval })
	if len(waiting.Pending) != 1 {
		t.Fatalf("pending calls = %+v", waiting.Pending)
	}
	call := waiting.Pending[0]
	if !slices.Equal(call.Secrets, []string{newPlaceholder}) || !slices.Equal(call.ReusedSecrets, []string{keptPlaceholder}) {
		t.Fatalf("pending call secrets = %v, reused = %v", call.Secrets, call.ReusedSecrets)
	}
	if data, _ := json.Marshal(waiting); strings.Contains(string(data), keptSecret) {
		t.Fatalf("pending run leaked the reused secret: %s", data)
	}

	// Only the new secret has to be supplied; the reused value is filled in memory.
	if _, err := runtime.Approve(run.ID, map[string]bool{"call-update": true}, map[string]map[string]string{"call-update": {newPlaceholder: newSecret}}); err != nil {
		t.Fatalf("approval with only the new secret failed: %v", err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if finished.Status != StatusCompleted || finished.Reply != "更新完成。" {
		t.Fatalf("approved run failed: %+v", finished)
	}
	if got["environment"] != "DB_PASSWORD="+keptSecret+"\nDB_PASSWORD_NEW="+newSecret {
		t.Fatalf("handler did not receive reused and new secrets: %+v", got)
	}
	persisted, err := store.Get(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := json.Marshal(persisted); strings.Contains(string(data), keptSecret) || strings.Contains(string(data), newSecret) {
		t.Fatalf("persisted run leaked a secret value: %s", data)
	}
	model.mu.Lock()
	defer model.mu.Unlock()
	if sent, _ := json.Marshal(model.requests); strings.Contains(string(sent), keptSecret) || strings.Contains(string(sent), newSecret) {
		t.Fatalf("secret value was sent to the model: %s", sent)
	}
}
