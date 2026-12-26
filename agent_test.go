package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateAgentFields(t *testing.T) {
	for _, schema := range []string{agentNoArgsSchema, agentNameSchema, agentComposeArgs, agentAskUserSchema} {
		if !json.Valid([]byte(schema)) {
			t.Errorf("invalid schema constant: %s", schema)
		}
	}
	for _, tool := range legacyAgentTools() {
		if !json.Valid([]byte(tool.Parameters)) {
			t.Errorf("tool %s has invalid parameters", tool.Name)
		}
	}
	valid := []agentField{{Key: "port", Label: "访问端口", How: "填写 1 到 65535，例如 8096", Why: "用于从 NAS 访问应用", Type: "port", Required: true}}
	if err := validateAgentFields(valid); err != nil {
		t.Fatalf("valid form rejected: %v", err)
	}
	for _, fields := range [][]agentField{
		nil,
		{{Key: "Port", Label: "端口", How: "8096", Why: "访问", Type: "port"}},
		{{Key: "port", Label: "端口", How: "8096", Why: "访问", Type: "file"}},
		{{Key: "password", Label: "管理员密码", How: "自行设置", Why: "用于登录", Type: "text"}},
		{{Key: "x", Label: "x", How: "x", Why: "x", Type: "select", Options: []string{"only"}}},
	} {
		if err := validateAgentFields(fields); err == nil {
			t.Fatalf("accepted invalid form: %+v", fields)
		}
	}
}

func TestAgentSessionEndpoints(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	id := strings.Repeat("ab", 24)
	now := time.Now().UTC()
	session := agentSession{
		ID: id, CreatedAt: now, UpdatedAt: now, Model: "test-model", Preview: "Deploy nginx",
		Messages: []llmMessage{
			{Role: "user", Content: `{"message":"Deploy nginx","answers":null}`},
			{Role: "assistant", Content: "你好"},
		},
		Fields: []agentField{{Key: "port", Label: "访问端口", How: "填写端口", Why: "访问应用", Type: "port", Required: true}},
	}
	if err := os.MkdirAll(agentSessionDir(), 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(session)
	if err := os.WriteFile(agentSessionPath(id), data, 0600); err != nil {
		t.Fatal(err)
	}
	token := createSession()
	defer revokeSession(token)
	call := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, path, nil)
		request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		response := httptest.NewRecorder()
		api(response, request)
		return response
	}
	response := call(http.MethodGet, "/api/ai/sessions/"+id)
	var view agentSessionView
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || len(view.Turns) != 2 || view.Turns[0].Content != "Deploy nginx" || len(view.Fields) != 1 {
		t.Fatalf("session restore returned %d: %s", response.Code, response.Body.String())
	}
	response = call(http.MethodGet, "/api/ai/sessions")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), id) || !strings.Contains(response.Body.String(), "Deploy nginx") {
		t.Fatalf("session list returned %d: %s", response.Code, response.Body.String())
	}
	response = call(http.MethodDelete, "/api/ai/sessions/"+id)
	if response.Code != http.StatusOK {
		t.Fatalf("session delete returned %d: %s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(agentSessionPath(id)); !os.IsNotExist(err) {
		t.Fatalf("session file still exists after delete: %v", err)
	}
	response = call(http.MethodGet, "/api/ai/sessions/"+strings.Repeat("zz", 24))
	if response.Code != http.StatusNotFound {
		t.Fatalf("unknown session returned %d", response.Code)
	}
}

func TestAgentChatRequiresLoginAndValidInput(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	request := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(`{"message":"deploy nginx"}`))
	response := httptest.NewRecorder()
	api(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", response.Code)
	}
	token := createSession()
	defer revokeSession(token)
	call := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(body))
		request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		response := httptest.NewRecorder()
		api(response, request)
		return response
	}
	if code := call(`{"message":""}`).Code; code != http.StatusBadRequest {
		t.Fatalf("empty message status = %d", code)
	}
	if code := call(`{"sessionId":"--help","message":"continue"}`).Code; code != http.StatusBadRequest {
		t.Fatalf("invalid session ID status = %d", code)
	}
	if code := call(`{"message":"hi","answers":{"BAD KEY":"x"}}`).Code; code != http.StatusBadRequest {
		t.Fatalf("invalid answers status = %d", code)
	}
	if code := call(`{"sessionId":"` + strings.Repeat("ef", 24) + `","message":"continue"}`).Code; code != http.StatusNotFound {
		t.Fatalf("missing session status = %d", code)
	}
}

// waitAgentRun 轮询运行快照直到结束，返回最终事件列表。
func waitAgentRun(t *testing.T, runID string) (string, []agentEvent) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		run, ok := loadAgentRun(runID)
		if !ok {
			t.Fatalf("run %s disappeared", runID)
		}
		status, events, _ := run.snapshot()
		if status != "running" && status != "awaiting_approval" {
			return status, events
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("run %s did not finish in time", runID)
	return "", nil
}

func eventTypes(events []agentEvent) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, event.Type)
	}
	return names
}

func TestAgentLoopWithFakeModel(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	fields := []agentField{{Key: "db_password", Label: "数据库密码", How: "自行设置强密码", Why: "数据库登录需要", Type: "password", Required: true}}
	fieldsJSON, _ := json.Marshal(map[string]any{"fields": fields})
	server := newFakeModel(t,
		sseResponse(sseText("我需要数据库密码。"), sseToolCall("ask_user", string(fieldsJSON))),
		sseResponse(sseText("收到，配置已确认。")),
		sseResponse(sseToolCall("deploy_draft", "{}")),
		sseResponse(sseText("没有草稿无法部署。")),
	)
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	token := createSession()
	defer revokeSession(token)
	post := func(t *testing.T, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		response := httptest.NewRecorder()
		api(response, request)
		return response
	}
	// 第一轮：ask_user 结束本轮
	response := post(t, "/api/ai/chat", `{"message":"部署一个带数据库的应用"}`)
	if response.Code != http.StatusAccepted {
		t.Fatalf("chat returned %d: %s", response.Code, response.Body.String())
	}
	var started struct {
		SessionID string `json:"sessionId"`
		RunID     string `json:"runId"`
	}
	if json.Unmarshal(response.Body.Bytes(), &started) != nil || started.SessionID == "" || started.RunID == "" {
		t.Fatalf("chat response: %s", response.Body.String())
	}
	status, events := waitAgentRun(t, started.RunID)
	if status != "done" {
		t.Fatalf("run status = %s, events: %+v", status, events)
	}
	names := eventTypes(events)
	if !strings.Contains(strings.Join(names, ","), "tool_call") || !strings.Contains(strings.Join(names, ","), "fields") {
		t.Fatalf("missing tool events: %v", names)
	}
	var fieldsEvent *agentEvent
	for index := range events {
		if events[index].Type == "fields" {
			fieldsEvent = &events[index]
		}
	}
	if fieldsEvent == nil || len(fieldsEvent.Fields) != 1 || fieldsEvent.Fields[0].Key != "db_password" {
		t.Fatalf("fields event: %+v", fieldsEvent)
	}
	// SSE 端点回放事件
	request := httptest.NewRequest(http.MethodGet, "/api/ai/runs/"+started.RunID+"/events", nil)
	request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	stream := httptest.NewRecorder()
	api(stream, request)
	if !strings.Contains(stream.Body.String(), "event: agent") || !strings.Contains(stream.Body.String(), `"type":"done"`) {
		t.Fatalf("SSE replay body: %s", stream.Body.String()[:min(400, stream.Body.Len())])
	}
	// 第二轮：提交表单答案，模型直接回复
	answers, _ := json.Marshal(map[string]string{"db_password": "DOCKDOG_SECRET_DB_PASSWORD"})
	response = post(t, "/api/ai/chat", fmt.Sprintf(`{"sessionId":%q,"message":"","answers":%s}`, started.SessionID, answers))
	if response.Code != http.StatusAccepted {
		t.Fatalf("second chat returned %d: %s", response.Code, response.Body.String())
	}
	var second struct {
		RunID string `json:"runId"`
	}
	if json.Unmarshal(response.Body.Bytes(), &second) != nil {
		t.Fatalf("second chat response: %s", response.Body.String())
	}
	status, events = waitAgentRun(t, second.RunID)
	if status != "done" {
		t.Fatalf("second run status = %s", status)
	}
	// 模型收到的答案里只有标记，没有真实密码
	session, err := loadAgentSession(started.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range session.Messages {
		if message.Role == "user" && strings.Contains(message.Content, "s3cret-value") {
			t.Fatalf("real secret leaked into session messages")
		}
		if message.Role == "user" && strings.Contains(message.Content, "DOCKDOG_SECRET_DB_PASSWORD") {
			found = true
		}
	}
	if !found {
		t.Fatal("marker answer missing from session messages")
	}
	// 第三轮：deploy_draft 没有草稿，工具报错回给模型后模型继续
	response = post(t, "/api/ai/chat", fmt.Sprintf(`{"sessionId":%q,"message":"直接部署"}`, started.SessionID))
	if response.Code != http.StatusAccepted {
		t.Fatalf("third chat returned %d: %s", response.Code, response.Body.String())
	}
	var third struct {
		RunID string `json:"runId"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &third)
	status, events = waitAgentRun(t, third.RunID)
	if status != "done" {
		t.Fatalf("third run status = %s", status)
	}
	names = eventTypes(events)
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "tool_call") || !strings.Contains(joined, "tool_result") {
		t.Fatalf("third run events: %v", names)
	}
	var failedResult bool
	for _, event := range events {
		if event.Type == "tool_result" && event.OK != nil && !*event.OK {
			failedResult = true
		}
	}
	if !failedResult {
		t.Fatal("expected a failed tool_result event for deploy_draft without draft")
	}
}

func TestAgentRunApproveRejectAndConflict(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	token := createSession()
	defer revokeSession(token)
	request := httptest.NewRequest(http.MethodPost, "/api/ai/runs/"+strings.Repeat("aa", 24)+"/approve", strings.NewReader(`{"approved":true}`))
	request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	response := httptest.NewRecorder()
	api(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("approve unknown run returned %d", response.Code)
	}
	// 构造一个等待审批的运行
	run := &agentRun{ID: newSession(), SessionID: strings.Repeat("cc", 24), status: "awaiting_approval"}
	run.pending = &agentApproval{ID: newSession(), Tool: "project_action", Summary: []string{"对项目 demo 执行「停止」"}}
	run.decision = make(chan struct{})
	agentRuns.Store(run.ID, run)
	t.Cleanup(func() { agentRuns.Delete(run.ID) })
	post := func(t *testing.T, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		response := httptest.NewRecorder()
		api(response, request)
		return response
	}
	response = post(t, "/api/ai/runs/"+run.ID+"/approve", `not-json`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid approve body returned %d", response.Code)
	}
	decision := run.decision
	response = post(t, "/api/ai/runs/"+run.ID+"/approve", `{"approved":false}`)
	if response.Code != http.StatusAccepted {
		t.Fatalf("reject returned %d: %s", response.Code, response.Body.String())
	}
	select {
	case <-decision:
	case <-time.After(time.Second):
		t.Fatal("reject did not wake the run")
	}
	if run.approved {
		t.Fatal("reject recorded as approved")
	}
	if run.decide(false, nil) {
		t.Fatal("double decide accepted")
	}
}

func TestAgentDraftSecretProtocols(t *testing.T) {
	draft := aiDraft{Name: "app", YAML: "services:\n  db:\n    image: postgres:16", Environment: "POSTGRES_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\nTZ=Asia/Shanghai", Override: ""}
	resolved, err := resolveDraftSecrets(draft, map[string]string{"DOCKDOG_SECRET_DB_PASSWORD": "s3cret!#"})
	if err != nil || !strings.Contains(resolved.Environment, `"s3cret!#"`) || !strings.Contains(resolved.Environment, "TZ=Asia/Shanghai") {
		t.Fatalf("resolve secrets: %+v, %v", resolved, err)
	}
	if _, err := resolveDraftSecrets(draft, nil); err == nil {
		t.Fatal("missing secret accepted")
	}
	bad := draft
	bad.YAML = "services:\n  db:\n    environment:\n      - POSTGRES_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"
	if _, err := resolveDraftSecrets(bad, map[string]string{"DOCKDOG_SECRET_DB_PASSWORD": "x"}); err == nil {
		t.Fatal("marker in yaml accepted")
	}
	quoted := draft
	quoted.Environment = `POSTGRES_PASSWORD="DOCKDOG_SECRET_DB_PASSWORD"`
	if _, err := resolveDraftSecrets(quoted, map[string]string{"DOCKDOG_SECRET_DB_PASSWORD": "x"}); err == nil {
		t.Fatal("quoted marker accepted")
	}
	redacted := agentRedactCompose("services:\n  db:\n    environment:\n      - POSTGRES_PASSWORD=topsecret\n      - POSTGRES_USER=app\n    env:\n      API_KEY: abc")
	if strings.Contains(redacted, "topsecret") || strings.Contains(redacted, "abc") {
		t.Fatalf("agentRedactCompose leaked values: %s", redacted)
	}
	if !strings.Contains(redacted, "POSTGRES_USER=app") {
		t.Fatalf("agentRedactCompose over-redacted: %s", redacted)
	}
}

func TestPreflightToolRejectsInvalidNameWithoutDocker(t *testing.T) {
	tool := &agentTool{Name: "preflight_compose", Run: func(ctx context.Context, state *agentTurnState, args json.RawMessage) (any, error) {
		draft, err := decodeAgentDraft(args)
		if err != nil {
			return nil, err
		}
		return buildComposePreflight(draft.Name, draft.YAML, draft.Environment, draft.Override)
	}}
	_, err := tool.Run(context.Background(), &agentTurnState{}, json.RawMessage(`{"name":"../escape","yaml":"services: {}"}`))
	if err == nil || !strings.Contains(err.Error(), "项目名称无效") {
		t.Fatalf("invalid project name error: %v", err)
	}
	if _, err := decodeAgentDraft(json.RawMessage(`{"name":"app","yaml":""}`)); err == nil {
		t.Fatal("empty yaml accepted")
	}
}

func TestRepairSessionFillsMissingToolResults(t *testing.T) {
	session := &agentSession{ID: strings.Repeat("dd", 24), Messages: []llmMessage{
		{Role: "user", Content: `{"message":"hi"}`},
		{Role: "assistant", Content: "", ToolCalls: []llmToolCall{{ID: "call1", Type: "function"}}},
	}}
	session.Messages[1].ToolCalls[0].Function.Name = "list_ports"
	repairSession(session)
	if len(session.Messages) != 3 || session.Messages[2].Role != "tool" || session.Messages[2].ToolCallID != "call1" {
		t.Fatalf("repair did not fill tool result: %+v", session.Messages)
	}
	if session.Pending != nil {
		t.Fatal("pending approval not cleared")
	}
}

func TestAgentSessionSaveRejectsOversize(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	session := &agentSession{ID: strings.Repeat("ee", 24), Messages: []llmMessage{{Role: "user", Content: strings.Repeat("x", agentSessionMaxSize+1024)}}}
	if err := session.save(); err == nil {
		t.Fatal("oversize session accepted")
	}
	small := &agentSession{ID: strings.Repeat("ff", 24), Messages: []llmMessage{{Role: "user", Content: `{"message":"hello"}`}}}
	if err := small.save(); err != nil {
		t.Fatalf("small session save: %v", err)
	}
	info, err := os.Stat(filepath.Join(agentSessionDir(), small.ID+".json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("session file mode: %v, %v", info, err)
	}
}
