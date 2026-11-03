package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseAgentReply(t *testing.T) {
	valid := `{"message":"请填写端口","fields":[{"key":"port","label":"访问端口","how":"填写 1 到 65535，例如 8096","why":"用于从 NAS 访问应用","type":"port","required":true}],"draft":null}`
	if reply, err := parseAgentReply([]byte(valid)); err != nil || len(reply.Fields) != 1 {
		t.Fatalf("valid form: %+v, %v", reply, err)
	}
	for _, output := range []string{
		`{"message":"请填写","fields":[{"key":"port","label":"端口","how":"8096","type":"port"}]}`,
		`{"message":"请填写","fields":[{"key":"port","label":"端口","how":"8096","why":"访问","type":"file"}]}`,
		`{"message":"请填写","fields":[{"key":"password","label":"管理员密码","how":"自行设置","why":"用于登录","type":"text"}]}`,
		`{"message":"好了","fields":[{"key":"x","label":"x","how":"x","why":"x","type":"text"}],"draft":{"name":"app","yaml":"services: {}"}}`,
	} {
		if _, err := parseAgentReply([]byte(output)); err == nil {
			t.Fatalf("accepted invalid reply: %s", output)
		}
	}
}

func TestAgentSessionRestoreAndDeleteEndpoints(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	id := "20261103-123456-123456"
	dir := pigoSessionDir()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data := `{"version":3,"id":"` + id + `","updatedAt":"2026-11-03T12:34:56Z","model":"test"}` + "\n" +
		`{"id":"entry001","parentId":"","timestamp":"2026-11-03T12:34:55Z","message":{"role":"user","content":[{"type":"text","text":"{\"message\":\"Deploy nginx\",\"answers\":null}"}]}}` + "\n" +
		`{"id":"entry002","parentId":"entry001","timestamp":"2026-11-03T12:34:56Z","message":{"role":"assistant","content":[{"type":"text","text":"{\"message\":\"请填写端口\",\"fields\":[{\"key\":\"port\",\"label\":\"访问端口\",\"how\":\"填写端口\",\"why\":\"访问应用\",\"type\":\"port\",\"required\":true}],\"draft\":null}"}]}}` + "\n" +
		`{"id":"entry003","parentId":"entry002","timestamp":"2026-11-03T12:34:57Z","message":{"role":"assistant","content":[{"type":"text","text":"{\"message\":\"草稿已生成\",\"fields\":[],\"draft\":{\"name\":\"nginx\",\"yaml\":\"services: {}\",\"environment\":\"PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\",\"override\":\"\"}}"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	token := createSession()
	defer revokeSession(token)
	call := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		res := httptest.NewRecorder()
		api(res, req)
		return res
	}
	response := call(http.MethodGet, "/api/ai/sessions/"+id)
	var view agentSessionView
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil || len(view.Turns) != 3 || view.Turns[0].Content != "Deploy nginx" || view.Draft == nil || view.Draft.Environment != "PASSWORD=DOCKDOG_SECRET_DB_PASSWORD" || len(view.Fields) != 0 {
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
	if _, err := os.Stat(filepath.Join(dir, id+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("session file still exists after delete: %v", err)
	}
}

func TestAgentChatRequiresLoginAndValidInput(t *testing.T) {
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	request := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(`{"message":"deploy nginx"}`))
	response := httptest.NewRecorder()
	agentChatHandler(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", response.Code)
	}
	request = httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(`{"message":""}`))
	request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: "test-agent-session"})
	sessionMu.Lock()
	sessions["test-agent-session"] = adminSession{ExpiresAt: time.Now().Add(time.Minute)}
	sessionMu.Unlock()
	t.Cleanup(func() { sessionMu.Lock(); delete(sessions, "test-agent-session"); sessionMu.Unlock() })
	response = httptest.NewRecorder()
	agentChatHandler(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid request status = %d", response.Code)
	}
	request = httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(`{"sessionId":"--help","message":"continue"}`))
	request.AddCookie(&http.Cookie{Name: "dockdog_session", Value: "test-agent-session"})
	response = httptest.NewRecorder()
	agentChatHandler(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid session ID status = %d", response.Code)
	}
}
