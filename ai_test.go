package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAIDraft(t *testing.T) {
	valid := []byte("```json\n{\"name\":\"jellyfin\",\"yaml\":\"services:\\n  jellyfin:\\n    image: jellyfin/jellyfin\",\"environment\":\"\",\"override\":\"\"}\n```")
	draft, err := parseAIDraft(valid)
	if err != nil || draft.Name != "jellyfin" {
		t.Fatalf("valid draft: %+v, %v", draft, err)
	}
	for _, output := range []string{"not JSON", `{}`, `{"name":"x","yaml":""}`} {
		if _, err := parseAIDraft([]byte(output)); err == nil {
			t.Fatalf("accepted invalid draft %q", output)
		}
	}
}

func TestParsePigoSessionOutput(t *testing.T) {
	output := []byte("{\"type\":\"agent_start\",\"sessionId\":\"20261102-123456-123456\"}\n" +
		"{\"type\":\"message_update\",\"text\":\"partial\"}\n" +
		"{\"type\":\"turn_end\",\"text\":\"final reply\"}\n")
	message, sessionID, err := parsePigoSessionOutput(output)
	if err != nil || message != "final reply" || sessionID != "20261102-123456-123456" {
		t.Fatalf("parsed message=%q session=%q err=%v", message, sessionID, err)
	}
	if _, _, err := parsePigoSessionOutput([]byte("{\"type\":\"turn_end\",\"text\":\"reply\"}\n")); err == nil {
		t.Fatal("stream without resumable session ID was accepted")
	}
}

func TestRunPigoSessionCreatesAndResumesSession(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dataDir)
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: "https://example.test/v1"}); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	const id = "20261102-123456-123456"
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$PIGO_HOME/args\"\nprintf '%s\\n' '{\"type\":\"agent_start\",\"sessionId\":\"" + id + "\"}' '{\"type\":\"turn_end\",\"text\":\"reply\"}'\n"
	if err := os.WriteFile(filepath.Join(bin, "pigo"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, got, err := runPigoSession(context.Background(), "system", "first turn", ""); err != nil || got != id {
		t.Fatalf("new session id=%q err=%v", got, err)
	}
	argsPath := filepath.Join(dataDir, "agent-runtime", "args")
	args, err := os.ReadFile(argsPath)
	if err != nil || strings.Contains(string(args), "--resume") || !strings.Contains(string(args), "--output-format stream-json") {
		t.Fatalf("first invocation args=%q err=%v", args, err)
	}
	if _, got, err := runPigoSession(context.Background(), "system", "next turn", id); err != nil || got != id {
		t.Fatalf("resumed session id=%q err=%v", got, err)
	}
	args, err = os.ReadFile(argsPath)
	if err != nil || !strings.Contains(string(args), "--resume "+id) {
		t.Fatalf("resume invocation args=%q err=%v", args, err)
	}
}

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
