package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"

	agentlib "dockdog/internal/agent"
)

var (
	agentRuntimesMu sync.Mutex
	agentRuntimes   = map[string]*agentlib.Runtime{}
)

// currentAgentRuntime lazily builds one runtime per SQLite connection. Keeping
// it per connection (instead of per process) lets tests swap DOCKDOG_DATA_DIR
// without leaking pending approvals between temporary databases.
func currentAgentRuntime() (*agentlib.Runtime, error) {
	db, err := database()
	if err != nil {
		return nil, err
	}
	key := fmt.Sprintf("%p", db)
	agentRuntimesMu.Lock()
	defer agentRuntimesMu.Unlock()
	if runtime, ok := agentRuntimes[key]; ok {
		return runtime, nil
	}
	registry := agentlib.NewRegistry()
	registry.MustRegister(agentTools()...)
	registry.OnInvoke = func(name string, risk agentlib.Risk, status string) {
		recordAudit(nil, "agent.tool."+status, fmt.Sprintf("%s (%s)", name, risk))
	}
	store := agentlib.NewSQLiteStore(db)
	if err := store.FailInterrupted(); err != nil {
		// A failure here should not prevent Dockdog from starting; new runs will
		// still work and terminal states are re-evaluated on the next startup.
		fmt.Fprintf(os.Stderr, "agent runs recovery: %v\n", err)
	}
	factory := func() (agentlib.Model, string, error) {
		settings, err := loadAISettings()
		if err != nil {
			return nil, "", fmt.Errorf("%w: 读取模型设置失败", agentlib.ErrModelNotConfigured)
		}
		if strings.TrimSpace(settings.Model) == "" || strings.TrimSpace(settings.BaseURL) == "" {
			return nil, "", fmt.Errorf("%w: 请先在 设置 → Agent 模型 中填写模型名称和 OpenAI 兼容 API 地址", agentlib.ErrModelNotConfigured)
		}
		client := &agentlib.OpenAIClient{
			BaseURL: settings.BaseURL, APIKey: strings.TrimSpace(os.Getenv("DOCKDOG_AI_API_KEY")), Model: settings.Model,
		}
		return client, settings.Model, nil
	}
	runtime := agentlib.NewRuntime(store, registry, factory)
	agentRuntimes[key] = runtime
	return runtime, nil
}

// agentPrincipal is the authenticated caller of an agent endpoint. Browser
// sessions get every scope and may approve pending calls. DOCKDOG_AGENT_TOKEN
// gets operator scopes (read, operate, deploy) for /api/agent/* but cannot
// approve. DOCKDOG_AGENT_APPROVAL_TOKEN is an optional separate credential that
// can only read runs and submit approvals, so an external Agent holding the
// agent token can never approve its own high-risk calls.
type agentPrincipal struct {
	Name         string
	Scopes       []agentlib.Scope
	Bearer       bool
	CanApprove   bool
	ApprovalOnly bool
}

func currentAgentPrincipal(r *http.Request) (agentPrincipal, bool) {
	if authenticated(r) {
		return agentPrincipal{Name: "browser-session", Scopes: agentlib.AllScopes(), CanApprove: true}, true
	}
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	scheme, value, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return agentPrincipal{}, false
	}
	value = strings.TrimSpace(value)
	// The agent token is checked first: if both variables hold the same value,
	// the caller only gets the agent token's rights and still cannot approve.
	if bearerTokenMatches(value, os.Getenv("DOCKDOG_AGENT_TOKEN")) {
		return agentPrincipal{Name: "agent-token", Scopes: agentlib.AllScopes(), Bearer: true}, true
	}
	if bearerTokenMatches(value, os.Getenv("DOCKDOG_AGENT_APPROVAL_TOKEN")) {
		return agentPrincipal{Name: "approval-token", Scopes: []agentlib.Scope{agentlib.ScopeRead}, Bearer: true, CanApprove: true, ApprovalOnly: true}, true
	}
	return agentPrincipal{}, false
}

func bearerTokenMatches(value, configured string) bool {
	configured = strings.TrimSpace(configured)
	return configured != "" && len(value) == len(configured) && subtle.ConstantTimeCompare([]byte(value), []byte(configured)) == 1
}

func principalHasScope(principal agentPrincipal, scope agentlib.Scope) bool {
	for _, item := range principal.Scopes {
		if item == scope {
			return true
		}
	}
	return false
}

func publicRun(run *agentlib.Run) *agentlib.Run {
	copy := run.Clone()
	if copy != nil {
		copy.Messages = nil
	}
	return copy
}

func agentErrorStatus(err error) int {
	switch {
	case errors.Is(err, agentlib.ErrSessionBusy), errors.Is(err, agentlib.ErrNotAwaiting), errors.Is(err, agentlib.ErrApprovalExpired):
		return http.StatusConflict
	case errors.Is(err, agentlib.ErrInvalidInput), errors.Is(err, agentlib.ErrInvalidApproval):
		return http.StatusBadRequest
	case errors.Is(err, agentlib.ErrModelNotConfigured):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// validateApprovalSecrets bounds and checks the secret values sent with an
// approval. Values are validated here only; they are never logged or echoed,
// and they live in process memory for the resumed execution only.
func validateApprovalSecrets(secrets map[string]map[string]string) error {
	if len(secrets) > 32 {
		return fmt.Errorf("密钥请求包含过多调用")
	}
	for callID, values := range secrets {
		if strings.TrimSpace(callID) == "" || len(values) > 32 {
			return fmt.Errorf("密钥请求无效")
		}
		for name, value := range values {
			if !agentlib.ValidSecretName(name) {
				return fmt.Errorf("密钥占位符名称无效: %s（应形如 DOCKDOG_SECRET_NAME）", name)
			}
			if len(value) > 8192 || strings.ContainsRune(value, 0) {
				return fmt.Errorf("密钥 %s 的值超过 8192 字节或包含非法字符", name)
			}
		}
	}
	return nil
}

// approvalTokenRoute lists the endpoints available to DOCKDOG_AGENT_APPROVAL_TOKEN:
// viewing runs and deciding pending approvals, nothing that starts work.
func approvalTokenRoute(path, method string) bool {
	if method == http.MethodGet {
		return path == "/agent/manifest" || path == "/agent/runs" || (strings.HasPrefix(path, "/agent/runs/") && strings.Count(path, "/") == 3)
	}
	return method == http.MethodPost && strings.HasPrefix(path, "/agent/runs/") && strings.HasSuffix(path, "/approve") && strings.Count(path, "/") == 4
}

// handleAgentAPI serves /api/agent/*. It returns false for unrelated paths.
func handleAgentAPI(w http.ResponseWriter, r *http.Request, path string) bool {
	if path != "/agent" && !strings.HasPrefix(path, "/agent/") {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	principal, ok := currentAgentPrincipal(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="dockdog-agent"`)
		jsonResponse(w, map[string]any{"error": "需要登录或提供有效的 Agent Bearer Token", "authRequired": true}, http.StatusUnauthorized)
		return true
	}
	runtime, err := currentAgentRuntime()
	if err != nil {
		jsonResponse(w, map[string]any{"error": "初始化 Agent 运行时失败: " + err.Error()}, http.StatusInternalServerError)
		return true
	}
	if principal.ApprovalOnly && !approvalTokenRoute(path, r.Method) {
		jsonResponse(w, map[string]any{"error": "审批令牌只能查看运行记录和提交审批，不能发起运行或调用工具"}, http.StatusForbidden)
		return true
	}
	registry := runtime.Registry()
	requireScope := func(scope agentlib.Scope) bool {
		if principalHasScope(principal, scope) {
			return true
		}
		jsonResponse(w, map[string]any{"error": fmt.Sprintf("当前凭据没有 %s 权限", scope), "requiredScope": scope}, http.StatusForbidden)
		return false
	}

	switch {
	case path == "/agent/manifest" && r.Method == http.MethodGet:
		if !requireScope(agentlib.ScopeRead) {
			return true
		}
		settings, _ := loadAISettings()
		yolo := settings.Yolo
		description := "面向 NAS Docker 运维的 Agent 原生控制面：能力可发现、工具可调用、写操作需审批、执行全程审计。"
		approvalPolicy := "Tools with risk=high pause the run and require an explicit decision before execution. Approval must come from a signed-in browser session or the separate DOCKDOG_AGENT_APPROVAL_TOKEN; DOCKDOG_AGENT_TOKEN cannot approve."
		if yolo {
			description = "面向 NAS Docker 运维的 Agent 原生控制面：能力可发现、工具可调用、YOLO 模式下高风险操作预览后自动执行、执行全程审计。"
			approvalPolicy = "YOLO mode is enabled: tools with risk=high execute automatically after a server-side preview without waiting for approval, except calls that still require new secrets from the user. Every invocation remains audited."
		}
		jsonResponse(w, map[string]any{
			"name":          "dockdog",
			"title":         "Dockdog NAS Docker Agent",
			"agentProtocol": "dockdog.agent/v1",
			"description":   description,
			"auth": map[string]any{
				"browserSession":       true,
				"bearerToken":          strings.TrimSpace(os.Getenv("DOCKDOG_AGENT_TOKEN")) != "",
				"header":               "Authorization: Bearer <DOCKDOG_AGENT_TOKEN>",
				"agentTokenCanApprove": false,
				"approvalToken":        strings.TrimSpace(os.Getenv("DOCKDOG_AGENT_APPROVAL_TOKEN")) != "",
				"approvalHeader":       "Authorization: Bearer <DOCKDOG_AGENT_APPROVAL_TOKEN>",
				"scopes":               principal.Scopes,
			},
			"runtime": map[string]any{
				"model":      settings.Model,
				"configured": strings.TrimSpace(settings.Model) != "" && strings.TrimSpace(settings.BaseURL) != "",
				"loop":       "OpenAI-compatible function calling, max 8 model turns",
				"yolo":       yolo,
			},
			"endpoints": map[string]string{
				"manifest":       "GET /api/agent/manifest",
				"tools":          "GET /api/agent/tools",
				"invoke":         "POST /api/agent/tools/{name}/invoke  body: {\"arguments\":{...},\"approved\":false}",
				"startRun":       "POST /api/agent/runs  body: {\"message\":\"...\",\"sessionId\":\"optional\"}",
				"listRuns":       "GET /api/agent/runs?sessionId=optional&limit=30",
				"getRun":         "GET /api/agent/runs/{id}",
				"approveRun":     "POST /api/agent/runs/{id}/approve  body: {\"decisions\":{\"callId\":true},\"secrets\":{\"callId\":{\"DOCKDOG_SECRET_NAME\":\"value\"}}}",
				"approvalPolicy": approvalPolicy,
			},
			"tools": registry.Definitions(principal.Scopes),
		}, http.StatusOK)
		return true

	case path == "/agent/tools" && r.Method == http.MethodGet:
		if !requireScope(agentlib.ScopeRead) {
			return true
		}
		jsonResponse(w, map[string]any{"tools": registry.Definitions(principal.Scopes)}, http.StatusOK)
		return true

	case strings.HasPrefix(path, "/agent/tools/") && strings.HasSuffix(path, "/invoke") && r.Method == http.MethodPost:
		name := strings.TrimSuffix(strings.TrimPrefix(path, "/agent/tools/"), "/invoke")
		if strings.Contains(name, "/") || name == "" {
			jsonResponse(w, map[string]any{"error": "not found"}, http.StatusNotFound)
			return true
		}
		tool, exists := registry.Get(name)
		if !exists {
			jsonResponse(w, map[string]any{"error": "工具不存在: " + name}, http.StatusNotFound)
			return true
		}
		if !requireScope(tool.Scope) {
			return true
		}
		var request struct {
			Arguments json.RawMessage `json:"arguments"`
			Approved  bool            `json:"approved"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20)).Decode(&request); err != nil {
			jsonResponse(w, map[string]any{"error": "调用请求无效"}, http.StatusBadRequest)
			return true
		}
		if len(request.Arguments) == 0 {
			request.Arguments = json.RawMessage(`{}`)
		}
		if _, err := registry.ValidateCall(name, request.Arguments); err != nil {
			jsonResponse(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
			return true
		}
		if tool.Risk != agentlib.RiskLow && !request.Approved && !agentYoloEnabled() {
			body := map[string]any{"requiresApproval": true, "tool": tool.Definition()}
			if tool.Inspect != nil {
				preview, err := tool.Inspect(r.Context(), request.Arguments)
				if err != nil {
					jsonResponse(w, map[string]any{"error": err.Error(), "tool": name, "requiresApproval": false}, http.StatusUnprocessableEntity)
					return true
				}
				body["preview"] = preview
			}
			jsonResponse(w, body, http.StatusConflict)
			return true
		}
		result, err := registry.Execute(r.Context(), name, request.Arguments)
		if err != nil {
			jsonResponse(w, map[string]any{"ok": false, "tool": name, "error": err.Error()}, http.StatusBadGateway)
			return true
		}
		jsonResponse(w, map[string]any{"ok": true, "tool": name, "result": result}, http.StatusOK)
		return true

	case path == "/agent/runs" && r.Method == http.MethodPost:
		var request struct {
			SessionID string `json:"sessionId"`
			Message   string `json:"message"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&request); err != nil {
			jsonResponse(w, map[string]any{"error": "任务请求无效"}, http.StatusBadRequest)
			return true
		}
		run, err := runtime.Start(agentlib.Input{SessionID: request.SessionID, Message: request.Message, Scopes: principal.Scopes, Host: r.Host, Yolo: agentYoloEnabled()})
		if err != nil {
			jsonResponse(w, map[string]any{"error": err.Error()}, agentErrorStatus(err))
			return true
		}
		jsonResponse(w, map[string]any{"run": publicRun(run)}, http.StatusAccepted)
		return true

	case path == "/agent/runs" && r.Method == http.MethodGet:
		limit := 30
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 100 {
				limit = parsed
			}
		}
		items, err := runtime.ListRuns(strings.TrimSpace(r.URL.Query().Get("sessionId")), limit)
		if err != nil {
			jsonResponse(w, map[string]any{"error": "读取 Agent 运行记录失败"}, http.StatusInternalServerError)
			return true
		}
		results := make([]*agentlib.Run, 0, len(items))
		for index := range items {
			results = append(results, publicRun(&items[index]))
		}
		jsonResponse(w, map[string]any{"runs": results}, http.StatusOK)
		return true

	case strings.HasPrefix(path, "/agent/runs/"):
		rest := strings.TrimPrefix(path, "/agent/runs/")
		parts := strings.Split(rest, "/")
		runID := parts[0]
		if runID == "" || len(parts) > 2 {
			jsonResponse(w, map[string]any{"error": "not found"}, http.StatusNotFound)
			return true
		}
		if len(parts) == 1 && r.Method == http.MethodGet {
			run, err := runtime.GetRun(runID)
			if errors.Is(err, agentlib.ErrRunNotFound) {
				jsonResponse(w, map[string]any{"error": "Agent 运行记录不存在"}, http.StatusNotFound)
				return true
			}
			if err != nil {
				jsonResponse(w, map[string]any{"error": "读取 Agent 运行记录失败"}, http.StatusInternalServerError)
				return true
			}
			jsonResponse(w, map[string]any{"run": publicRun(run)}, http.StatusOK)
			return true
		}
		if len(parts) == 2 && parts[1] == "approve" && r.Method == http.MethodPost {
			if !principal.CanApprove {
				jsonResponse(w, map[string]any{"error": "高风险操作审批只能由浏览器登录会话或独立的审批令牌（DOCKDOG_AGENT_APPROVAL_TOKEN）完成；Agent Bearer Token 不能自行批准", "approvalRequired": true}, http.StatusForbidden)
				return true
			}
			var request struct {
				Decisions map[string]bool              `json:"decisions"`
				Secrets   map[string]map[string]string `json:"secrets"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&request); err != nil || len(request.Decisions) == 0 || len(request.Decisions) > 32 {
				jsonResponse(w, map[string]any{"error": "审批决定无效"}, http.StatusBadRequest)
				return true
			}
			if err := validateApprovalSecrets(request.Secrets); err != nil {
				jsonResponse(w, map[string]any{"error": err.Error()}, http.StatusBadRequest)
				return true
			}
			run, err := runtime.Approve(runID, request.Decisions, request.Secrets)
			if err != nil {
				body := map[string]any{"error": err.Error()}
				if errors.Is(err, agentlib.ErrApprovalExpired) {
					body["expired"] = true
				}
				jsonResponse(w, body, agentErrorStatus(err))
				return true
			}
			jsonResponse(w, map[string]any{"run": publicRun(run)}, http.StatusAccepted)
			return true
		}
		jsonResponse(w, map[string]any{"error": "不支持此操作"}, http.StatusMethodNotAllowed)
		return true
	}

	jsonResponse(w, map[string]any{"error": "not found"}, http.StatusNotFound)
	return true
}
