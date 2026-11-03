package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type agentField struct {
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	How         string   `json:"how"`
	Why         string   `json:"why"`
	Type        string   `json:"type"`
	Placeholder string   `json:"placeholder,omitempty"`
	Options     []string `json:"options,omitempty"`
	Required    bool     `json:"required"`
}

type agentReply struct {
	Message   string       `json:"message"`
	Fields    []agentField `json:"fields"`
	Draft     *aiDraft     `json:"draft,omitempty"`
	SessionID string       `json:"sessionId,omitempty"`
}

type agentRequest struct {
	SessionID string            `json:"sessionId"`
	Message   string            `json:"message"`
	Answers   map[string]string `json:"answers"`
}

type agentSessionInfo struct {
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updatedAt"`
	Model     string    `json:"model,omitempty"`
	Preview   string    `json:"preview,omitempty"`
}

type agentSessionTurn struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type agentSessionView struct {
	SessionID string             `json:"sessionId"`
	Turns     []agentSessionTurn `json:"turns"`
	Fields    []agentField       `json:"fields"`
	Draft     *aiDraft           `json:"draft,omitempty"`
}

type pigoSessionHeader struct {
	ID        string    `json:"id"`
	UpdatedAt time.Time `json:"updatedAt"`
	Model     string    `json:"model"`
}

type pigoSessionEntry struct {
	ID        string          `json:"id"`
	ParentID  string          `json:"parentId"`
	Timestamp time.Time       `json:"timestamp"`
	Message   json.RawMessage `json:"message"`
}

type pigoSessionMessage struct {
	Role    string `json:"role"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

var agentFieldKey = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func pigoSessionDir() string { return filepath.Join(dataDir(), "agent-runtime", "sessions") }

func listAgentSessions() ([]agentSessionInfo, error) {
	entries, err := os.ReadDir(pigoSessionDir())
	if os.IsNotExist(err) {
		return []agentSessionInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	items := make([]agentSessionInfo, 0, len(entries))
	for _, entry := range entries {
		id := strings.TrimSuffix(entry.Name(), ".jsonl")
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") || !pigoSessionIDPattern.MatchString(id) {
			continue
		}
		file, err := os.Open(filepath.Join(pigoSessionDir(), entry.Name()))
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		var header pigoSessionHeader
		if scanner.Scan() && json.Unmarshal(scanner.Bytes(), &header) == nil && header.ID == id {
			preview := ""
			if scanner.Scan() {
				var entry pigoSessionEntry
				var message pigoSessionMessage
				if json.Unmarshal(scanner.Bytes(), &entry) == nil && json.Unmarshal(entry.Message, &message) == nil && message.Role == "user" && len(message.Content) > 0 {
					preview = strings.TrimSpace(message.Content[0].Text)
					var turn struct {
						Message string `json:"message"`
					}
					if json.Unmarshal([]byte(preview), &turn) == nil && turn.Message != "" {
						preview = turn.Message
					}
					if runes := []rune(preview); len(runes) > 100 {
						preview = string(runes[:100]) + "…"
					}
				}
			}
			items = append(items, agentSessionInfo{ID: id, UpdatedAt: header.UpdatedAt, Model: header.Model, Preview: preview})
		}
		_ = file.Close()
	}
	sort.Slice(items, func(i, j int) bool { return items[i].UpdatedAt.After(items[j].UpdatedAt) })
	return items, nil
}

func loadAgentSession(id string) (agentSessionView, error) {
	if !pigoSessionIDPattern.MatchString(id) {
		return agentSessionView{}, fmt.Errorf("Agent session 标识无效")
	}
	file, err := os.Open(filepath.Join(pigoSessionDir(), id+".jsonl"))
	if err != nil {
		return agentSessionView{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return agentSessionView{}, err
	}
	if info.Size() > 32<<20 {
		return agentSessionView{}, fmt.Errorf("Agent session 超过 32 MiB，无法在页面中恢复")
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	if !scanner.Scan() {
		return agentSessionView{}, fmt.Errorf("Agent session 为空或损坏")
	}
	var header pigoSessionHeader
	if err := json.Unmarshal(scanner.Bytes(), &header); err != nil || header.ID != id {
		return agentSessionView{}, fmt.Errorf("Agent session 头信息无效")
	}
	entries := []pigoSessionEntry{}
	children := map[string]bool{}
	byID := map[string]pigoSessionEntry{}
	for scanner.Scan() {
		var entry pigoSessionEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			return agentSessionView{}, fmt.Errorf("Agent session 消息无效")
		}
		entries = append(entries, entry)
		byID[entry.ID] = entry
		children[entry.ParentID] = true
	}
	if err := scanner.Err(); err != nil {
		return agentSessionView{}, err
	}
	var leaf pigoSessionEntry
	for _, entry := range entries {
		if !children[entry.ID] && (leaf.ID == "" || entry.Timestamp.After(leaf.Timestamp)) {
			leaf = entry
		}
	}
	var branch []pigoSessionEntry
	for leaf.ID != "" {
		branch = append(branch, leaf)
		leaf = byID[leaf.ParentID]
	}
	view := agentSessionView{SessionID: id, Turns: []agentSessionTurn{}, Fields: []agentField{}}
	for i, j := 0, len(branch)-1; i < j; i, j = i+1, j-1 {
		branch[i], branch[j] = branch[j], branch[i]
	}
	for _, entry := range branch {
		var message pigoSessionMessage
		if json.Unmarshal(entry.Message, &message) != nil {
			continue
		}
		var content strings.Builder
		for _, block := range message.Content {
			if block.Type == "text" {
				content.WriteString(block.Text)
			}
		}
		text := content.String()
		switch message.Role {
		case "user":
			var turn struct {
				Message string            `json:"message"`
				Answers map[string]string `json:"answers"`
			}
			if json.Unmarshal([]byte(text), &turn) == nil && (turn.Message != "" || len(turn.Answers) > 0) {
				text = turn.Message
				if len(turn.Answers) > 0 {
					text = "已提交配置"
				}
			}
			if text != "" {
				view.Turns = append(view.Turns, agentSessionTurn{Role: "user", Content: text})
			}
		case "assistant":
			reply, err := parseAgentReply([]byte(text))
			if err == nil {
				view.Turns = append(view.Turns, agentSessionTurn{Role: "assistant", Content: reply.Message})
				view.Fields, view.Draft = reply.Fields, reply.Draft
			} else if text != "" {
				view.Turns = append(view.Turns, agentSessionTurn{Role: "assistant", Content: text})
			}
		}
	}
	return view, nil
}

func handleAgentSessions(w http.ResponseWriter, r *http.Request, path string) bool {
	if path == "/ai/sessions" && r.Method == http.MethodGet {
		if !authenticated(r) {
			jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
			return true
		}
		items, err := listAgentSessions()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取 Agent 会话失败"}, http.StatusInternalServerError)
		} else {
			jsonResponse(w, map[string]any{"sessions": items}, http.StatusOK)
		}
		return true
	}
	if !strings.HasPrefix(path, "/ai/sessions/") {
		return false
	}
	if !authenticated(r) {
		jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
		return true
	}
	id := strings.TrimPrefix(path, "/ai/sessions/")
	if strings.Contains(id, "/") || !pigoSessionIDPattern.MatchString(id) {
		jsonResponse(w, map[string]string{"error": "Agent session 标识无效"}, http.StatusBadRequest)
		return true
	}
	unlock := lockPigoSession(id)
	defer unlock()
	switch r.Method {
	case http.MethodGet:
		view, err := loadAgentSession(id)
		if err != nil {
			jsonResponse(w, map[string]string{"error": "Agent 会话不存在或无法读取"}, http.StatusNotFound)
		} else {
			jsonResponse(w, view, http.StatusOK)
		}
	case http.MethodDelete:
		if err := os.Remove(filepath.Join(pigoSessionDir(), id+".jsonl")); err != nil {
			jsonResponse(w, map[string]string{"error": "Agent 会话不存在或无法删除"}, http.StatusNotFound)
		} else {
			jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		}
	default:
		jsonResponse(w, map[string]string{"error": "不支持此操作"}, http.StatusMethodNotAllowed)
	}
	return true
}

func parseAgentReply(output []byte) (agentReply, error) {
	var reply agentReply
	text := strings.TrimSpace(string(output))
	if strings.HasPrefix(text, "```json") {
		text = strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(text, "```json")), "```")
	}
	if len(text) > 128<<10 || json.Unmarshal([]byte(strings.TrimSpace(text)), &reply) != nil || strings.TrimSpace(reply.Message) == "" || len(reply.Message) > 4000 || len(reply.Fields) > 8 {
		return agentReply{}, errors.New("Agent 未返回有效回复，请重试")
	}
	seen := map[string]bool{}
	for _, field := range reply.Fields {
		if !agentFieldKey.MatchString(field.Key) || seen[field.Key] || field.Label == "" || field.How == "" || field.Why == "" || len(field.Label) > 100 || len(field.How) > 300 || len(field.Why) > 300 || len(field.Placeholder) > 100 {
			return agentReply{}, errors.New("Agent 表单信息不完整，请重试")
		}
		seen[field.Key] = true
		switch field.Type {
		case "text", "path", "port", "password", "select":
		default:
			return agentReply{}, errors.New("Agent 表单类型无效，请重试")
		}
		if field.Type == "select" && (len(field.Options) < 2 || len(field.Options) > 10) {
			return agentReply{}, errors.New("Agent 表单选项无效，请重试")
		}
		for _, option := range field.Options {
			if option == "" || len(option) > 100 {
				return agentReply{}, errors.New("Agent 表单选项无效，请重试")
			}
		}
		if field.Type != "password" && (strings.Contains(field.Label, "密码") || strings.Contains(field.Label, "密钥") || strings.Contains(strings.ToLower(field.Label), "token") || strings.Contains(strings.ToLower(field.Label), "secret")) {
			return agentReply{}, errors.New("敏感字段必须使用密码输入框，请重试")
		}
	}
	if reply.Draft != nil {
		if reply.Draft.Name == "" || reply.Draft.YAML == "" || len(reply.Draft.YAML)+len(reply.Draft.Environment)+len(reply.Draft.Override) > 64<<10 || len(reply.Fields) != 0 {
			return agentReply{}, errors.New("Agent 草稿不完整，请重试")
		}
	}
	return reply, nil
}

func agentChatHandler(w http.ResponseWriter, r *http.Request) {
	if !authenticated(r) {
		jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
		return
	}
	var req agentRequest
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req) != nil || len(req.Answers) > 8 || utf8.RuneCountInString(req.Message) > 4000 || (strings.TrimSpace(req.Message) == "" && len(req.Answers) == 0) {
		jsonResponse(w, map[string]string{"error": "对话请求无效"}, http.StatusBadRequest)
		return
	}
	if req.SessionID != "" && !pigoSessionIDPattern.MatchString(req.SessionID) {
		jsonResponse(w, map[string]string{"error": "Agent session 标识无效，请新建对话"}, http.StatusBadRequest)
		return
	}
	for key, value := range req.Answers {
		if !agentFieldKey.MatchString(key) || utf8.RuneCountInString(value) > 2048 {
			jsonResponse(w, map[string]string{"error": "表单内容无效"}, http.StatusBadRequest)
			return
		}
	}
	turn, _ := json.Marshal(struct {
		Message string            `json:"message"`
		Answers map[string]string `json:"answers"`
	}{req.Message, req.Answers})
	unlock := lockPigoSession(req.SessionID)
	defer unlock()
	output, sessionID, err := runPigoSession(r.Context(), "你是 NAS Docker 应用部署 Agent。根据对话逐步收集必要信息，再生成 Compose 草稿。只能返回 JSON 对象：message 字符串，fields 数组，draft 对象或 null。fields 每项必须有 key(小写英文和下划线)、label(填写什么)、how(具体怎么填写，含示例或格式)、why(为什么需要)、type(text/path/port/password/select)、required 布尔值；select 还要 options 字符串数组。仅询问确实需要用户决定的项目，不要询问可以安全默认的值；缺少必填信息时返回 fields 且 draft 为 null。用户提问时可只回复 message。信息足够时 fields 为空，draft 为 {name,yaml,environment,override}。name 用小写英文字母、数字和连字符。只使用用户明确要求的宿主机端口和目录，其他持久数据用 Docker 命名卷。禁止 privileged、host 网络、Docker socket 和危险挂载。密码答案会以 DOCKDOG_SECRET_ 开头的标记代替真实值，必须在 environment 中写成单独的 KEY=DOCKDOG_SECRET_... 行，不能加引号，不能放进 yaml 或 message。不得在 message、how、why 中回显密码。除密码标记外 Compose 不得留下待填写占位符。不能调用工具或声称已部署。已有草稿需要按用户新要求修改。只返回 JSON，不要 Markdown。", string(turn), req.SessionID)
	if err == nil {
		var reply agentReply
		reply, err = parseAgentReply(output)
		if err == nil {
			reply.SessionID = sessionID
			jsonResponse(w, reply, http.StatusOK)
			return
		}
	}
	jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
}
