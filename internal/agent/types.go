package agent

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// Run status values.
const (
	StatusQueued           = "queued"
	StatusRunning          = "running"
	StatusAwaitingApproval = "awaiting_approval"
	StatusCompleted        = "completed"
	StatusFailed           = "failed"
)

// Step status values.
const (
	StepPending   = "pending"
	StepCompleted = "completed"
	StepRejected  = "rejected"
	StepError     = "error"
)

// Step is one visible unit of work in a run's timeline.
type Step struct {
	Kind      string          `json:"kind"`
	CallID    string          `json:"callId,omitempty"`
	Name      string          `json:"name"`
	Title     string          `json:"title,omitempty"`
	Risk      Risk            `json:"risk,omitempty"`
	Scope     Scope           `json:"scope,omitempty"`
	Status    string          `json:"status"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Preview   any             `json:"preview,omitempty"`
	Result    any             `json:"result,omitempty"`
	Error     string          `json:"error,omitempty"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// PendingCall is an approval request persisted with a run. Arguments are
// redacted before persistence; raw arguments live only in Runtime memory until
// the user decides, so secrets are never written to SQLite by this layer.
type PendingCall struct {
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Risk        Risk            `json:"risk"`
	Arguments   json.RawMessage `json:"arguments"`
	Preview     any             `json:"preview,omitempty"`
	// Secrets lists the DOCKDOG_SECRET_* placeholders in the raw arguments that
	// still need a value. The workbench renders one password field per entry and
	// posts the values back with the approval; the runtime substitutes them in
	// memory only.
	Secrets []string `json:"secrets,omitempty"`
	// ReusedSecrets lists placeholders whose value was found by the tool (for
	// example a credential already stored for the project being updated). Those
	// values never leave process memory: they are not listed in Secrets, not
	// persisted, and not shown to the model.
	ReusedSecrets []string `json:"reusedSecrets,omitempty"`
}

// Run is one agent turn: a user prompt, zero or more tool calls and a final reply.
type Run struct {
	ID        string        `json:"id"`
	SessionID string        `json:"sessionId"`
	Status    string        `json:"status"`
	Prompt    string        `json:"prompt"`
	Reply     string        `json:"reply,omitempty"`
	Error     string        `json:"error,omitempty"`
	Model     string        `json:"model,omitempty"`
	Steps     []Step        `json:"steps"`
	Pending   []PendingCall `json:"pending,omitempty"`
	Messages  []Message     `json:"messages,omitempty"`
	CreatedAt time.Time     `json:"createdAt"`
	UpdatedAt time.Time     `json:"updatedAt"`
}

// Clone returns a deep copy safe to hand to HTTP handlers.
func (run *Run) Clone() *Run {
	if run == nil {
		return nil
	}
	data, err := json.Marshal(run)
	if err != nil {
		copy := *run
		return &copy
	}
	var copy Run
	if json.Unmarshal(data, &copy) != nil {
		return nil
	}
	if copy.Steps == nil {
		copy.Steps = []Step{}
	}
	return &copy
}

// IsActive reports whether a run still owns its session.
func IsActive(status string) bool {
	return status == StatusQueued || status == StatusRunning || status == StatusAwaitingApproval
}

// IsTerminal reports whether a run has finished.
func IsTerminal(status string) bool {
	return status == StatusCompleted || status == StatusFailed
}

// RedactArguments returns a copy of tool arguments with secret-looking values hidden.
func RedactArguments(raw json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(`{}`)
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return json.RawMessage(`{}`)
	}
	sanitized := redactValue("", value)
	data, err := json.Marshal(sanitized)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return data
}

func redactValue(key string, value any) any {
	if key != "" {
		if isConfigKey(key) {
			if text, ok := value.(string); ok {
				return RedactConfigText(text)
			}
		}
		if isSecretKey(key) {
			if text, ok := value.(string); ok {
				if rendered, has := redactSecretValue(text); has {
					return rendered
				}
			}
			return "[已隐藏]"
		}
	}
	switch typed := value.(type) {
	case map[string]any:
		copy := make(map[string]any, len(typed))
		for childKey, child := range typed {
			copy[childKey] = redactValue(childKey, child)
		}
		return copy
	case []any:
		copy := make([]any, len(typed))
		for index, child := range typed {
			copy[index] = redactValue("", child)
		}
		return copy
	default:
		return value
	}
}

func isConfigKey(key string) bool {
	switch strings.ToLower(key) {
	case "yaml", "environment", "override", "compose":
		return true
	}
	return false
}

// IsSecretKey reports whether an argument or environment key looks sensitive.
func IsSecretKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	for _, marker := range []string{"PASSWORD", "PASSWD", "SECRET", "TOKEN", "API_KEY", "APIKEY", "PRIVATE_KEY", "ACCESS_KEY", "CREDENTIAL"} {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return false
}

func isSecretKey(key string) bool {
	lower := strings.ToLower(key)
	return IsSecretKey(lower) || strings.Contains(lower, "authorization") || strings.Contains(lower, "cookie")
}

// secretPlaceholderPattern matches the placeholders a model writes where a real
// secret is required, e.g. DOCKDOG_SECRET_DB_PASSWORD. The word boundaries keep
// the pattern from matching inside a longer identifier.
var (
	secretPlaceholderPattern = regexp.MustCompile(`\bDOCKDOG_SECRET_[A-Z0-9_]+\b`)
	validSecretNamePattern   = regexp.MustCompile(`^DOCKDOG_SECRET_[A-Z0-9_]+$`)
)

// ValidSecretName reports whether name is a well-formed secret placeholder.
func ValidSecretName(name string) bool {
	return len(name) <= 80 && validSecretNamePattern.MatchString(name)
}

// SecretPlaceholders returns the distinct DOCKDOG_SECRET_* placeholders found
// in text, in order of first appearance. A nil result means there are none.
func SecretPlaceholders(text []byte) []string {
	matches := secretPlaceholderPattern.FindAll(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	names := make([]string, 0, len(matches))
	for _, match := range matches {
		name := string(match)
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// ApplySecrets substitutes DOCKDOG_SECRET_* placeholders in raw tool arguments
// with values collected at approval time. Substitution works on the JSON text so
// a placeholder can sit anywhere inside a string value (Compose YAML, .env text
// or a plain argument); secret values are JSON-escaped. The returned slice names
// the placeholders that still have no value. Callers must keep the result in
// memory and never persist or echo it.
func ApplySecrets(raw json.RawMessage, secrets map[string]string) (json.RawMessage, []string) {
	placeholders := SecretPlaceholders(raw)
	if len(placeholders) == 0 {
		return raw, nil
	}
	missing := make([]string, 0)
	values := make(map[string]string, len(placeholders))
	for _, name := range placeholders {
		value := secrets[name]
		if strings.TrimSpace(value) == "" {
			missing = append(missing, name)
			continue
		}
		values[name] = value
	}
	if len(values) == 0 {
		return raw, missing
	}
	var escapeErr error
	substituted := secretPlaceholderPattern.ReplaceAllStringFunc(string(raw), func(name string) string {
		value, ok := values[name]
		if !ok {
			return name
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			escapeErr = err
			return name
		}
		return string(encoded[1 : len(encoded)-1])
	})
	if escapeErr != nil {
		return raw, placeholders
	}
	return json.RawMessage(substituted), missing
}

// redactSecretValue keeps DOCKDOG_SECRET_* placeholders visible while hiding
// everything else. The original text is preserved only when it consists of
// placeholders and harmless wrapper syntax (quotes, ${...}, whitespace).
func redactSecretValue(value string) (string, bool) {
	placeholders := SecretPlaceholders([]byte(value))
	if len(placeholders) == 0 {
		return "", false
	}
	rest := value
	for _, name := range placeholders {
		rest = strings.ReplaceAll(rest, name, "")
	}
	rest = strings.NewReplacer(`"`, "", `'`, "", "${", "", "}", "", " ", "", "\t", "", "\r", "").Replace(rest)
	if rest == "" {
		return strings.TrimSpace(value), true
	}
	return strings.Join(placeholders, ", "), true
}

// RedactConfigText masks secret-looking assignments in YAML and .env text while
// preserving DOCKDOG_SECRET_* placeholders so the model and the approval card
// can still see which secrets a call needs. It is intentionally line based:
// Dockdog does not parse arbitrary user YAML.
func RedactConfigText(text string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		if strings.HasPrefix(trimmed, "- ") {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "- "))
		}
		if strings.Contains(trimmed, "=") && (!strings.Contains(trimmed, ":") || strings.Index(trimmed, "=") < strings.Index(trimmed, ":")) {
			key, value, _ := strings.Cut(trimmed, "=")
			if IsSecretKey(key) {
				if rendered, ok := redactSecretValue(strings.TrimSpace(value)); ok {
					lines[index] = indent + strings.TrimSpace(key) + "=" + rendered
				} else {
					lines[index] = indent + strings.TrimSpace(key) + `="[已隐藏]"`
				}
			}
			continue
		}
		if strings.Contains(trimmed, ":") {
			key, value, _ := strings.Cut(trimmed, ":")
			if IsSecretKey(key) {
				if rendered, ok := redactSecretValue(strings.TrimSpace(value)); ok {
					lines[index] = indent + strings.TrimSpace(key) + ": " + rendered
				} else {
					lines[index] = indent + strings.TrimSpace(key) + `: "[已隐藏]"`
				}
			}
		}
	}
	return strings.Join(lines, "\n")
}

// RedactEnvText masks only secret-looking .env values while preserving comments.
func RedactEnvText(text string) string { return RedactConfigText(text) }

// sanitizeToolCalls hides secret arguments before assistant messages are persisted.
func sanitizeToolCalls(calls []ToolCall) []ToolCall {
	result := make([]ToolCall, 0, len(calls))
	for _, call := range calls {
		copy := call
		copy.Function.Arguments = string(RedactArguments(json.RawMessage(call.Function.Arguments)))
		result = append(result, copy)
	}
	return result
}

// truncateText bounds model context and API payloads without splitting UTF-8 runes.
func truncateText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	if limit <= 1 {
		return ""
	}
	cut := limit
	for cut > 0 && !utf8.ValidString(text[:cut]) {
		cut--
	}
	return text[:cut] + "…[已截断]"
}

func compactJSON(value any, limit int) json.RawMessage {
	data, err := json.Marshal(value)
	if err != nil {
		data = []byte(`null`)
	}
	if len(data) > limit {
		wrapped := map[string]any{"truncated": true, "preview": truncateText(string(data), limit-64)}
		data, _ = json.Marshal(wrapped)
	}
	return data
}
