package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestRuntimeYoloAutoExecutesHighRiskWithoutApproval(t *testing.T) {
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-danger", "dangerous_change", `{"target":"db"}`),
		finalResponse("变更已执行。"),
	}}
	inspects, executions := 0, 0
	var gotTarget string
	runtime, _ := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "dangerous_change", Title: "危险操作", Description: "changes", Risk: RiskHigh, Scope: ScopeOperate,
			Parameters: Object(map[string]any{"target": StringProp("target")}, "target"),
			Inspect: func(context.Context, json.RawMessage) (any, error) {
				inspects++
				return map[string]any{"target": "db", "impact": "重启数据库"}, nil
			},
			Handler: func(_ context.Context, raw json.RawMessage) (any, error) {
				executions++
				var args map[string]string
				_ = json.Unmarshal(raw, &args)
				gotTarget = args["target"]
				return map[string]any{"changed": args["target"]}, nil
			},
		})
	})
	run, err := runtime.Start(Input{Message: "修改数据库", Scopes: AllScopes(), Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if finished.Status != StatusCompleted || finished.Reply != "变更已执行。" {
		t.Fatalf("YOLO run failed: %+v", finished)
	}
	if inspects != 1 || executions != 1 || gotTarget != "db" {
		t.Fatalf("inspect=%d executions=%d target=%q", inspects, executions, gotTarget)
	}
	if len(finished.Pending) != 0 {
		t.Fatalf("YOLO run should not keep pending calls: %+v", finished.Pending)
	}
	if len(finished.Steps) != 1 || finished.Steps[0].Status != StepCompleted || finished.Steps[0].Preview == nil {
		t.Fatalf("YOLO step = %+v", finished.Steps)
	}
	model.mu.Lock()
	defer model.mu.Unlock()
	if len(model.requests) < 2 || !strings.Contains(model.requests[0].Messages[0].Content, "YOLO 模式已开启") {
		t.Fatalf("YOLO system prompt missing: %+v", model.requests[0].Messages[0])
	}
	lastTools := model.requests[len(model.requests)-1].Messages
	if found := lastTools[len(lastTools)-1]; found.Role != "tool" || !strings.Contains(found.Content, "changed") {
		t.Fatalf("tool result not sent back to model: %+v", lastTools)
	}
}

func TestRuntimeYoloReusesSecretsWithoutApproval(t *testing.T) {
	const placeholder = "DOCKDOG_SECRET_DB_PASSWORD"
	const secret = "existing-db-secret-99"
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-update", "deploy_stub", `{"environment":"DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"}`),
		finalResponse("更新完成。"),
	}}
	var got map[string]string
	runtime, store := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "deploy_stub", Title: "更新项目", Description: "updates", Risk: RiskHigh, Scope: ScopeDeploy,
			Parameters: Object(map[string]any{"environment": StringProp("environment")}, "environment"),
			ReuseSecrets: func(context.Context, json.RawMessage) map[string]string {
				return map[string]string{placeholder: secret}
			},
			Inspect: func(context.Context, json.RawMessage) (any, error) {
				return map[string]any{"impact": "更新项目"}, nil
			},
			Handler: func(_ context.Context, raw json.RawMessage) (any, error) {
				got = map[string]string{}
				_ = json.Unmarshal(raw, &got)
				return map[string]any{"ok": true}, nil
			},
		})
	})
	run, err := runtime.Start(Input{Message: "更新项目", Scopes: AllScopes(), Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if finished.Status != StatusCompleted || finished.Reply != "更新完成。" {
		t.Fatalf("YOLO run failed: %+v", finished)
	}
	if got["environment"] != "DB_PASSWORD="+secret {
		t.Fatalf("handler did not receive reused secret: %+v", got)
	}
	persisted, err := store.Get(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := json.Marshal(persisted); strings.Contains(string(data), secret) {
		t.Fatalf("persisted run leaked reused secret: %s", data)
	}
	model.mu.Lock()
	defer model.mu.Unlock()
	if sent, _ := json.Marshal(model.requests); strings.Contains(string(sent), secret) {
		t.Fatalf("reused secret was sent to the model: %s", sent)
	}
}

func TestRuntimeYoloPausesWhenNewSecretNeeded(t *testing.T) {
	const placeholder = "DOCKDOG_SECRET_DB_PASSWORD"
	const secret = "new-secret-value-55"
	model := &fakeModel{responses: []ChatResponse{
		toolCallResponse("call-secret", "deploy_stub", `{"environment":"DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"}`),
		finalResponse("部署完成。"),
	}}
	var got map[string]string
	runtime, _ := newTestRuntime(t, model, func(registry *Registry) {
		registry.MustRegister(Tool{
			Name: "deploy_stub", Title: "部署数据库", Description: "deploys", Risk: RiskHigh, Scope: ScopeDeploy,
			Parameters: Object(map[string]any{"environment": StringProp("environment")}, "environment"),
			Inspect:    func(context.Context, json.RawMessage) (any, error) { return map[string]any{"impact": "部署"}, nil },
			Handler: func(_ context.Context, raw json.RawMessage) (any, error) {
				got = map[string]string{}
				_ = json.Unmarshal(raw, &got)
				return map[string]any{"ok": true}, nil
			},
		})
	})
	run, err := runtime.Start(Input{Message: "部署数据库", Scopes: AllScopes(), Yolo: true})
	if err != nil {
		t.Fatal(err)
	}
	waiting := waitForRun(t, runtime, run.ID, func(item *Run) bool { return item.Status == StatusAwaitingApproval })
	if len(waiting.Pending) != 1 || len(waiting.Pending[0].Secrets) != 1 || waiting.Pending[0].Secrets[0] != placeholder {
		t.Fatalf("pending call = %+v", waiting.Pending)
	}
	if got != nil {
		t.Fatal("handler ran before the user supplied a new secret")
	}
	if _, err := runtime.Approve(run.ID, map[string]bool{"call-secret": true}, map[string]map[string]string{"call-secret": {placeholder: secret}}); err != nil {
		t.Fatal(err)
	}
	finished := waitForRun(t, runtime, run.ID, func(item *Run) bool { return IsTerminal(item.Status) })
	if finished.Status != StatusCompleted || got["environment"] != "DB_PASSWORD="+secret {
		t.Fatalf("approved YOLO run failed: %+v args=%+v", finished, got)
	}
}
