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
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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
}

func loadAISettings() (aiSettings, error) {
	value, saved, err := getAppState("ai-settings")
	if err != nil {
		return aiSettings{}, err
	}
	if !saved {
		return aiSettings{Model: strings.TrimSpace(os.Getenv("DOCKDOG_AI_MODEL")), BaseURL: strings.TrimSpace(os.Getenv("DOCKDOG_AI_BASE_URL"))}, nil
	}
	var settings aiSettings
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return aiSettings{}, err
	}
	return settings, nil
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
		jsonResponse(w, settings, http.StatusOK)
	case http.MethodPut:
		var settings aiSettings
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&settings) != nil {
			jsonResponse(w, map[string]string{"error": "AI 设置无效"}, http.StatusBadRequest)
			return
		}
		saved, err := saveAISettings(settings)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		recordAudit(r, "ai.settings_updated", "模型和 API 地址已更新")
		jsonResponse(w, saved, http.StatusOK)
	default:
		jsonResponse(w, map[string]string{"error": "不支持此操作"}, http.StatusMethodNotAllowed)
	}
}

func parseAIDraft(output []byte) (aiDraft, error) {
	var draft aiDraft
	text := strings.TrimSpace(string(output))
	if strings.HasPrefix(text, "```json") {
		text = strings.TrimPrefix(text, "```json")
		text = strings.TrimSuffix(strings.TrimSpace(text), "```")
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &draft); err != nil || draft.Name == "" || draft.YAML == "" {
		return aiDraft{}, errors.New("AI 未返回有效的 Compose 草稿，请重新生成")
	}
	if len(draft.YAML)+len(draft.Environment)+len(draft.Override) > 3<<20 {
		return aiDraft{}, errors.New("AI 生成的配置过大")
	}
	return draft, nil
}

func generateAIDraft(ctx context.Context, request string) (aiDraft, error) {
	output, err := runPigo(ctx, "你是 NAS Docker Compose 配置助手。只返回一个 JSON 对象，字段为 name、yaml、environment、override，均为字符串。name 用小写英文字母、数字和连字符。yaml 是可部署的 Compose 配置。仅使用用户明确要求的端口和宿主机目录；默认用 Docker 命名卷保存数据。不得使用 privileged、host 网络、Docker socket 或危险挂载。需要密码时在 environment 中使用可编辑的占位值。不要 Markdown 或解释。", request)
	if err != nil {
		return aiDraft{}, err
	}
	return parseAIDraft(output)
}

func runPigo(ctx context.Context, systemPrompt, request string) ([]byte, error) {
	settings, err := loadAISettings()
	if err != nil {
		return nil, errors.New("读取 AI 设置失败")
	}
	if settings.Model == "" || settings.BaseURL == "" {
		return nil, errors.New("请先在设置页配置 AI 模型和 API 地址")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	home, err := os.MkdirTemp("", "dockdog-ai-")
	if err != nil {
		return nil, errors.New("无法创建 AI 临时会话")
	}
	defer os.RemoveAll(home)
	cmd := exec.CommandContext(ctx, "pigo", "--no-tools", "--no-skills", "--no-prompt-templates", "--protocol", "openai", "--base-url", settings.BaseURL, "--model", settings.Model,
		"--system-prompt", systemPrompt, "-p", request)
	cmd.Dir = home
	key := os.Getenv("DOCKDOG_AI_API_KEY")
	if key == "" {
		key = "unused"
	}
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OPENAI_API_KEY=" + key}
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("AI 生成超时或已取消: %w", ctx.Err())
	}
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, errors.New("未安装 pigo")
		}
		return nil, errors.New("AI 生成失败，请检查模型地址和凭据")
	}
	return output, nil
}

type pigoSessionEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionId"`
	Text      string `json:"text"`
}

var pigoSessionIDPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9]{6}$`)

func parsePigoSessionOutput(output []byte) (string, string, error) {
	return readPigoSessionOutput(bytes.NewReader(output))
}

func readPigoSessionOutput(output io.Reader) (string, string, error) {
	var sessionID, message string
	scanner := bufio.NewScanner(output)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var parseErr error
	for scanner.Scan() {
		var event pigoSessionEvent
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			parseErr = fmt.Errorf("Agent session 输出无效")
			continue
		}
		switch event.Type {
		case "agent_start":
			if event.SessionID != "" {
				sessionID = event.SessionID
			}
		case "turn_end":
			if event.Text != "" {
				message = event.Text
			}
		}
	}
	if err := scanner.Err(); err != nil {
		_, _ = io.Copy(io.Discard, output)
		return "", "", err
	}
	if parseErr != nil {
		return "", "", parseErr
	}
	if !pigoSessionIDPattern.MatchString(sessionID) || message == "" {
		return "", "", fmt.Errorf("Agent 未返回有效 session 或回复")
	}
	return message, sessionID, nil
}

var pigoSessionLocks sync.Map

func lockPigoSession(sessionID string) func() {
	if sessionID == "" {
		return func() {}
	}
	value, _ := pigoSessionLocks.LoadOrStore(sessionID, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

func runPigoSession(ctx context.Context, systemPrompt, request, resumeID string) ([]byte, string, error) {
	settings, err := loadAISettings()
	if err != nil {
		return nil, "", errors.New("读取 AI 设置失败")
	}
	if settings.Model == "" || settings.BaseURL == "" {
		return nil, "", errors.New("请先在设置页配置 AI 模型和 API 地址")
	}
	if resumeID != "" && !pigoSessionIDPattern.MatchString(resumeID) {
		return nil, "", errors.New("Agent session 标识无效，请新建对话")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	home, err := os.MkdirTemp("", "dockdog-ai-")
	if err != nil {
		return nil, "", errors.New("无法创建 AI 临时会话")
	}
	defer os.RemoveAll(home)
	pigoHome := filepath.Join(dataDir(), "agent-runtime")
	if err := os.MkdirAll(pigoHome, 0700); err != nil {
		return nil, "", errors.New("无法创建 Agent 会话存储")
	}
	if err := os.Chmod(pigoHome, 0700); err != nil {
		return nil, "", errors.New("无法保护 Agent 会话存储")
	}
	args := []string{"--no-tools", "--no-skills", "--no-prompt-templates", "--protocol", "openai", "--base-url", settings.BaseURL, "--model", settings.Model, "--system-prompt", systemPrompt, "--output-format", "stream-json"}
	if resumeID != "" {
		args = append(args, "--resume", resumeID)
	}
	args = append(args, "-p", request)
	cmd := exec.CommandContext(ctx, "pigo", args...)
	cmd.Dir = home
	key := os.Getenv("DOCKDOG_AI_API_KEY")
	if key == "" {
		key = "unused"
	}
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "PIGO_HOME=" + pigoHome, "OPENAI_API_KEY=" + key}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, "", errors.New("未安装 pigo")
		}
		return nil, "", errors.New("无法启动 pigo")
	}
	message, sessionID, parseErr := readPigoSessionOutput(stdout)
	err = cmd.Wait()
	if ctx.Err() != nil {
		return nil, "", fmt.Errorf("AI 生成超时或已取消: %w", ctx.Err())
	}
	if err != nil {
		return nil, "", errors.New("AI 生成失败，请检查模型地址和凭据")
	}
	if parseErr != nil {
		return nil, "", parseErr
	}
	if resumeID != "" && sessionID != resumeID {
		return nil, "", errors.New("Agent 恢复了错误的 session，请新建对话")
	}
	return []byte(message), sessionID, nil
}

func aiDraftHandler(w http.ResponseWriter, r *http.Request) {
	if !authenticated(r) {
		jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
		return
	}
	var request struct {
		Prompt string `json:"prompt"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&request); err != nil || len(strings.TrimSpace(request.Prompt)) < 5 {
		jsonResponse(w, map[string]string{"error": "请描述要部署的应用"}, http.StatusBadRequest)
		return
	}
	request.Prompt = strings.TrimSpace(request.Prompt)
	if len(request.Prompt) > 4000 {
		jsonResponse(w, map[string]string{"error": "需求描述过长"}, http.StatusBadRequest)
		return
	}
	result, err := generateAIDraft(r.Context(), request.Prompt)
	if err != nil {
		jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
		return
	}
	jsonResponse(w, result, http.StatusOK)
}
