package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAISettingsEndpointAndPersistence(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	t.Setenv("DOCKDOG_AI_MODEL", "default-model")
	t.Setenv("DOCKDOG_AI_BASE_URL", "https://default.example/v1")
	request := httptest.NewRequest(http.MethodGet, "/api/ai/settings", nil)
	response := httptest.NewRecorder()
	api(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET returned %d", response.Code)
	}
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
	response = call(http.MethodGet, "")
	var settings aiSettings
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &settings) != nil || settings.Model != "default-model" {
		t.Fatalf("environment defaults: %d %s", response.Code, response.Body.String())
	}
	response = call(http.MethodPut, `{"model":"new-model","baseUrl":"https://gateway.example/v1"}`)
	if response.Code != http.StatusOK {
		t.Fatalf("save returned %d: %s", response.Code, response.Body.String())
	}
	t.Setenv("DOCKDOG_AI_MODEL", "changed-default")
	settings, err := loadAISettings()
	if err != nil || settings.Model != "new-model" || settings.BaseURL != "https://gateway.example/v1" {
		t.Fatalf("stored settings not preferred: %+v, %v", settings, err)
	}
	for _, body := range []string{
		`{"model":"new-model","baseUrl":"file:///etc/passwd"}`,
		`{"model":"-bad","baseUrl":"https://gateway.example/v1"}`,
		`{"model":"new-model","baseUrl":"https://user:password@gateway.example/v1"}`,
	} {
		response = call(http.MethodPut, body)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("invalid settings accepted: %d %s", response.Code, body)
		}
	}
}

// newFakeModel 返回一个按次序回复 SSE 响应的假 OpenAI 兼容服务。
func newFakeModel(t *testing.T, responses ...string) *httptest.Server {
	t.Helper()
	index := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if index >= len(responses) {
			http.Error(w, `{"error":{"message":"对话轮次超出测试脚本"}}`, http.StatusInternalServerError)
			return
		}
		response := responses[index]
		index++
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(server.Close)
	return server
}

func sseResponse(chunks ...string) string {
	var builder strings.Builder
	for _, chunk := range chunks {
		builder.WriteString("data: " + chunk + "\n\n")
	}
	builder.WriteString("data: [DONE]\n\n")
	return builder.String()
}

func sseText(text string) string {
	payload, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{"content": text}}}})
	return string(payload)
}

func sseToolCall(name, arguments string) string {
	payload, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]any{
		"tool_calls": []map[string]any{{"index": 0, "id": "call_test", "type": "function", "function": map[string]string{"name": name, "arguments": arguments}}},
	}}}})
	return string(payload)
}

func TestAISettingsAPIKeyStorageAndPrecedence(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	t.Setenv("DOCKDOG_AI_API_KEY", "env-key")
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
	response := call(http.MethodGet, "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"apiKeySource":"env"`) || strings.Contains(response.Body.String(), "env-key") {
		t.Fatalf("environment key view: %d %s", response.Code, response.Body.String())
	}
	// 保存模型后无效的 API Key 不应被接受。
	if response = call(http.MethodPut, `{"model":"m","baseUrl":"https://example.com/v1","apiKey":"bad key"}`); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid key accepted: %d %s", response.Code, response.Body.String())
	}
	if response = call(http.MethodPut, `{"model":"m","baseUrl":"https://example.com/v1","apiKey":"page-key","clearApiKey":true}`); response.Code != http.StatusBadRequest {
		t.Fatalf("conflicting key request accepted: %d", response.Code)
	}
	response = call(http.MethodPut, `{"model":"m","baseUrl":"https://example.com/v1","apiKey":"page-key"}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"apiKeySource":"stored"`) || strings.Contains(response.Body.String(), "page-key") {
		t.Fatalf("stored key view: %d %s", response.Code, response.Body.String())
	}
	if aiAPIKey() != "page-key" {
		t.Fatalf("stored key not preferred: %q", aiAPIKey())
	}
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseResponse(sseText("ok"))))
	}))
	defer server.Close()
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	if _, err := chatCompletion(context.Background(), []llmMessage{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
		t.Fatalf("chat with stored key: %v", err)
	}
	if gotAuth != "Bearer page-key" {
		t.Fatalf("authorization header = %q", gotAuth)
	}
	// 留空保存保留已存 Key。
	if response = call(http.MethodPut, `{"model":"m","baseUrl":"https://example.com/v1","apiKey":""}`); response.Code != http.StatusOK || aiAPIKey() != "page-key" {
		t.Fatalf("blank save changed key: %d %q", response.Code, aiAPIKey())
	}
	response = call(http.MethodPut, `{"model":"m","baseUrl":"https://example.com/v1","clearApiKey":true}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"apiKeySource":"env"`) {
		t.Fatalf("clear key view: %d %s", response.Code, response.Body.String())
	}
	if aiAPIKey() != "env-key" {
		t.Fatalf("env fallback not restored: %q", aiAPIKey())
	}
}

func TestReadLLMStreamParsesToolCallsAndText(t *testing.T) {
	result, err := readLLMStream("text/event-stream", strings.NewReader(
		sseResponse(sseText("你好"), sseToolCall("ask_user", `{"fields":[]}`), sseText("！")),
	), nil)
	if err != nil {
		t.Fatalf("stream parse: %v", err)
	}
	if result.Content != "你好！" || len(result.ToolCalls) != 1 || result.ToolCalls[0].Function.Name != "ask_user" {
		t.Fatalf("unexpected result: %+v", result)
	}
	body, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"message": map[string]any{
		"content": "直接回复", "tool_calls": []map[string]any{{"id": "c1", "type": "function", "function": map[string]string{"name": "list_ports", "arguments": "{}"}}},
	}}}})
	result, err = readLLMStream("application/json", strings.NewReader(string(body)), nil)
	if err != nil || result.Content != "直接回复" || len(result.ToolCalls) != 1 {
		t.Fatalf("non-stream fallback: %+v, %v", result, err)
	}
	if _, err := readLLMStream("text/event-stream", strings.NewReader(""), nil); err == nil {
		t.Fatal("empty stream accepted")
	}
	if _, err := readLLMStream("text/event-stream", strings.NewReader("data: not-json\n\n"), nil); err == nil {
		t.Fatal("invalid stream accepted")
	}
}

func TestChatCompletionSurfacesUpstreamErrors(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"bad key"}}`))
	}))
	defer server.Close()
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	_, err := chatCompletion(context.Background(), []llmMessage{{Role: "user", Content: "hi"}}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("expected upstream error message, got %v", err)
	}
}
