package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

type aiDraft struct {
	Name        string `json:"name"`
	YAML        string `json:"yaml"`
	Environment string `json:"environment"`
	Override    string `json:"override"`
}

type aiSettings struct {
	Model   string `json:"model"`
	BaseURL string `json:"baseUrl"`
	Yolo    bool   `json:"yolo"`
}

const aiAPIKeyStateKey = "ai-api-key"

// storedAIAPIKey 返回设置页保存的 API Key；读取失败时视为未配置。
func storedAIAPIKey() string {
	value, ok, err := getAppState(aiAPIKeyStateKey)
	if err != nil || !ok {
		return ""
	}
	return strings.TrimSpace(value)
}

// aiAPIKey 返回当前生效的 API Key：设置页保存的优先，其次回退到环境变量。
func aiAPIKey() string {
	if key := storedAIAPIKey(); key != "" {
		return key
	}
	return strings.TrimSpace(os.Getenv("DOCKDOG_AI_API_KEY"))
}

// aiAPIKeySource 描述 API Key 的来源，用于设置页提示。
func aiAPIKeySource() string {
	if storedAIAPIKey() != "" {
		return "stored"
	}
	if strings.TrimSpace(os.Getenv("DOCKDOG_AI_API_KEY")) != "" {
		return "env"
	}
	return "none"
}

// validAIAPIKey 校验 API Key 的基本格式；空字符串由调用方单独处理。
func validAIAPIKey(key string) bool {
	if key == "" || len(key) > 512 {
		return false
	}
	for _, r := range key {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// aiSettingsView 是返回给前端的设置视图，不包含 API Key 本身。
type aiSettingsView struct {
	Model            string `json:"model"`
	BaseURL          string `json:"baseUrl"`
	Yolo             bool   `json:"yolo"`
	APIKeyConfigured bool   `json:"apiKeyConfigured"`
	APIKeySource     string `json:"apiKeySource"`
}

func viewAISettings(settings aiSettings) aiSettingsView {
	source := aiAPIKeySource()
	return aiSettingsView{
		Model: settings.Model, BaseURL: settings.BaseURL, Yolo: settings.Yolo,
		APIKeyConfigured: source != "none", APIKeySource: source,
	}
}

// envFlag reports whether an environment variable is set to a truthy value.
func envFlag(name string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func loadAISettings() (aiSettings, error) {
	value, saved, err := getAppState("ai-settings")
	if err != nil {
		return aiSettings{}, err
	}
	if !saved {
		return aiSettings{
			Model:   strings.TrimSpace(os.Getenv("DOCKDOG_AI_MODEL")),
			BaseURL: strings.TrimSpace(os.Getenv("DOCKDOG_AI_BASE_URL")),
			Yolo:    envFlag("DOCKDOG_AGENT_YOLO"),
		}, nil
	}
	var settings aiSettings
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return aiSettings{}, err
	}
	return settings, nil
}

// agentYoloEnabled reports whether the global YOLO mode is active. Read errors
// fall back to false so a broken settings row can never disable approvals.
func agentYoloEnabled() bool {
	settings, err := loadAISettings()
	if err != nil {
		return false
	}
	return settings.Yolo
}

func saveAISettings(settings aiSettings) (aiSettings, error) {
	settings.Model = strings.TrimSpace(settings.Model)
	settings.BaseURL = strings.TrimSpace(settings.BaseURL)
	if settings.Model == "" || len(settings.Model) > 200 || strings.HasPrefix(settings.Model, "-") || strings.ContainsAny(settings.Model, " \t\r\n") {
		return aiSettings{}, errors.New("模型名称无效")
	}
	address, err := url.Parse(settings.BaseURL)
	if err != nil || len(settings.BaseURL) > 2048 || (address.Scheme != "http" && address.Scheme != "https") || address.Hostname() == "" || address.User != nil || address.RawQuery != "" || address.Fragment != "" {
		return aiSettings{}, errors.New("请输入有效的 HTTP(S) 模型 API 地址")
	}
	data, _ := json.Marshal(settings)
	if err := putAppState("ai-settings", string(data)); err != nil {
		return aiSettings{}, err
	}
	return settings, nil
}

func aiSettingsHandler(w http.ResponseWriter, r *http.Request) {
	if !authenticated(r) {
		jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
		settings, err := loadAISettings()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取 AI 设置失败"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, viewAISettings(settings), http.StatusOK)
	case http.MethodPut:
		var request struct {
			aiSettings
			APIKey      string `json:"apiKey"`
			ClearAPIKey bool   `json:"clearApiKey"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&request) != nil {
			jsonResponse(w, map[string]string{"error": "AI 设置无效"}, http.StatusBadRequest)
			return
		}
		apiKey := strings.TrimSpace(request.APIKey)
		if request.ClearAPIKey && apiKey != "" {
			jsonResponse(w, map[string]string{"error": "不能同时保存和清除 API Key"}, http.StatusBadRequest)
			return
		}
		if !request.ClearAPIKey && apiKey != "" && !validAIAPIKey(apiKey) {
			jsonResponse(w, map[string]string{"error": "API Key 格式无效"}, http.StatusBadRequest)
			return
		}
		saved, err := saveAISettings(request.aiSettings)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		keyChanged := false
		if request.ClearAPIKey {
			if err := putAppState(aiAPIKeyStateKey, ""); err != nil {
				jsonResponse(w, map[string]string{"error": "保存 API Key 失败"}, http.StatusInternalServerError)
				return
			}
			keyChanged = true
		} else if apiKey != "" {
			if err := putAppState(aiAPIKeyStateKey, apiKey); err != nil {
				jsonResponse(w, map[string]string{"error": "保存 API Key 失败"}, http.StatusInternalServerError)
				return
			}
			keyChanged = true
		}
		detail := "模型和 API 地址已更新"
		if keyChanged {
			if request.ClearAPIKey {
				detail += "，已清除保存的 API Key"
			} else {
				detail += "，API Key 已更新"
			}
		}
		if saved.Yolo {
			detail += "，YOLO 模式已开启"
		}
		recordAudit(r, "ai.settings_updated", detail)
		jsonResponse(w, viewAISettings(saved), http.StatusOK)
	default:
		jsonResponse(w, map[string]string{"error": "不支持此操作"}, http.StatusMethodNotAllowed)
	}
}

// OpenAI 兼容的聊天消息与工具调用类型。
type llmMessage struct {
	Role       string        `json:"role"`
	Content    string        `json:"content"`
	ToolCalls  []llmToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	Name       string        `json:"name,omitempty"`
}

type llmToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type llmTool struct {
	Type     string          `json:"type"`
	Function llmToolFunction `json:"function"`
}

type llmToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type llmResult struct {
	Content   string
	ToolCalls []llmToolCall
}

const (
	llmMaxContent    = 256 << 10
	llmMaxArguments  = 512 << 10
	llmErrorBodySize = 4096
	llmRequestLimit  = 4 << 20
)

var llmHTTPClient = &http.Client{
	Timeout:       2 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// chatCompletion 调用一次模型。onDelta 在流式输出时收到文本片段。
func chatCompletion(ctx context.Context, messages []llmMessage, tools []llmTool, onDelta func(string)) (llmResult, error) {
	settings, err := loadAISettings()
	if err != nil {
		return llmResult{}, errors.New("读取 AI 设置失败")
	}
	if settings.Model == "" || settings.BaseURL == "" {
		return llmResult{}, errors.New("请先在设置页配置 AI 模型和 API 地址")
	}
	body := struct {
		Model    string       `json:"model"`
		Messages []llmMessage `json:"messages"`
		Tools    []llmTool    `json:"tools,omitempty"`
		Stream   bool         `json:"stream"`
	}{Model: settings.Model, Messages: messages, Tools: tools, Stream: true}
	payload, err := json.Marshal(body)
	if err != nil {
		return llmResult{}, fmt.Errorf("对话内容无法序列化: %w", err)
	}
	if len(payload) > llmRequestLimit {
		return llmResult{}, errors.New("对话内容超过模型限制，请新建对话")
	}
	key := aiAPIKey()
	if key == "" {
		key = "unused"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(settings.BaseURL, "/")+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return llmResult{}, errors.New("模型 API 地址无效")
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+key)
	request.Header.Set("Accept", "text/event-stream")
	response, err := llmHTTPClient.Do(request)
	if ctx.Err() != nil {
		return llmResult{}, ctx.Err()
	}
	if err != nil {
		return llmResult{}, errors.New("连接模型服务失败，请检查模型地址和网络")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return llmResult{}, fmt.Errorf("模型服务返回 HTTP %d: %s", response.StatusCode, llmErrorMessage(io.LimitReader(response.Body, llmErrorBodySize)))
	}
	result, err := readLLMStream(response.Header.Get("Content-Type"), response.Body, onDelta)
	if err != nil {
		if ctx.Err() != nil {
			return llmResult{}, ctx.Err()
		}
		return llmResult{}, err
	}
	return result, nil
}

// llmErrorMessage 从错误响应中提取可读信息，不回显原始响应。
func llmErrorMessage(body io.Reader) string {
	raw, _ := io.ReadAll(io.LimitReader(body, llmErrorBodySize))
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &parsed)
	message := parsed.Error.Message
	if message == "" {
		message = parsed.Message
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return "请检查模型名称、API 地址和凭据"
	}
	if runes := []rune(message); len(runes) > 300 {
		message = string(runes[:300]) + "…"
	}
	return message
}

type llmStreamDelta struct {
	Role      string `json:"role"`
	Content   string `json:"content"`
	ToolCalls []struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

// readLLMStream 解析流式响应；服务端忽略 stream 时回退为整包 JSON。
func readLLMStream(contentType string, body io.Reader, onDelta func(string)) (llmResult, error) {
	if !strings.HasPrefix(strings.ToLower(contentType), "text/event-stream") {
		raw, err := io.ReadAll(io.LimitReader(body, llmRequestLimit))
		if err != nil {
			return llmResult{}, errors.New("读取模型响应失败")
		}
		var complete struct {
			Choices []struct {
				Message struct {
					Content   string        `json:"content"`
					ToolCalls []llmToolCall `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(raw, &complete) != nil || len(complete.Choices) == 0 {
			return llmResult{}, errors.New("模型未返回有效回复，请确认模型支持工具调用")
		}
		message := complete.Choices[0].Message
		if len(message.Content) > llmMaxContent {
			return llmResult{}, errors.New("模型回复过长，已中止")
		}
		for _, call := range message.ToolCalls {
			if len(call.Function.Arguments) > llmMaxArguments {
				return llmResult{}, errors.New("模型工具调用过大，已中止")
			}
		}
		if message.Content == "" && len(message.ToolCalls) == 0 {
			return llmResult{}, errors.New("模型未返回有效回复，请重试")
		}
		return llmResult{Content: message.Content, ToolCalls: message.ToolCalls}, nil
	}
	buffered := bufio.NewReaderSize(body, 64<<10)
	var calls []*llmToolCall
	var arguments []string
	var content strings.Builder
	scanner := bufio.NewScanner(buffered)
	scanner.Buffer(make([]byte, 64<<10), 1<<20)
	finished := false
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			finished = true
			break
		}
		var chunk struct {
			Choices []struct {
				Delta llmStreamDelta `json:"delta"`
			} `json:"choices"`
		}
		if json.Unmarshal([]byte(data), &chunk) != nil {
			return llmResult{}, errors.New("模型响应格式无效")
		}
		for _, choice := range chunk.Choices {
			if choice.Delta.Content != "" {
				content.WriteString(choice.Delta.Content)
				if content.Len() > llmMaxContent {
					return llmResult{}, errors.New("模型回复过长，已中止")
				}
				if onDelta != nil {
					onDelta(choice.Delta.Content)
				}
			}
			for _, part := range choice.Delta.ToolCalls {
				for len(calls) <= part.Index {
					calls = append(calls, nil)
					arguments = append(arguments, "")
				}
				if calls[part.Index] == nil {
					calls[part.Index] = &llmToolCall{ID: part.ID, Type: "function"}
				}
				call := calls[part.Index]
				if part.ID != "" {
					call.ID = part.ID
				}
				if part.Type != "" {
					call.Type = part.Type
				}
				call.Function.Name += part.Function.Name
				arguments[part.Index] += part.Function.Arguments
				total := 0
				for _, item := range arguments {
					total += len(item)
				}
				if total > llmMaxArguments {
					return llmResult{}, errors.New("模型工具调用过大，已中止")
				}
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return llmResult{}, errors.New("读取模型响应失败")
	}
	if !finished && content.Len() == 0 && len(calls) == 0 {
		return llmResult{}, errors.New("模型响应为空或中途中断，请重试")
	}
	ordered := make([]llmToolCall, 0, len(calls))
	for index, call := range calls {
		if call == nil {
			continue
		}
		call.Function.Arguments = arguments[index]
		if call.ID == "" || call.Function.Name == "" {
			return llmResult{}, errors.New("模型工具调用不完整")
		}
		ordered = append(ordered, *call)
	}
	if content.Len() == 0 && len(ordered) == 0 {
		return llmResult{}, errors.New("模型未返回有效回复，请重试")
	}
	return llmResult{Content: content.String(), ToolCalls: ordered}, nil
}
