package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func callAgentAPI(method, path, body, bearer, cookie string) (int, http.Header, map[string]any) {
	req := httptest.NewRequest(method, "/api"+path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: cookie})
	}
	rec := httptest.NewRecorder()
	if !handleAgentAPI(rec, req, strings.TrimSuffix(path, "/")) {
		panic("agent API did not handle path " + path)
	}
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	return rec.Code, rec.Header(), payload
}

// TestAgentAPIPrincipalSeparation checks that the agent bearer token can run
// the agent but can never approve its own high-risk calls, that the optional
// approval token can only read runs and approve, and that browser sessions keep
// full approval rights.
func TestAgentAPIPrincipalSeparation(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "admin-password-for-test")
	t.Setenv("DOCKDOG_AGENT_TOKEN", "agent-token-value")
	t.Setenv("DOCKDOG_AGENT_APPROVAL_TOKEN", "approval-token-value")
	t.Setenv("DOCKDOG_AI_MODEL", "test-model")
	t.Setenv("DOCKDOG_AI_BASE_URL", "http://127.0.0.1:9/v1")
	const (
		agentToken    = "agent-token-value"
		approvalToken = "approval-token-value"
		approveBody   = `{"decisions":{"call-1":true}}`
		approvePath   = "/agent/runs/missing-run/approve"
	)

	t.Run("no credentials are rejected", func(t *testing.T) {
		code, header, _ := callAgentAPI(http.MethodPost, approvePath, approveBody, "", "")
		if code != http.StatusUnauthorized || !strings.Contains(header.Get("WWW-Authenticate"), "dockdog-agent") {
			t.Fatalf("approve without credentials = %d %q, want 401 with challenge", code, header.Get("WWW-Authenticate"))
		}
		if code, _, _ := callAgentAPI(http.MethodGet, "/agent/runs", "", "", ""); code != http.StatusUnauthorized {
			t.Fatalf("runs without credentials = %d, want 401", code)
		}
	})

	t.Run("agent token cannot approve its own run", func(t *testing.T) {
		code, _, payload := callAgentAPI(http.MethodPost, approvePath, approveBody, agentToken, "")
		if code != http.StatusForbidden || payload["approvalRequired"] != true {
			t.Fatalf("agent token approve = %d %v, want 403 with approvalRequired", code, payload)
		}
	})

	t.Run("agent token can still read runs and manifest", func(t *testing.T) {
		if code, _, _ := callAgentAPI(http.MethodGet, "/agent/runs", "", agentToken, ""); code != http.StatusOK {
			t.Fatalf("agent token list runs = %d, want 200", code)
		}
		code, _, payload := callAgentAPI(http.MethodGet, "/agent/manifest", "", agentToken, "")
		if code != http.StatusOK {
			t.Fatalf("agent token manifest = %d, want 200", code)
		}
		auth, _ := payload["auth"].(map[string]any)
		if auth["agentTokenCanApprove"] != false || auth["approvalToken"] != true {
			t.Fatalf("manifest auth = %v, want agentTokenCanApprove=false approvalToken=true", auth)
		}
	})

	t.Run("approval token passes the approval gate but cannot start work", func(t *testing.T) {
		code, _, payload := callAgentAPI(http.MethodPost, approvePath, approveBody, approvalToken, "")
		if code != http.StatusConflict || payload["expired"] != true {
			t.Fatalf("approval token approve = %d %v, want 409 with expired (no pending approval)", code, payload)
		}
		if code, _, _ := callAgentAPI(http.MethodGet, "/agent/runs", "", approvalToken, ""); code != http.StatusOK {
			t.Fatalf("approval token list runs = %d, want 200", code)
		}
		if code, _, _ := callAgentAPI(http.MethodGet, "/agent/manifest", "", approvalToken, ""); code != http.StatusOK {
			t.Fatalf("approval token manifest = %d, want 200", code)
		}
		if code, _, _ := callAgentAPI(http.MethodGet, "/agent/runs/missing-run", "", approvalToken, ""); code != http.StatusNotFound {
			t.Fatalf("approval token get run = %d, want 404 (route allowed, run absent)", code)
		}
		for _, tc := range []struct{ method, path, body string }{
			{http.MethodPost, "/agent/runs", `{"message":"restart nginx"}`},
			{http.MethodPost, "/agent/tools/system_status/invoke", `{"arguments":{}}`},
			{http.MethodPost, "/agent/tools/deploy_project/invoke", `{"arguments":{},"approved":true}`},
			{http.MethodGet, "/agent/tools", ""},
		} {
			if code, _, _ := callAgentAPI(tc.method, tc.path, tc.body, approvalToken, ""); code != http.StatusForbidden {
				t.Fatalf("approval token %s %s = %d, want 403", tc.method, tc.path, code)
			}
		}
	})

	t.Run("browser session may approve", func(t *testing.T) {
		cookie := createSession()
		defer revokeSession(cookie)
		code, _, payload := callAgentAPI(http.MethodPost, approvePath, approveBody, "", cookie)
		if code != http.StatusConflict || payload["expired"] != true {
			t.Fatalf("browser approve = %d %v, want 409 with expired (no pending approval)", code, payload)
		}
	})

	t.Run("identical tokens only grant agent token rights", func(t *testing.T) {
		t.Setenv("DOCKDOG_AGENT_APPROVAL_TOKEN", agentToken)
		code, _, payload := callAgentAPI(http.MethodPost, approvePath, approveBody, agentToken, "")
		if code != http.StatusForbidden || payload["approvalRequired"] != true {
			t.Fatalf("shared token approve = %d %v, want 403 with approvalRequired", code, payload)
		}
	})
}
