package agent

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
	"strings"
	"time"
)

// Message is one OpenAI-compatible chat message.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// ToolCall is a model-requested function invocation.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall carries the tool name and its JSON arguments.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatRequest is one completion request.
type ChatRequest struct {
	Model    string
	Messages []Message
	Tools    []map[string]any
	OnDelta  func(string)
}

// ChatResponse is the assistant message returned by the model.
type ChatResponse struct {
	Message      Message
	FinishReason string
}

// Model is the orchestration dependency used by Runtime.
type Model interface {
	Chat(ctx context.Context, request ChatRequest) (ChatResponse, error)
}

// OpenAIClient calls an OpenAI-compatible /chat/completions endpoint with
// function calling enabled. It intentionally has no provider-specific logic.
type OpenAIClient struct {
	BaseURL string
	APIKey  string
	Model   string
	Client  *http.Client
}

type openAIRequest struct {
	Model    string           `json:"model"`
	Messages []Message        `json:"messages"`
	Tools    []map[string]any `json:"tools,omitempty"`
	Stream   bool             `json:"stream,omitempty"`
}

type openAIResponse struct {
	Choices []struct {
		Message struct {
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Chat performs one chat completion and reports text fragments when requested.
func (c *OpenAIClient) Chat(ctx context.Context, request ChatRequest) (ChatResponse, error) {
	endpoint, err := chatCompletionsURL(c.BaseURL)
	if err != nil {
		return ChatResponse{}, err
	}
	model := strings.TrimSpace(c.Model)
	if model == "" {
		model = request.Model
	}
	if model == "" {
		return ChatResponse{}, errors.New("模型名称未配置")
	}
	body, err := json.Marshal(openAIRequest{Model: model, Messages: request.Messages, Tools: request.Tools, Stream: request.OnDelta != nil})
	if err != nil {
		return ChatResponse{}, err
	}
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return ChatResponse{}, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	if request.OnDelta != nil {
		httpRequest.Header.Set("Accept", "text/event-stream, application/json")
	}
	if c.APIKey != "" {
		httpRequest.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	client := c.Client
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	response, err := client.Do(httpRequest)
	if err != nil {
		if ctx.Err() != nil {
			return ChatResponse{}, fmt.Errorf("模型请求已取消或超时: %w", ctx.Err())
		}
		return ChatResponse{}, fmt.Errorf("无法连接模型 API: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 200 && response.StatusCode < 300 &&
		strings.HasPrefix(strings.ToLower(response.Header.Get("Content-Type")), "text/event-stream") {
		return readChatStream(response.Body, request.OnDelta)
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return ChatResponse{}, fmt.Errorf("读取模型响应失败: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		var failure openAIResponse
		message := ""
		if json.Unmarshal(payload, &failure) == nil && failure.Error != nil {
			message = strings.TrimSpace(failure.Error.Message)
		}
		if message == "" {
			message = http.StatusText(response.StatusCode)
		}
		if runes := []rune(message); len(runes) > 300 {
			message = string(runes[:300]) + "…"
		}
		return ChatResponse{}, fmt.Errorf("模型 API 返回 %d: %s", response.StatusCode, message)
	}
	var decoded openAIResponse
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return ChatResponse{}, fmt.Errorf("模型响应不是有效 JSON: %w", err)
	}
	if decoded.Error != nil && strings.TrimSpace(decoded.Error.Message) != "" {
		return ChatResponse{}, fmt.Errorf("模型 API 错误: %s", strings.TrimSpace(decoded.Error.Message))
	}
	if len(decoded.Choices) == 0 {
		return ChatResponse{}, errors.New("模型未返回任何 choices")
	}
	choice := decoded.Choices[0]
	message := Message{Role: "assistant", Content: decodeContent(choice.Message.Content)}
	for _, call := range choice.Message.ToolCalls {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			continue
		}
		arguments := strings.TrimSpace(call.Function.Arguments)
		if arguments == "" {
			arguments = "{}"
		}
		callType := call.Type
		if callType == "" {
			callType = "function"
		}
		message.ToolCalls = append(message.ToolCalls, ToolCall{
			ID: call.ID, Type: callType, Function: FunctionCall{Name: name, Arguments: arguments},
		})
	}
	return ChatResponse{Message: message, FinishReason: choice.FinishReason}, nil
}

func readChatStream(body io.Reader, onDelta func(string)) (ChatResponse, error) {
	const maxBytes = 4 << 20
	scanner := bufio.NewScanner(io.LimitReader(body, maxBytes))
	scanner.Buffer(make([]byte, 4096), maxBytes)
	var content strings.Builder
	result := ChatResponse{Message: Message{Role: "assistant"}}
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			result.Message.Content = content.String()
			return result, nil
		}
		var chunk struct {
			Error   *struct{ Message string } `json:"error"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content   json.RawMessage `json:"content"`
					ToolCalls []struct {
						Index int `json:"index"`
						ToolCall
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return ChatResponse{}, fmt.Errorf("模型流式响应格式无效: %w", err)
		}
		if chunk.Error != nil {
			return ChatResponse{}, fmt.Errorf("模型 API 错误: %s", chunk.Error.Message)
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		choice := chunk.Choices[0]
		result.FinishReason = choice.FinishReason
		if text := decodeContent(choice.Delta.Content); text != "" {
			content.WriteString(text)
			if onDelta != nil {
				onDelta(text)
			}
		}
		for _, part := range choice.Delta.ToolCalls {
			if part.Index < 0 || part.Index >= 128 {
				return ChatResponse{}, errors.New("模型工具调用索引无效")
			}
			for len(result.Message.ToolCalls) <= part.Index {
				result.Message.ToolCalls = append(result.Message.ToolCalls, ToolCall{})
			}
			call := &result.Message.ToolCalls[part.Index]
			call.ID += part.ID
			if part.Type != "" {
				call.Type = part.Type
			}
			call.Function.Name += part.Function.Name
			call.Function.Arguments += part.Function.Arguments
		}
	}
	if err := scanner.Err(); err != nil {
		return ChatResponse{}, fmt.Errorf("读取模型响应失败: %w", err)
	}
	if result.FinishReason != "" {
		result.Message.Content = content.String()
		return result, nil
	}
	return ChatResponse{}, errors.New("模型流式响应中途中断")
}

func chatCompletionsURL(baseURL string) (string, error) {
	baseURL = strings.TrimSpace(baseURL)
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("模型 API 地址无效，请填写 HTTP(S) 地址")
	}
	path := strings.TrimRight(parsed.Path, "/")
	if strings.HasSuffix(path, "/chat/completions") {
		parsed.Path = path
	} else {
		parsed.Path = path + "/chat/completions"
	}
	return parsed.String(), nil
}

func decodeContent(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var builder strings.Builder
		for _, block := range blocks {
			if block.Type == "text" || block.Type == "output_text" {
				builder.WriteString(block.Text)
			}
		}
		return builder.String()
	}
	return ""
}
