package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestYoloSettingsDefaultsPersistenceAndFallback(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	t.Setenv("DOCKDOG_AI_MODEL", "default-model")
	t.Setenv("DOCKDOG_AI_BASE_URL", "https://default.example/v1")

	// No saved settings: fall back to DOCKDOG_AGENT_YOLO.
	for _, value := range []string{"1", "true", "YES", " on "} {
		t.Setenv("DOCKDOG_AGENT_YOLO", value)
		settings, err := loadAISettings()
		if err != nil || !settings.Yolo || !agentYoloEnabled() {
			t.Fatalf("env %q did not enable YOLO: %+v %v", value, settings, err)
		}
	}
	for _, value := range []string{"", "0", "false", "off"} {
		t.Setenv("DOCKDOG_AGENT_YOLO", value)
		if settings, err := loadAISettings(); err != nil || settings.Yolo || agentYoloEnabled() {
			t.Fatalf("env %q should not enable YOLO: %+v %v", value, settings, err)
		}
	}

	// Saving settings persists the YOLO flag and stops reading the environment.
	t.Setenv("DOCKDOG_AGENT_YOLO", "true")
	token := createSession()
	defer revokeSession(token)
	call := func(method, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, "/api/ai/settings", strings.NewReader(body))
		request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		response := httptest.NewRecorder()
		api(response, request)
		return response
	}
	response := call(http.MethodPut, `{"model":"new-model","baseUrl":"https://gateway.example/v1","yolo":false}`)
	if response.Code != http.StatusOK {
		t.Fatalf("save returned %d: %s", response.Code, response.Body.String())
	}
	settings, err := loadAISettings()
	if err != nil || settings.Yolo || agentYoloEnabled() {
		t.Fatalf("saved yolo=false should override env: %+v %v", settings, err)
	}
	response = call(http.MethodPut, `{"model":"new-model","baseUrl":"https://gateway.example/v1","yolo":true}`)
	if response.Code != http.StatusOK {
		t.Fatalf("save yolo returned %d: %s", response.Code, response.Body.String())
	}
	settings, err = loadAISettings()
	if err != nil || !settings.Yolo || !agentYoloEnabled() {
		t.Fatalf("saved yolo=true not loaded: %+v %v", settings, err)
	}
	response = call(http.MethodGet, "")
	var loaded aiSettings
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &loaded) != nil || !loaded.Yolo {
		t.Fatalf("GET settings did not return yolo=true: %d %s", response.Code, response.Body.String())
	}

	// Corrupt settings must fail closed.
	if err := putAppState("ai-settings", "{not-json"); err != nil {
		t.Fatal(err)
	}
	if agentYoloEnabled() {
		t.Fatal("corrupt settings should disable YOLO")
	}
}

func TestAgentAPIManifestInvokeAndRunRespectYolo(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	t.Setenv("DOCKDOG_AGENT_TOKEN", "agent-token-value")
	const agentToken = "agent-token-value"

	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: "http://127.0.0.1:9/v1"}); err != nil {
		t.Fatal(err)
	}
	apps, _ := json.Marshal([]publishedApp{{ID: "app1", Name: "Old", URL: "http://nas:8080", Group: "常用应用"}})
	if err := putAppState("launcher-publications", string(apps)); err != nil {
		t.Fatal(err)
	}

	code, _, manifest := callAgentAPI(http.MethodGet, "/agent/manifest", "", agentToken, "")
	if code != http.StatusOK {
		t.Fatalf("manifest = %d", code)
	}
	runtimeInfo, _ := manifest["runtime"].(map[string]any)
	if runtimeInfo["yolo"] != false {
		t.Fatalf("manifest runtime = %v, want yolo=false", runtimeInfo)
	}
	invokeBody := `{"arguments":{"id":"app1","name":"New"},"approved":false}`
	code, _, payload := callAgentAPI(http.MethodPost, "/agent/tools/update_launcher_app/invoke", invokeBody, agentToken, "")
	if code != http.StatusConflict || payload["requiresApproval"] != true {
		t.Fatalf("non-YOLO invoke = %d %v, want 409 requiresApproval", code, payload)
	}

	// Enable YOLO: manifest reports it and unapproved high-risk invokes run.
	model := newFakeModel(t,
		sseResponse(sseToolCall("update_launcher_app", `{"id":"app1","name":"RunNew"}`)),
		sseResponse(sseText("更新完成")),
	)
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: model.URL, Yolo: true}); err != nil {
		t.Fatal(err)
	}
	code, _, manifest = callAgentAPI(http.MethodGet, "/agent/manifest", "", agentToken, "")
	if code != http.StatusOK {
		t.Fatalf("YOLO manifest = %d", code)
	}
	runtimeInfo, _ = manifest["runtime"].(map[string]any)
	if runtimeInfo["yolo"] != true || !strings.Contains(manifest["description"].(string), "YOLO") {
		t.Fatalf("YOLO manifest = %v", manifest)
	}
	endpoints, _ := manifest["endpoints"].(map[string]any)
	if policy, _ := endpoints["approvalPolicy"].(string); !strings.Contains(policy, "YOLO mode is enabled") {
		t.Fatalf("approvalPolicy = %q", policy)
	}
	code, _, payload = callAgentAPI(http.MethodPost, "/agent/tools/update_launcher_app/invoke", invokeBody, agentToken, "")
	if code != http.StatusOK || payload["ok"] != true {
		t.Fatalf("YOLO invoke = %d %v, want 200 ok", code, payload)
	}
	published, _ := publishedApps()
	if len(published) != 1 || published[0].Name != "New" {
		t.Fatalf("published apps after YOLO invoke = %+v", published)
	}

	// A new run must inherit YOLO and execute the high-risk tool automatically.
	code, _, started := callAgentAPI(http.MethodPost, "/agent/runs", `{"message":"更新应用"}`, agentToken, "")
	if code != http.StatusAccepted {
		t.Fatalf("start YOLO run = %d %v", code, started)
	}
	run, _ := started["run"].(map[string]any)
	runID, _ := run["id"].(string)
	if runID == "" {
		t.Fatalf("missing run id: %v", started)
	}
	deadline := time.Now().Add(5 * time.Second)
	var final string
	for time.Now().Before(deadline) {
		code, _, payload = callAgentAPI(http.MethodGet, "/agent/runs/"+runID, "", agentToken, "")
		if code == http.StatusOK {
			item, _ := payload["run"].(map[string]any)
			final, _ = item["status"].(string)
			if final == "completed" || final == "failed" {
				if final != "completed" || !strings.Contains(item["reply"].(string), "更新完成") {
					t.Fatalf("YOLO run finished unexpectedly: %v", item)
				}
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final != "completed" {
		t.Fatalf("YOLO run status = %q", final)
	}
	published, _ = publishedApps()
	if len(published) != 1 || published[0].Name != "RunNew" {
		t.Fatalf("published apps after YOLO run = %+v", published)
	}
}

func TestLegacyAgentYoloSkipsApprovalButKeepsSecretApproval(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	acvDocker(t, acvDockerSuccess)
	if err := saveProject("demo", "services:\n  web:\n    image: nginx:latest"); err != nil {
		t.Fatal(err)
	}
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: "http://127.0.0.1:9/v1", Yolo: true}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	run := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(run.ID, run)
	state := &agentTurnState{Session: &agentSession{ID: run.SessionID, Messages: []llmMessage{}}}
	call := llmToolCall{ID: newSession()}
	call.Function.Name = "project_action"
	call.Function.Arguments = `{"name":"demo","action":"stop"}`
	output, end := run.invoke(ctx, state, call, false)
	if end || !strings.Contains(output, `"ok":true`) {
		t.Fatalf("YOLO gated invoke = %s, %v", output, end)
	}
	if status, _, pending := run.snapshot(); pending != nil || status == "awaiting_approval" {
		t.Fatalf("YOLO invoke did not skip approval: status=%s pending=%+v", status, pending)
	}

	// A deploy draft with DOCKDOG_SECRET_* markers must still ask the user for secrets.
	draftState := &agentTurnState{Session: &agentSession{ID: newSession(), Messages: []llmMessage{}, Draft: &aiDraft{
		Name: "app", YAML: "services:\n  web:\n    image: nginx:latest", Environment: "DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD",
	}}}
	secretRun := &agentRun{ID: newSession(), SessionID: draftState.Session.ID, status: "running"}
	agentRuns.Store(secretRun.ID, secretRun)
	deployCall := llmToolCall{ID: newSession()}
	deployCall.Function.Name = "deploy_draft"
	deployCall.Function.Arguments = `{}`
	done := make(chan string, 1)
	go func() {
		out, _ := secretRun.invoke(ctx, draftState, deployCall, false)
		done <- out
	}()
	acvWaitPending(t, secretRun)
	secretRun.decide(true, map[string]string{"DOCKDOG_SECRET_DB_PASSWORD": "s3cret"})
	if out := <-done; !strings.Contains(out, `"ok":true`) {
		t.Fatalf("YOLO secret deploy = %s", out)
	}

	// The legacy system prompt mentions YOLO only while it is enabled.
	var systemPrompt string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []llmMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 {
			systemPrompt = body.Messages[0].Content
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseResponse(sseText("好的"))))
	}))
	defer server.Close()
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: server.URL, Yolo: true}); err != nil {
		t.Fatal(err)
	}
	yoloRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	yoloRun.execute(ctx, &agentSession{ID: yoloRun.SessionID, Messages: []llmMessage{}})
	if status, _, _ := yoloRun.snapshot(); status != "done" || !strings.Contains(systemPrompt, "YOLO 模式已开启") {
		t.Fatalf("YOLO prompt status=%s hasYolo=%v", status, strings.Contains(systemPrompt, "YOLO 模式已开启"))
	}
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: server.URL, Yolo: false}); err != nil {
		t.Fatal(err)
	}
	normalRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	normalRun.execute(ctx, &agentSession{ID: normalRun.SessionID, Messages: []llmMessage{}})
	if status, _, _ := normalRun.snapshot(); status != "done" || strings.Contains(systemPrompt, "YOLO 模式已开启") {
		t.Fatalf("normal prompt status=%s hasYolo=%v", status, strings.Contains(systemPrompt, "YOLO 模式已开启"))
	}
}
