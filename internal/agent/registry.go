// Package agent contains Dockdog's agent-native runtime: a capability registry,
// an OpenAI-compatible tool-calling model adapter and a resumable run loop.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

// Risk describes how much damage a tool can do if the model invokes it badly.
type Risk string

const (
	RiskLow  Risk = "low"
	RiskHigh Risk = "high"
)

// Scope is the permission a principal must hold to see or invoke a tool.
type Scope string

const (
	ScopeRead    Scope = "read"
	ScopeOperate Scope = "operate"
	ScopeDeploy  Scope = "deploy"
)

var allScopes = []Scope{ScopeRead, ScopeOperate, ScopeDeploy}

// AllScopes returns a copy of every supported scope.
func AllScopes() []Scope { return append([]Scope(nil), allScopes...) }

// Handler executes a validated tool call.
type Handler func(ctx context.Context, args json.RawMessage) (any, error)

// Inspector validates a high-risk call and builds the preview shown before approval.
// Returning an error turns the call into an immediate tool error instead of a
// pending approval, which lets the model correct invalid input itself.
type Inspector func(ctx context.Context, args json.RawMessage) (any, error)

// Tool is one capability exposed to the model and to external agents.
type Tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Risk        Risk           `json:"risk"`
	Scope       Scope          `json:"scope"`
	Parameters  map[string]any `json:"parameters"`
	Handler     Handler        `json:"-"`
	Inspect     Inspector      `json:"-"`
	// ReuseSecrets optionally supplies values for some DOCKDOG_SECRET_*
	// placeholders from state the tool already owns (for example the saved
	// .env of the project being updated). The runtime keeps these values in
	// process memory only: it does not ask the user for them, does not add them
	// to the pending call's Secrets list, and never persists or echoes them.
	ReuseSecrets func(ctx context.Context, args json.RawMessage) map[string]string `json:"-"`
}

// Definition is the machine-readable description returned by the manifest.
type Definition struct {
	Name             string         `json:"name"`
	Title            string         `json:"title"`
	Description      string         `json:"description"`
	Risk             Risk           `json:"risk"`
	Scope            Scope          `json:"scope"`
	RequiresApproval bool           `json:"requiresApproval"`
	Parameters       map[string]any `json:"parameters"`
}

// Definition returns the public description of a tool.
func (t Tool) Definition() Definition {
	return Definition{
		Name: t.Name, Title: t.Title, Description: t.Description, Risk: t.Risk, Scope: t.Scope,
		RequiresApproval: t.Risk != RiskLow && t.Risk != "", Parameters: t.Parameters,
	}
}

// FunctionDefinition is the OpenAI function-calling shape of a tool.
func (t Tool) FunctionDefinition() map[string]any {
	return map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"parameters":  t.Parameters,
		},
	}
}

// ErrUnknownTool is returned when a tool name is not registered.
var ErrUnknownTool = errors.New("unknown tool")

// ErrScopeDenied is returned when the caller's scopes do not cover a tool.
var ErrScopeDenied = errors.New("scope denied")

// Registry owns the set of tools available to the runtime and external callers.
type Registry struct {
	mu       sync.RWMutex
	tools    map[string]Tool
	OnInvoke func(name string, risk Risk, status string)
}

// NewRegistry creates an empty capability registry.
func NewRegistry() *Registry { return &Registry{tools: map[string]Tool{}} }

// Register adds a tool. Names must be unique and well formed.
func (r *Registry) Register(tool Tool) error {
	if !validToolName(tool.Name) {
		return fmt.Errorf("invalid tool name %q", tool.Name)
	}
	if tool.Handler == nil {
		return fmt.Errorf("tool %s has no handler", tool.Name)
	}
	if tool.Scope == "" {
		tool.Scope = ScopeRead
	}
	if tool.Risk == "" {
		tool.Risk = RiskLow
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.tools[tool.Name]; exists {
		return fmt.Errorf("duplicate tool %q", tool.Name)
	}
	r.tools[tool.Name] = tool
	return nil
}

// MustRegister is Register for static tool definitions.
func (r *Registry) MustRegister(tools ...Tool) {
	for _, tool := range tools {
		if err := r.Register(tool); err != nil {
			panic(err)
		}
	}
}

// Get returns one tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tool, ok := r.tools[name]
	return tool, ok
}

// List returns tools visible to the supplied scopes, sorted by name.
// A nil scope list means "all tools" and is only used by trusted internals.
func (r *Registry) List(scopes []Scope) []Tool {
	allowed := scopeSet(scopes)
	r.mu.RLock()
	defer r.mu.RUnlock()
	items := make([]Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		if scopes != nil && !allowed[tool.Scope] {
			continue
		}
		items = append(items, tool)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}

// Definitions returns the public descriptions visible to the supplied scopes.
func (r *Registry) Definitions(scopes []Scope) []Definition {
	tools := r.List(scopes)
	items := make([]Definition, 0, len(tools))
	for _, tool := range tools {
		items = append(items, tool.Definition())
	}
	return items
}

// FunctionDefinitions returns the OpenAI tool schema for the supplied scopes.
func (r *Registry) FunctionDefinitions(scopes []Scope) []map[string]any {
	tools := r.List(scopes)
	items := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		items = append(items, tool.FunctionDefinition())
	}
	return items
}

// ValidateCall checks a tool call against its JSON schema without executing it.
func (r *Registry) ValidateCall(name string, raw json.RawMessage) (Tool, error) {
	tool, ok := r.Get(name)
	if !ok {
		return Tool{}, fmt.Errorf("%w: %s", ErrUnknownTool, name)
	}
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := ValidateArgs(tool.Parameters, raw); err != nil {
		return Tool{}, fmt.Errorf("%s: %w", name, err)
	}
	return tool, nil
}

// Execute validates and runs a tool. Scope policy is enforced by callers because
// the registry itself does not know the current principal.
func (r *Registry) Execute(ctx context.Context, name string, raw json.RawMessage) (any, error) {
	tool, err := r.ValidateCall(name, raw)
	if err != nil {
		return nil, err
	}
	result, err := tool.Handler(ctx, raw)
	if r.OnInvoke != nil {
		status := "completed"
		if err != nil {
			status = "error"
		}
		r.OnInvoke(name, tool.Risk, status)
	}
	return result, err
}

func scopeSet(scopes []Scope) map[Scope]bool {
	set := make(map[Scope]bool, len(scopes))
	for _, scope := range scopes {
		set[scope] = true
	}
	return set
}

func validToolName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for index, char := range name {
		if (char >= 'a' && char <= 'z') || char == '_' || (index > 0 && char >= '0' && char <= '9') {
			continue
		}
		return false
	}
	return true
}

// Schema helpers keep tool declarations compact and consistent.

// Object builds an object schema with additionalProperties disabled.
func Object(properties map[string]any, required ...string) map[string]any {
	schema := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// StringProp declares a string property.
func StringProp(description string, enum ...string) map[string]any {
	property := map[string]any{"type": "string", "description": description}
	if len(enum) > 0 {
		property["enum"] = enum
	}
	return property
}

// BoundedStringProp declares a string with length bounds.
func BoundedStringProp(description string, minLength, maxLength int) map[string]any {
	property := StringProp(description)
	property["minLength"] = minLength
	property["maxLength"] = maxLength
	return property
}

// IntProp declares an integer property with bounds.
func IntProp(description string, minimum, maximum int) map[string]any {
	return map[string]any{"type": "integer", "description": description, "minimum": minimum, "maximum": maximum}
}

// BoolProp declares a boolean property.
func BoolProp(description string) map[string]any {
	return map[string]any{"type": "boolean", "description": description}
}

// ValidateArgs validates JSON arguments against the subset of JSON Schema used
// by Dockdog tools: object/array/string/integer/number/boolean, required,
// additionalProperties:false, enum, length, numeric bounds and array bounds.
func ValidateArgs(schema map[string]any, raw json.RawMessage) error {
	var value any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return fmt.Errorf("arguments are not valid JSON: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return errors.New("arguments contain trailing data")
	}
	return validateValue("$", schema, value)
}

func validateValue(path string, schema map[string]any, value any) error {
	expected, _ := schema["type"].(string)
	switch expected {
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be an object", path)
		}
		properties, _ := schema["properties"].(map[string]any)
		if required, ok := schema["required"].([]string); ok {
			for _, key := range required {
				if _, exists := object[key]; !exists {
					return fmt.Errorf("%s.%s is required", path, key)
				}
			}
		}
		if additional, exists := schema["additionalProperties"]; exists && additional == false {
			for key := range object {
				if _, exists := properties[key]; !exists {
					return fmt.Errorf("%s.%s is not allowed", path, key)
				}
			}
		}
		for key, item := range object {
			child, exists := properties[key].(map[string]any)
			if !exists {
				continue
			}
			if err := validateValue(path+"."+key, child, item); err != nil {
				return err
			}
		}
	case "array":
		items, ok := value.([]any)
		if !ok {
			return fmt.Errorf("%s must be an array", path)
		}
		if minimum, ok := schema["minItems"].(int); ok && len(items) < minimum {
			return fmt.Errorf("%s must contain at least %d items", path, minimum)
		}
		if maximum, ok := schema["maxItems"].(int); ok && len(items) > maximum {
			return fmt.Errorf("%s must contain at most %d items", path, maximum)
		}
		if itemSchema, ok := schema["items"].(map[string]any); ok {
			for index, item := range items {
				if err := validateValue(fmt.Sprintf("%s[%d]", path, index), itemSchema, item); err != nil {
					return err
				}
			}
		}
	case "string":
		text, ok := value.(string)
		if !ok {
			return fmt.Errorf("%s must be a string", path)
		}
		if minimum, ok := schema["minLength"].(int); ok && utf8.RuneCountInString(text) < minimum {
			return fmt.Errorf("%s is too short", path)
		}
		if maximum, ok := schema["maxLength"].(int); ok && utf8.RuneCountInString(text) > maximum {
			return fmt.Errorf("%s is too long", path)
		}
		if options, ok := schema["enum"].([]string); ok && len(options) > 0 {
			match := false
			for _, option := range options {
				if text == option {
					match = true
					break
				}
			}
			if !match {
				return fmt.Errorf("%s must be one of %s", path, strings.Join(options, ", "))
			}
		}
	case "integer":
		number, ok := value.(json.Number)
		if !ok {
			return fmt.Errorf("%s must be an integer", path)
		}
		if strings.ContainsAny(number.String(), ".eE") {
			return fmt.Errorf("%s must be an integer", path)
		}
		parsed, err := number.Int64()
		if err != nil {
			return fmt.Errorf("%s must be an integer", path)
		}
		if err := checkNumberBounds(path, schema, float64(parsed)); err != nil {
			return err
		}
	case "number":
		number, ok := value.(json.Number)
		if !ok {
			return fmt.Errorf("%s must be a number", path)
		}
		parsed, err := number.Float64()
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
			return fmt.Errorf("%s must be a number", path)
		}
		if err := checkNumberBounds(path, schema, parsed); err != nil {
			return err
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("%s must be a boolean", path)
		}
	}
	return nil
}

func checkNumberBounds(path string, schema map[string]any, value float64) error {
	if minimum, ok := schema["minimum"].(int); ok && value < float64(minimum) {
		return fmt.Errorf("%s must be >= %d", path, minimum)
	}
	if maximum, ok := schema["maximum"].(int); ok && value > float64(maximum) {
		return fmt.Errorf("%s must be <= %d", path, maximum)
	}
	return nil
}
