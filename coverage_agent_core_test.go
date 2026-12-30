package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agentlib "dockdog/internal/agent"
)

const acvDockerSuccess = `#!/bin/sh
case "$1" in
  ps)
    if [ "$2" = "--filter" ]; then echo "abc123"; exit 0; fi
    printf '%s\n' '{"ID":"abc123","Names":"web","Image":"nginx:latest","State":"running","Status":"Up","Ports":"0.0.0.0:8080->80/tcp","Project":"demo"}'
    ;;
  images) printf '%s\n' '{"id":"img1","repository":"nginx","tag":"latest","size":"100MB"}' ;;
  volume) printf '%s\n' '{"name":"vol1","driver":"local","mountpoint":"/var/lib/docker/volumes/vol1"}' ;;
  network) printf '%s\n' '{"id":"net1","name":"bridge","driver":"bridge","scope":"local"}' ;;
  container)
    printf '%s\n' '[{"Id":"abc123","Name":"/web","Created":"now","RestartCount":0,"Config":{"Image":"nginx:latest","Env":["MODE=prod","DB_PASSWORD=secret"],"Labels":{}},"State":{"Status":"running"},"HostConfig":{"RestartPolicy":{"Name":"unless-stopped"}},"Mounts":[],"NetworkSettings":{"Networks":{}}}]'
    ;;
  image)
    printf '%s\n' '[{"Id":"sha256:local","RepoTags":["nginx:latest"],"RepoDigests":["nginx@sha256:newremote"],"Size":1,"Created":"now","Os":"linux","Architecture":"amd64"}]'
    ;;
  manifest)
    printf '%s\n' '[{"Descriptor":{"digest":"sha256:newremote","platform":{"os":"linux","architecture":"amd64"}},"schemaV2Manifest":{"config":{"digest":"sha256:other"}}}]'
    ;;
  compose)
    case " $* " in
      *" config --format json "*) printf '%s\n' '{"services":{"web":{}}}' ;;
      *" ps --all --format json "*) printf '%s\n' '[{"Service":"web","State":"running"}]' ;;
      *) echo ok ;;
    esac
    ;;
  *) echo ok ;;
esac
`

func acvDocker(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func acvToolByName(t *testing.T, name string) agentTool {
	t.Helper()
	for _, tool := range legacyAgentTools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %s not found", name)
	return agentTool{}
}

func acvNewTestRun() *agentRun {
	run := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(run.ID, run)
	return run
}

func acvCall(id, name, args string) llmToolCall {
	c := llmToolCall{ID: id}
	c.Function.Name = name
	c.Function.Arguments = args
	return c
}

func TestACVLegacyToolClosuresSuccess(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	acvDocker(t, acvDockerSuccess)
	if err := saveProject("demo", "services:\n  web:\n    image: nginx:latest", "FOO=bar\n# comment\nDB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD", "services: {}"); err != nil {
		t.Fatal(err)
	}
	session := &agentSession{ID: newSession(), Messages: []llmMessage{}}
	state := &agentTurnState{Session: session}
	ctx := context.Background()

	calls := []struct {
		name string
		args string
	}{
		{"list_containers", "{}"},
		{"list_images", "{}"},
		{"list_volumes", "{}"},
		{"list_networks", "{}"},
		{"list_ports", "{}"},
		{"inspect_container", `{"id":"abc123"}`},
		{"list_projects", "{}"},
		{"get_project", `{"name":"demo"}`},
		{"check_image_update", `{"image":"nginx:latest"}`},
		{"preflight_compose", `{"name":"other","yaml":"services: {}"}`},
		{"save_draft", `{"name":"other","yaml":"services: {}","environment":"DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"}`},
	}
	for _, call := range calls {
		tool := acvToolByName(t, call.name)
		if _, err := tool.Run(ctx, state, json.RawMessage(call.args)); err != nil {
			t.Errorf("%s failed: %v", call.name, err)
		}
	}
	projectAction := acvToolByName(t, "project_action")
	reasons, err := projectAction.Reasons(state, json.RawMessage(`{"name":"demo","action":"stop"}`))
	if err != nil || len(reasons) != 1 {
		t.Fatalf("project_action reasons = %v, %v", reasons, err)
	}
	if _, err := projectAction.Reasons(state, json.RawMessage(`{"name":"missing","action":"stop"}`)); err == nil {
		t.Fatal("missing project reasons accepted")
	}
	if _, err := projectAction.Run(ctx, state, json.RawMessage(`{"name":"demo","action":"stop"}`)); err != nil {
		t.Fatalf("project_action stop failed: %v", err)
	}
	// deploy_draft without a draft fails cleanly.
	if _, err := acvToolByName(t, "deploy_draft").Run(ctx, &agentTurnState{Session: &agentSession{}}, json.RawMessage("{}")); err == nil {
		t.Fatal("deploy_draft without draft accepted")
	}
	// deploy_draft with a valid draft and fake docker succeeds.
	state.Secrets = map[string]string{"DOCKDOG_SECRET_DB_PASSWORD": "s3cret"}
	out, err := acvToolByName(t, "deploy_draft").Run(ctx, state, json.RawMessage("{}"))
	if err != nil {
		t.Fatalf("deploy_draft failed: %v", err)
	}
	if result, ok := out.(map[string]any); !ok || result["status"] != "succeeded" {
		t.Fatalf("deploy_draft result = %#v", out)
	}
}

func TestACVLegacyToolClosuresErrors(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	acvDocker(t, "echo boom >&2; exit 1")
	session := &agentSession{ID: newSession(), Messages: []llmMessage{}}
	state := &agentTurnState{Session: session}
	ctx := context.Background()

	for _, call := range []struct{ name, args string }{
		{"list_containers", "{}"},
		{"list_images", "{}"},
		{"list_volumes", "{}"},
		{"list_networks", "{}"},
		{"list_ports", "{}"},
		{"inspect_container", `{"id":"abc123"}`},
		{"inspect_container", "not-json"},
		{"check_image_update", `{"image":"-bad"}`},
		{"check_image_update", `{"image":"nginx:latest"}`},
		{"check_image_update", "bad-json"},
		{"preflight_compose", "bad-json"},
		{"save_draft", "bad-json"},
		{"save_draft", `{"name":"other","yaml":"services: {}","environment":"DB_PASSWORD=\"DOCKDOG_SECRET_DB_PASSWORD\""}`},
		{"deploy_draft", "bad-json-not-used"},
	} {
		tool := acvToolByName(t, call.name)
		if call.name == "deploy_draft" {
			continue
		}
		if _, err := tool.Run(ctx, state, json.RawMessage(call.args)); err == nil {
			t.Errorf("%s %s expected error", call.name, call.args)
		}
	}
	projectAction := acvToolByName(t, "project_action")
	if _, err := projectAction.Run(ctx, state, json.RawMessage(`{"name":"demo","action":"start"}`)); err == nil {
		t.Fatal("project_action on missing project accepted")
	}
	if _, err := projectAction.Reasons(state, json.RawMessage(`{"name":"demo","action":"bad"}`)); err == nil {
		t.Fatal("invalid action reasons accepted")
	}
	// deploy_draft with draft but preflight failure (docker fails).
	state.Session.Draft = &aiDraft{Name: "other", YAML: "services: {}"}
	if _, err := acvToolByName(t, "deploy_draft").Run(ctx, state, json.RawMessage("{}")); err == nil {
		t.Fatal("deploy_draft with failing docker accepted")
	}
	// deploy_draft with missing secret.
	state.Secrets = nil
	state.Session.Draft = &aiDraft{Name: "other", YAML: "services: {}", Environment: "DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"}
	if _, err := acvToolByName(t, "deploy_draft").Run(ctx, state, json.RawMessage("{}")); err == nil {
		t.Fatal("deploy_draft missing secret accepted")
	}
}

func TestACVDecodeHelpersAndLabels(t *testing.T) {
	for input, want := range map[string]string{
		"start": "启动", "stop": "停止", "restart": "重启", "update": "更新", "rollback": "回滚", "other": "other",
	} {
		if got := agentActionLabel(input); got != want {
			t.Errorf("agentActionLabel(%q) = %q, want %q", input, got, want)
		}
	}
	var target struct {
		Name string `json:"name"`
	}
	if err := decodeAgentArgs(nil, &target); err != nil {
		t.Fatalf("empty args: %v", err)
	}
	if err := decodeAgentArgs(json.RawMessage(strings.Repeat("x", 600<<10)), &target); err == nil {
		t.Fatal("oversize args accepted")
	}
	if err := decodeAgentArgs(json.RawMessage("{bad"), &target); err == nil {
		t.Fatal("invalid args accepted")
	}
	if err := decodeAgentArgs(json.RawMessage(`{"unknown":1}`), &target); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, err := decodeProjectAction(json.RawMessage(`{"name":"Bad Name","action":"start"}`)); err == nil {
		t.Fatal("invalid project name accepted")
	}
	if _, err := decodeProjectAction(json.RawMessage(`{"name":"demo","action":"bogus"}`)); err == nil {
		t.Fatal("invalid action accepted")
	}
	if action, err := decodeProjectAction(json.RawMessage(`{"name":"demo","action":"start"}`)); err != nil || action.Action != "start" {
		t.Fatalf("decodeProjectAction valid: %+v, %v", action, err)
	}
	if _, err := decodeAgentDraft(json.RawMessage("{bad")); err == nil {
		t.Fatal("decodeAgentDraft bad json accepted")
	}
	if _, err := decodeAgentDraft(json.RawMessage(`{"name":"Bad","yaml":"services: {}"}`)); err == nil {
		t.Fatal("decodeAgentDraft bad name accepted")
	}
	if _, err := decodeAgentDraft(json.RawMessage(`{"name":"demo","yaml":"   "}`)); err == nil {
		t.Fatal("decodeAgentDraft empty yaml accepted")
	}
	if _, err := decodeAgentDraft(json.RawMessage(`{"name":"demo","yaml":"` + strings.Repeat("x", 65<<10) + `"}`)); err == nil {
		t.Fatal("decodeAgentDraft oversize accepted")
	}
	if draft, err := decodeAgentDraft(json.RawMessage(`{"name":"demo","yaml":"services: {}"}`)); err != nil || draft.Name != "demo" {
		t.Fatalf("decodeAgentDraft valid: %+v, %v", draft, err)
	}

	if got := truncateAgentText("abcdef", 3); got != "abc…" {
		t.Fatalf("truncateAgentText = %q", got)
	}
	if got := truncateAgentText("abc", 5); got != "abc" {
		t.Fatalf("truncateAgentText short = %q", got)
	}
	if got := rawAgentJSON("  "); string(got) != `"  "` {
		t.Fatalf("rawAgentJSON blank = %s", got)
	}
	if got := rawAgentJSON("not-json"); string(got) != `"not-json"` {
		t.Fatalf("rawAgentJSON invalid = %s", got)
	}
	if got := rawAgentJSON(`{"a":1}`); string(got) != `{"a":1}` {
		t.Fatalf("rawAgentJSON valid = %s", got)
	}
	if ptr := boolPtr(true); ptr == nil || !*ptr {
		t.Fatal("boolPtr failed")
	}
	if err := agentFriendlyError(errors.New("工具调用失败")); !strings.Contains(err.Error(), "超时") {
		t.Fatalf("agentFriendlyError tool = %v", err)
	}
	if err := agentFriendlyError(errors.New("context deadline exceeded")); !strings.Contains(err.Error(), "超时") {
		t.Fatalf("agentFriendlyError deadline = %v", err)
	}
	if err := agentFriendlyError(errors.New("plain")); err.Error() != "plain" {
		t.Fatalf("agentFriendlyError plain = %v", err)
	}

	base := agentField{Key: "port", Label: "端口", How: "填写端口", Why: "访问应用", Type: "port"}
	invalidFields := [][]agentField{
		nil,
		make([]agentField, 0),
		make([]agentField, 9),
		{{Key: "BAD", Label: "x", How: "x", Why: "x", Type: "text"}},
		{base, base},
		{{Key: "a", Label: "", How: "x", Why: "x", Type: "text"}},
		{{Key: "a", Label: "x", How: "", Why: "x", Type: "text"}},
		{{Key: "a", Label: "x", How: "x", Why: "", Type: "text"}},
		{{Key: "a", Label: strings.Repeat("长", 101), How: "x", Why: "x", Type: "text"}},
		{{Key: "a", Label: "x", How: strings.Repeat("x", 301), Why: "x", Type: "text"}},
		{{Key: "a", Label: "x", How: "x", Why: strings.Repeat("x", 301), Type: "text"}},
		{{Key: "a", Label: "x", How: "x", Why: "x", Type: "text", Placeholder: strings.Repeat("x", 101)}},
		{{Key: "a", Label: "x", How: "x", Why: "x", Type: "bogus"}},
		{{Key: "a", Label: "x", How: "x", Why: "x", Type: "select", Options: []string{"one"}}},
		{{Key: "a", Label: "x", How: "x", Why: "x", Type: "select", Options: []string{"one", ""}}},
		{{Key: "a", Label: "x", How: "x", Why: "x", Type: "select", Options: []string{"one", strings.Repeat("x", 101)}}},
		{{Key: "a", Label: "管理员密码", How: "x", Why: "x", Type: "text"}},
		{{Key: "a", Label: "API Token", How: "x", Why: "x", Type: "text"}},
		{{Key: "a", Label: "my secret", How: "x", Why: "x", Type: "text"}},
		{{Key: "a", Label: "密钥", How: "x", Why: "x", Type: "text"}},
	}
	for i, fields := range invalidFields {
		if err := validateAgentFields(fields); err == nil {
			t.Errorf("invalid field set %d accepted", i)
		}
	}
	if err := validateAgentFields([]agentField{base, {Key: "name", Label: "名称", How: "x", Why: "y", Type: "text"}}); err != nil {
		t.Fatalf("valid fields rejected: %v", err)
	}
	if err := validateAgentFields([]agentField{{Key: "opt", Label: "选项", How: "x", Why: "y", Type: "select", Options: []string{"a", "b"}}}); err != nil {
		t.Fatalf("valid select rejected: %v", err)
	}
}

func TestACVDeployApprovalReasonsBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	acvDocker(t, acvDockerSuccess)
	if _, err := deployApprovalReasons(nil); err == nil {
		t.Fatal("nil draft accepted")
	}
	if _, err := deployApprovalReasons(&aiDraft{Name: "Bad", YAML: "services: {}"}); err == nil {
		t.Fatal("bad draft accepted")
	}
	if err := saveProject("demo", "services:\n  web:\n    image: nginx:latest"); err != nil {
		t.Fatal(err)
	}
	reasons, err := deployApprovalReasons(&aiDraft{Name: "demo", YAML: "services: {}", Environment: "PASSWORD=DOCKDOG_SECRET_PW"})
	if err != nil || len(reasons) < 3 {
		t.Fatalf("deployApprovalReasons = %v, %v", reasons, err)
	}
	// Port conflict branch.
	if err := putAppState("port-manager", `{"start":1,"end":65535,"notes":{},"reservations":{"tcp:8080":"someone"}}`); err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(acvDockerSuccess, `"services":{"web":{}}`, `"services":{"web":{"ports":[{"published":"8080","protocol":"tcp"}]}}`, 1)
	acvDocker(t, script)
	if _, err := deployApprovalReasons(&aiDraft{Name: "demo", YAML: "services: {}"}); err == nil || !strings.Contains(err.Error(), "端口") {
		t.Fatalf("port conflict reasons error = %v", err)
	}
	// Bind mount branch.
	script = strings.Replace(acvDockerSuccess, `"services":{"web":{}}`, `"services":{"web":{"volumes":[{"type":"bind","source":"/data/web"}]}}`, 1)
	acvDocker(t, script)
	reasons, err = deployApprovalReasons(&aiDraft{Name: "other", YAML: "services: {}"})
	if err != nil {
		t.Fatalf("bind mount reasons: %v", err)
	}
	found := false
	for _, reason := range reasons {
		if strings.Contains(reason, "/data/web") {
			found = true
		}
	}
	if !found {
		t.Fatalf("bind mount reason missing: %v", reasons)
	}
}

func TestACVWaitForJobAndToolResult(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if got := waitForJob(context.Background(), "missing-job"); got["status"] != "unknown" {
		t.Fatalf("unknown job = %v", got)
	}
	item, err := newJob("compose-deploy", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateJob(item.ID, "succeeded", "done", nil); err != nil {
		t.Fatal(err)
	}
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	longLogs := strings.Repeat("x", 5000)
	if _, err := db.Exec("UPDATE jobs SET logs=?, error=? WHERE id=?", longLogs, "some error", item.ID); err != nil {
		t.Fatal(err)
	}
	got := waitForJob(context.Background(), item.ID)
	if got["status"] != "succeeded" || got["error"] != "some error" || !strings.HasPrefix(got["logs"].(string), "…") {
		t.Fatalf("succeeded job = %v", got)
	}
	item2, err := newJob("compose-deploy", "demo")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got = waitForJob(ctx, item2.ID)
	if got["note"] == nil || !strings.Contains(got["note"].(string), "仍在后台运行") {
		t.Fatalf("cancelled wait = %v", got)
	}

	run := &agentRun{ID: newSession(), SessionID: newSession()}
	_, channel, unsubscribe := run.subscribe()
	run.emit(agentEvent{Type: "approval", Approval: &agentApproval{ID: "a1"}})
	select {
	case <-channel:
	default:
		t.Fatal("subscriber not notified")
	}
	run.emit(agentEvent{Type: "done", Status: "done"})
	// Channel is already full from the done event; next emit exercises the non-blocking branch.
	run.emit(agentEvent{Type: "text_delta", Text: "x"})
	unsubscribe()
	unsubscribe()
	status, events, pending := run.snapshot()
	if status != "done" || len(events) == 0 || pending != nil {
		t.Fatalf("snapshot = %s %d %v", status, len(events), pending)
	}
	run.mu.Lock()
	run.decision = make(chan struct{})
	run.mu.Unlock()
	if !run.decide(true, map[string]string{"DOCKDOG_SECRET_X": "v"}) {
		t.Fatal("decide failed")
	}
	if run.decide(false, nil) {
		t.Fatal("second decide succeeded")
	}
	secrets := run.takeSecrets()
	if secrets["DOCKDOG_SECRET_X"] != "v" {
		t.Fatalf("takeSecrets = %v", secrets)
	}
	if got := run.takeSecrets(); got != nil {
		t.Fatalf("second takeSecrets = %v", got)
	}
	run.finish("done")
	run.fail(errors.New("boom"), false)
	run.fail(errors.New("boom"), true)
	status, events, _ = run.snapshot()
	if status != "cancelled" || len(events) == 0 {
		t.Fatalf("after fail = %s %v", status, events)
	}
	cancelRun := &agentRun{ID: newSession(), SessionID: newSession()}
	cancelCalled := false
	cancelRun.cancelFunc = func() { cancelCalled = true }
	cancelRun.mu.Lock()
	cancelRun.decision = make(chan struct{})
	cancelRun.mu.Unlock()
	cancelRun.cancelRun()
	if !cancelCalled {
		t.Fatal("cancelRun did not invoke cancelFunc")
	}
	// persist failure branch.
	t.Setenv("DOCKDOG_DATA_DIR", filepath.Join(t.TempDir(), "file"))
	if err := os.WriteFile(dataDir(), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	run.persist(&agentSession{ID: newSession()})

	// toolResult branches.
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	resRun := &agentRun{ID: newSession(), SessionID: newSession()}
	call := llmToolCall{ID: "c1"}
	call.Function.Name = "demo"
	content := resRun.toolResult(call, false, nil, errors.New("failed"))
	if !strings.Contains(content, "失败") && !strings.Contains(content, "failed") {
		t.Fatalf("error toolResult = %s", content)
	}
	content = resRun.toolResult(call, true, map[string]any{"ok": 1}, nil)
	if !strings.Contains(content, "output") {
		t.Fatalf("success toolResult = %s", content)
	}
	content = resRun.toolResult(call, true, func() {}, nil)
	if !strings.Contains(content, "无法序列化") {
		t.Fatalf("marshal error toolResult = %s", content)
	}
	content = resRun.toolResult(call, true, strings.Repeat("x", agentToolResultLimit+100), nil)
	if !strings.Contains(content, "truncated") {
		t.Fatalf("truncated toolResult = %s", content[:min(200, len(content))])
	}
}

func TestACVSessionSaveLoadViewAndList(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	id := newSession()
	session := &agentSession{ID: id, Messages: []llmMessage{{Role: "user", Content: `{"message":"hello"}`}}}
	if err := session.save(); err != nil {
		t.Fatal(err)
	}
	if session.Preview != "hello" {
		t.Fatalf("preview = %q", session.Preview)
	}
	legacy := &agentSession{ID: newSession(), Messages: []llmMessage{{Role: "user", Content: `{"message":"` + strings.Repeat("长", 120) + `"}`}}}
	if err := legacy.save(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(legacy.Preview, "…") {
		t.Fatalf("long preview not truncated: %q", legacy.Preview)
	}
	// save error: sessions dir blocked by file.
	blockedDir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", blockedDir)
	if err := os.WriteFile(agentSessionDir(), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := (&agentSession{ID: newSession()}).save(); err == nil {
		t.Fatal("save with blocked dir succeeded")
	}
	// save error: target path is a directory (writeFileAtomic rename fails).
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := os.MkdirAll(agentSessionPath(id), 0700); err != nil {
		t.Fatal(err)
	}
	if err := (&agentSession{ID: id}).save(); err == nil {
		t.Fatal("save over directory succeeded")
	}

	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if _, err := loadAgentSession("bad"); err == nil {
		t.Fatal("invalid session id accepted")
	}
	if _, err := loadAgentSession(newSession()); err == nil {
		t.Fatal("missing session loaded")
	}
	badID := newSession()
	if err := os.MkdirAll(agentSessionDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(agentSessionPath(badID), []byte("{bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAgentSession(badID); err == nil {
		t.Fatal("corrupt session loaded")
	}
	mismatchID := newSession()
	otherID := newSession()
	data, _ := json.Marshal(agentSession{ID: otherID})
	if err := os.WriteFile(agentSessionPath(mismatchID), data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAgentSession(mismatchID); err == nil {
		t.Fatal("mismatched session loaded")
	}

	// view covers all branches.
	okTrue := true
	okFalse := false
	viewSession := &agentSession{ID: newSession(), Messages: []llmMessage{
		{Role: "user", Content: "plain"},
		{Role: "user", Content: `{"message":"hi"}`},
		{Role: "user", Content: `{"message":"","answers":{"a":"b"}}`},
		{Role: "user", Content: ""},
		{Role: "assistant", Content: "reply", ToolCalls: []llmToolCall{
			acvCall("c1", "list_ports", "{}"),
			acvCall("c2", "list_images", "bad"),
			acvCall("c3", "list_volumes", "{}"),
		}},
		{Role: "tool", ToolCallID: "c1", Content: `{"ok":true}`},
		{Role: "tool", ToolCallID: "c2", Content: `{"ok":false}`},
		{Role: "tool", ToolCallID: "c3", Content: "not-json"},
		{Role: "assistant", Content: "", ToolCalls: []llmToolCall{acvCall("c4", "list_networks", "")}},
		{Role: "assistant", Content: ""},
	}}
	view := viewSession.view()
	if len(view.Turns) == 0 || view.Fields == nil {
		t.Fatalf("view = %+v", view)
	}
	var sawOKTrue, sawOKFalse, sawPending bool
	for _, turn := range view.Turns {
		for _, trace := range turn.Trace {
			if trace.OK != nil && *trace.OK {
				sawOKTrue = true
			}
			if trace.OK != nil && !*trace.OK && trace.ID == "c2" {
				sawOKFalse = true
			}
			if trace.Pending {
				sawPending = true
			}
		}
	}
	if !sawOKTrue || !sawOKFalse || !sawPending {
		t.Fatalf("view trace branches: okTrue=%v okFalse=%v pending=%v turns=%+v", sawOKTrue, sawOKFalse, sawPending, view.Turns)
	}
	_ = okTrue
	_ = okFalse

	// listAgentSessions branches.
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	items, err := listAgentSessions()
	if err != nil || len(items) != 0 {
		t.Fatalf("empty list = %v, %v", items, err)
	}
	if err := os.MkdirAll(agentSessionDir(), 0700); err != nil {
		t.Fatal(err)
	}
	valid1 := &agentSession{ID: newSession(), UpdatedAt: time.Now().UTC().Add(-time.Hour), Preview: "old"}
	valid2 := &agentSession{ID: newSession(), UpdatedAt: time.Now().UTC(), Preview: "new"}
	_ = valid1.save()
	_ = valid2.save()
	if err := os.WriteFile(agentSessionPath(newSession()), []byte("{bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentSessionDir(), "not-id.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentSessionDir(), "notes.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(agentSessionDir(), strings.Repeat("a", 48)+".json"), 0700); err != nil {
		t.Fatal(err)
	}
	items, err = listAgentSessions()
	if err != nil || len(items) != 2 || items[0].ID != valid2.ID {
		t.Fatalf("list sessions = %v, %v", items, err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := os.WriteFile(agentSessionDir(), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := listAgentSessions(); err == nil {
		t.Fatal("list sessions with blocked dir succeeded")
	}

	// repairSession skips already answered calls.
	repair := &agentSession{ID: newSession(), Messages: []llmMessage{
		{Role: "assistant", ToolCalls: []llmToolCall{acvCall("c1", "x", "")}},
		{Role: "tool", ToolCallID: "c1", Content: "{}"},
		{Role: "user", Content: "hi"},
	}}
	repair.Pending = &agentApproval{ID: "a"}
	repairSession(repair)
	if len(repair.Messages) != 3 || repair.Pending != nil {
		t.Fatalf("repair with answered call = %+v", repair.Messages)
	}
}

func TestACVInvokeAndExecute(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	acvDocker(t, acvDockerSuccess)
	if err := saveProject("demo", "services:\n  web:\n    image: nginx:latest"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	state := &agentTurnState{Session: &agentSession{ID: newSession(), Messages: []llmMessage{}}}
	run := &agentRun{ID: newSession(), SessionID: state.Session.ID}
	agentRuns.Store(run.ID, run)
	call := func(name, args string) llmToolCall {
		c := llmToolCall{ID: newSession()}
		c.Function.Name = name
		c.Function.Arguments = args
		return c
	}
	// skipped
	content, end := run.invoke(ctx, state, call("list_ports", "{}"), true)
	if !end || !strings.Contains(content, "未执行") {
		t.Fatalf("skipped invoke = %s, %v", content, end)
	}
	// unknown tool
	content, end = run.invoke(ctx, state, call("no_such_tool", "{}"), false)
	if end || !strings.Contains(content, "未知工具") {
		t.Fatalf("unknown invoke = %s, %v", content, end)
	}
	// ask_user invalid args / invalid fields
	content, end = run.invoke(ctx, state, call("ask_user", "bad"), false)
	if !end || !strings.Contains(content, "无效") {
		t.Fatalf("bad ask_user = %s, %v", content, end)
	}
	content, end = run.invoke(ctx, state, call("ask_user", `{"fields":[]}`), false)
	if !end || !strings.Contains(content, "表单不能为空") {
		t.Fatalf("empty ask_user = %s, %v", content, end)
	}
	// ask_user valid
	validFields := `{"fields":[{"key":"port","label":"端口","how":"填端口","why":"访问","type":"port","required":true}]}`
	content, end = run.invoke(ctx, state, call("ask_user", validFields), false)
	if !end || !strings.Contains(content, "awaiting_user_input") || state.Session.Fields == nil {
		t.Fatalf("valid ask_user = %s, %v", content, end)
	}
	// gated reasons error
	content, end = run.invoke(ctx, state, call("project_action", `{"name":"missing","action":"stop"}`), false)
	if end || !strings.Contains(content, "项目不存在") {
		t.Fatalf("gated reasons error = %s, %v", content, end)
	}
	// save_draft emits draft event
	run.emit(agentEvent{Type: "status"})
	content, end = run.invoke(ctx, state, call("save_draft", `{"name":"app","yaml":"services: {}"}`), false)
	if end || !strings.Contains(content, "secretMarkers") {
		t.Fatalf("save_draft invoke = %s, %v", content, end)
	}
	// gated rejected
	gatedRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(gatedRun.ID, gatedRun)
	gatedState := &agentTurnState{Session: &agentSession{ID: newSession(), Messages: []llmMessage{}}}
	done := make(chan string, 1)
	go func() {
		out, _ := gatedRun.invoke(ctx, gatedState, call("project_action", `{"name":"demo","action":"stop"}`), false)
		done <- out
	}()
	acvWaitPending(t, gatedRun)
	gatedRun.decide(false, nil)
	if out := <-done; !strings.Contains(out, "拒绝") {
		t.Fatalf("gated rejected = %s", out)
	}
	// gated approved
	gatedRun2 := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(gatedRun2.ID, gatedRun2)
	gatedState2 := &agentTurnState{Session: &agentSession{ID: newSession(), Messages: []llmMessage{}}}
	done2 := make(chan string, 1)
	go func() {
		out, _ := gatedRun2.invoke(ctx, gatedState2, call("project_action", `{"name":"demo","action":"stop"}`), false)
		done2 <- out
	}()
	acvWaitPending(t, gatedRun2)
	gatedRun2.decide(true, map[string]string{"DOCKDOG_SECRET_X": "value"})
	if out := <-done2; !strings.Contains(out, `"ok":true`) {
		t.Fatalf("gated approved = %s", out)
	}
	// gated ctx canceled
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	canceledRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(canceledRun.ID, canceledRun)
	canceledState := &agentTurnState{Session: &agentSession{ID: newSession(), Messages: []llmMessage{}}}
	out, end := canceledRun.invoke(cancelCtx, canceledState, call("project_action", `{"name":"demo","action":"stop"}`), false)
	if !end || !strings.Contains(out, "已取消") {
		t.Fatalf("gated canceled = %s, %v", out, end)
	}

	// execute: model error and cancelled.
	server := newFakeModel(t, sseResponse(sseText("ok")))
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	execRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	execSession := &agentSession{ID: execRun.SessionID, Messages: []llmMessage{}}
	execRun.execute(ctx, execSession)
	status, _, _ := execRun.snapshot()
	if status != "done" {
		t.Fatalf("execute done status = %s", status)
	}
	// execute with cancelled context.
	canceledRun2 := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	canceledSession := &agentSession{ID: canceledRun2.SessionID, Messages: []llmMessage{}}
	canceledRun2.execute(cancelCtx, canceledSession)
	status, events, _ := canceledRun2.snapshot()
	if status != "cancelled" {
		t.Fatalf("execute canceled status = %s events=%v", status, events)
	}
	// execute max steps: infinite tool-call responses.
	infinite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sseResponse(sseToolCall("no_such_tool", "{}"))))
	}))
	defer infinite.Close()
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: infinite.URL}); err != nil {
		t.Fatal(err)
	}
	loopRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	loopSession := &agentSession{ID: loopRun.SessionID, Messages: []llmMessage{}}
	loopRun.execute(ctx, loopSession)
	status, events, _ = loopRun.snapshot()
	if status != "failed" || len(events) == 0 {
		t.Fatalf("max steps status = %s events=%d", status, len(events))
	}
	// execute with ask_user first tool and second call skipped.
	fieldsJSON := `{"fields":[{"key":"port","label":"端口","how":"填端口","why":"访问","type":"port","required":true}]}`
	server2 := newFakeModel(t, sseResponse(sseToolCall("ask_user", fieldsJSON)))
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: server2.URL}); err != nil {
		t.Fatal(err)
	}
	multiRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	multiSession := &agentSession{ID: multiRun.SessionID, Messages: []llmMessage{}}
	first := call("ask_user", fieldsJSON)
	second := call("list_ports", "{}")
	multiRun.processCalls(ctx, &agentTurnState{Session: multiSession}, []llmToolCall{first, second})
	if len(multiSession.Messages) != 2 {
		t.Fatalf("processCalls messages = %d", len(multiSession.Messages))
	}
	_ = multiRun
}

func acvWaitPending(t *testing.T, run *agentRun) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		run.mu.Lock()
		pending := run.pending
		run.mu.Unlock()
		if pending != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("run did not reach pending approval")
}

func TestACVLegacyAPIHandlers(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	token := createSession()
	defer revokeSession(token)
	request := func(method, path, body string, auth bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth {
			req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		}
		rec := httptest.NewRecorder()
		api(rec, req)
		return rec
	}
	if rec := request(http.MethodGet, "/api/other", "", true); rec.Code == 0 {
		t.Fatal("unexpected")
	}
	// direct false path
	if handleLegacyAgentAPI(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/other", nil), "/other") {
		t.Fatal("unrelated path handled")
	}
	// unauthenticated
	rec := httptest.NewRecorder()
	handleLegacyAgentAPI(rec, httptest.NewRequest(http.MethodGet, "/api/ai/sessions", nil), "/ai/sessions")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth = %d", rec.Code)
	}
	// method not allowed default
	if rec := request(http.MethodDelete, "/api/ai/chat", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("bad method = %d", rec.Code)
	}
	// list sessions error branch
	blocked := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", blocked)
	if err := os.WriteFile(agentSessionDir(), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if rec := request(http.MethodGet, "/api/ai/sessions", "", true); rec.Code != http.StatusInternalServerError {
		t.Fatalf("list sessions blocked = %d %s", rec.Code, rec.Body.String())
	}
	// get session not found
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if rec := request(http.MethodGet, "/api/ai/sessions/"+newSession(), "", true); rec.Code != http.StatusNotFound {
		t.Fatalf("missing session = %d", rec.Code)
	}
	// create valid session and active run.
	session := &agentSession{ID: newSession(), Messages: []llmMessage{{Role: "user", Content: `{"message":"hi"}`}}}
	if err := session.save(); err != nil {
		t.Fatal(err)
	}
	run := &agentRun{ID: newSession(), SessionID: session.ID, status: "running"}
	agentRuns.Store(run.ID, run)
	agentSessionRunIDs.Store(session.ID, run.ID)
	t.Cleanup(func() { agentRuns.Delete(run.ID); agentSessionRunIDs.Delete(session.ID) })
	rec = request(http.MethodGet, "/api/ai/sessions/"+session.ID, "", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), run.ID) {
		t.Fatalf("session with active run = %d %s", rec.Code, rec.Body.String())
	}
	// delete conflict when active.
	if rec := request(http.MethodDelete, "/api/ai/sessions/"+session.ID, "", true); rec.Code != http.StatusConflict {
		t.Fatalf("delete active session = %d", rec.Code)
	}
	// mark run terminal -> activeAgentRun nil branch.
	run.mu.Lock()
	run.status = "done"
	run.mu.Unlock()
	if activeAgentRun(session.ID) != nil {
		t.Fatal("terminal run still active")
	}
	// session missing run mapping cleanup branch.
	agentRuns.Delete(run.ID)
	if activeAgentRun(session.ID) != nil {
		t.Fatal("orphan mapping returned run")
	}
	if activeAgentRun("unknown") != nil {
		t.Fatal("unknown session returned run")
	}
	// delete success.
	if rec := request(http.MethodDelete, "/api/ai/sessions/"+session.ID, "", true); rec.Code != http.StatusOK {
		t.Fatalf("delete session = %d %s", rec.Code, rec.Body.String())
	}
	// delete missing.
	if rec := request(http.MethodDelete, "/api/ai/sessions/"+session.ID, "", true); rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing = %d", rec.Code)
	}
	// delete remove failure.
	session2 := &agentSession{ID: newSession(), Messages: []llmMessage{}}
	if err := session2.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(agentSessionDir(), 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(agentSessionDir(), 0700) })
	rec = request(http.MethodDelete, "/api/ai/sessions/"+session2.ID, "", true)
	_ = os.Chmod(agentSessionDir(), 0700)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete remove failure = %d %s", rec.Code, rec.Body.String())
	}

	// run info/cancel/approve/events endpoints.
	if rec := request(http.MethodGet, "/api/ai/runs/"+newSession(), "", true); rec.Code != http.StatusNotFound {
		t.Fatalf("info missing = %d", rec.Code)
	}
	infoRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(infoRun.ID, infoRun)
	t.Cleanup(func() { agentRuns.Delete(infoRun.ID) })
	if rec := request(http.MethodGet, "/api/ai/runs/"+infoRun.ID, "", true); rec.Code != http.StatusOK {
		t.Fatalf("info = %d", rec.Code)
	}
	if rec := request(http.MethodPost, "/api/ai/runs/"+newSession()+"/cancel", "", true); rec.Code != http.StatusNotFound {
		t.Fatalf("cancel missing = %d", rec.Code)
	}
	// cancel ended run conflict
	endedRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "done"}
	agentRuns.Store(endedRun.ID, endedRun)
	t.Cleanup(func() { agentRuns.Delete(endedRun.ID) })
	if rec := request(http.MethodPost, "/api/ai/runs/"+endedRun.ID+"/cancel", "", true); rec.Code != http.StatusConflict {
		t.Fatalf("cancel ended = %d", rec.Code)
	}
	// cancel active run
	activeCancel := &agentRun{ID: newSession(), SessionID: newSession(), status: "awaiting_approval", pending: &agentApproval{ID: "a"}}
	activeCancel.decision = make(chan struct{})
	agentRuns.Store(activeCancel.ID, activeCancel)
	t.Cleanup(func() { agentRuns.Delete(activeCancel.ID) })
	if rec := request(http.MethodPost, "/api/ai/runs/"+activeCancel.ID+"/cancel", "", true); rec.Code != http.StatusAccepted {
		t.Fatalf("cancel active = %d %s", rec.Code, rec.Body.String())
	}

	// approve handler branches.
	approveCall := func(runID, body string) *httptest.ResponseRecorder {
		return request(http.MethodPost, "/api/ai/runs/"+runID+"/approve", body, true)
	}
	if rec := approveCall(newSession(), `{"approved":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("approve missing = %d", rec.Code)
	}
	approveRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(approveRun.ID, approveRun)
	t.Cleanup(func() { agentRuns.Delete(approveRun.ID) })
	if rec := approveCall(approveRun.ID, "bad"); rec.Code != http.StatusBadRequest {
		t.Fatalf("approve bad body = %d", rec.Code)
	}
	if rec := approveCall(approveRun.ID, `{"approved":true}`); rec.Code != http.StatusConflict {
		t.Fatalf("approve not awaiting = %d", rec.Code)
	}
	approveRun.mu.Lock()
	approveRun.status = "awaiting_approval"
	approveRun.pending = nil
	approveRun.mu.Unlock()
	if rec := approveCall(approveRun.ID, `{"approved":true}`); rec.Code != http.StatusConflict {
		t.Fatalf("approve no pending = %d", rec.Code)
	}

	// deploy_draft approval session/draft validation.
	deployRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "awaiting_approval", pending: &agentApproval{ID: "a", Tool: "deploy_draft"}}
	agentRuns.Store(deployRun.ID, deployRun)
	t.Cleanup(func() { agentRuns.Delete(deployRun.ID) })
	if rec := approveCall(deployRun.ID, `{"approved":true}`); rec.Code != http.StatusNotFound {
		t.Fatalf("approve deploy missing session = %d", rec.Code)
	}
	deploySession := &agentSession{ID: deployRun.SessionID, Messages: []llmMessage{}}
	if err := deploySession.save(); err != nil {
		t.Fatal(err)
	}
	if rec := approveCall(deployRun.ID, `{"approved":true}`); rec.Code != http.StatusConflict {
		t.Fatalf("approve deploy no draft = %d", rec.Code)
	}
	deploySession.Draft = &aiDraft{Name: "app", YAML: "services: {}: DOCKDOG_SECRET_X"}
	if err := deploySession.save(); err != nil {
		t.Fatal(err)
	}
	if rec := approveCall(deployRun.ID, `{"approved":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("approve deploy bad marker = %d", rec.Code)
	}
	deploySession.Draft = &aiDraft{Name: "app", YAML: "services: {}", Environment: "PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"}
	if err := deploySession.save(); err != nil {
		t.Fatal(err)
	}
	if rec := approveCall(deployRun.ID, `{"approved":true,"secrets":{}}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("approve deploy missing secret = %d", rec.Code)
	}
	tooLong := strings.Repeat("x", 2049)
	rec = approveCall(deployRun.ID, fmt.Sprintf(`{"approved":true,"secrets":{"DOCKDOG_SECRET_DB_PASSWORD":%q}}`, tooLong))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("approve deploy long secret = %d", rec.Code)
	}
	// decide false branch (no decision channel)
	if rec := approveCall(deployRun.ID, `{"approved":true,"secrets":{"DOCKDOG_SECRET_DB_PASSWORD":"v"}}`); rec.Code != http.StatusConflict {
		t.Fatalf("approve deploy undecidable = %d", rec.Code)
	}
	deployRun.mu.Lock()
	deployRun.status = "awaiting_approval"
	deployRun.pending = &agentApproval{ID: "a", Tool: "deploy_draft"}
	deployRun.decision = make(chan struct{})
	deployRun.decided = false
	deployRun.mu.Unlock()
	if rec := approveCall(deployRun.ID, `{"approved":true,"secrets":{"DOCKDOG_SECRET_DB_PASSWORD":"v"}}`); rec.Code != http.StatusAccepted {
		t.Fatalf("approve deploy success = %d %s", rec.Code, rec.Body.String())
	}
	// reject branch
	rejectRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "awaiting_approval", pending: &agentApproval{ID: "a", Tool: "project_action", Summary: []string{"x"}}}
	rejectRun.decision = make(chan struct{})
	agentRuns.Store(rejectRun.ID, rejectRun)
	t.Cleanup(func() { agentRuns.Delete(rejectRun.ID) })
	if rec := approveCall(rejectRun.ID, `{"approved":false}`); rec.Code != http.StatusAccepted {
		t.Fatalf("reject = %d %s", rec.Code, rec.Body.String())
	}

	// events handler branches.
	if rec := request(http.MethodGet, "/api/ai/runs/"+newSession()+"/events", "", true); rec.Code != http.StatusNotFound {
		t.Fatalf("events missing = %d", rec.Code)
	}
	// no flusher
	noFlushRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(noFlushRun.ID, noFlushRun)
	t.Cleanup(func() { agentRuns.Delete(noFlushRun.ID) })
	noFlush := &acvNoFlush{header: http.Header{}}
	req := httptest.NewRequest(http.MethodGet, "/api/ai/runs/"+noFlushRun.ID+"/events", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	if !handleLegacyAgentAPI(noFlush, req, "/ai/runs/"+noFlushRun.ID+"/events") {
		t.Fatal("events path not handled")
	}
	if noFlush.code != http.StatusInternalServerError {
		t.Fatalf("no flusher status = %d", noFlush.code)
	}
	// successful replay with done event
	doneRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "done"}
	doneRun.events = []agentEvent{{Type: "status", Text: "x"}, {Type: "done", Status: "done"}}
	agentRuns.Store(doneRun.ID, doneRun)
	t.Cleanup(func() { agentRuns.Delete(doneRun.ID) })
	rec = request(http.MethodGet, "/api/ai/runs/"+doneRun.ID+"/events", "", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "event: agent") {
		t.Fatalf("events replay = %d %s", rec.Code, rec.Body.String())
	}
	// write failure
	failRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "done"}
	failRun.events = []agentEvent{{Type: "status"}}
	agentRuns.Store(failRun.ID, failRun)
	t.Cleanup(func() { agentRuns.Delete(failRun.ID) })
	failWriter := &acvFailWriter{header: http.Header{}}
	req = httptest.NewRequest(http.MethodGet, "/api/ai/runs/"+failRun.ID+"/events", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	handleLegacyAgentAPI(failWriter, req, "/ai/runs/"+failRun.ID+"/events")
	// canceled request context while waiting
	waitRun := &agentRun{ID: newSession(), SessionID: newSession(), status: "running"}
	agentRuns.Store(waitRun.ID, waitRun)
	t.Cleanup(func() { agentRuns.Delete(waitRun.ID) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req = httptest.NewRequest(http.MethodGet, "/api/ai/runs/"+waitRun.ID+"/events", nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	handleLegacyAgentAPI(httptest.NewRecorder(), req, "/ai/runs/"+waitRun.ID+"/events")
}

type acvNoFlush struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (w *acvNoFlush) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}
func (w *acvNoFlush) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *acvNoFlush) WriteHeader(status int)      { w.code = status }

type acvFailWriter struct {
	header http.Header
	code   int
}

func (w *acvFailWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}
func (w *acvFailWriter) Write(p []byte) (int, error) { return 0, errors.New("write failed") }
func (w *acvFailWriter) WriteHeader(status int)      { w.code = status }
func (w *acvFailWriter) Flush()                      {}

func TestACVChatHandlerBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	token := createSession()
	defer revokeSession(token)
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/ai/chat", strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		rec := httptest.NewRecorder()
		api(rec, req)
		return rec
	}
	for _, body := range []string{
		"bad",
		`{"message":"` + strings.Repeat("长", 4001) + `"}`,
		`{"message":"hi","answers":{"a":"1","b":"2","c":"3","d":"4","e":"5","f":"6","g":"7","h":"8","i":"9"}}`,
		`{"message":"hi","answers":{"a":"` + strings.Repeat("x", 2049) + `"}}`,
		`{"sessionId":"bad","message":"hi"}`,
	} {
		if code := post(body).Code; code != http.StatusBadRequest {
			t.Fatalf("bad chat body status = %d body=%.80s", code, body)
		}
	}
	// fake model for successful chat runs
	server := newFakeModel(t, sseResponse(sseText("hello")), sseResponse(sseText("second")))
	if _, err := saveAISettings(aiSettings{Model: "test-model", BaseURL: server.URL}); err != nil {
		t.Fatal(err)
	}
	// pending conflict
	pendingSession := &agentSession{ID: newSession(), Messages: []llmMessage{}, Pending: &agentApproval{ID: "a", Tool: "deploy_draft"}}
	if err := pendingSession.save(); err != nil {
		t.Fatal(err)
	}
	if code := post(fmt.Sprintf(`{"sessionId":%q,"message":"hi"}`, pendingSession.ID)).Code; code != http.StatusConflict {
		t.Fatalf("pending chat = %d", code)
	}
	// active run conflict
	activeSession := &agentSession{ID: newSession(), Messages: []llmMessage{}}
	if err := activeSession.save(); err != nil {
		t.Fatal(err)
	}
	activeRun := &agentRun{ID: newSession(), SessionID: activeSession.ID, status: "running"}
	agentRuns.Store(activeRun.ID, activeRun)
	agentSessionRunIDs.Store(activeSession.ID, activeRun.ID)
	if code := post(fmt.Sprintf(`{"sessionId":%q,"message":"hi"}`, activeSession.ID)).Code; code != http.StatusConflict {
		t.Fatalf("active chat = %d", code)
	}
	agentRuns.Delete(activeRun.ID)
	agentSessionRunIDs.Delete(activeSession.ID)
	// new session success
	rec := post(`{"message":"  hello  "}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("new chat = %d %s", rec.Code, rec.Body.String())
	}
	var started struct {
		SessionID string `json:"sessionId"`
		RunID     string `json:"runId"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil || started.RunID == "" {
		t.Fatalf("chat response = %s", rec.Body.String())
	}
	status, _ := waitAgentRun(t, started.RunID)
	if status != "done" {
		t.Fatalf("chat run status = %s", status)
	}
	// existing session with answers clears fields and repair
	answerSession := &agentSession{ID: newSession(), Messages: []llmMessage{
		{Role: "assistant", ToolCalls: []llmToolCall{acvCall("missing", "list_ports", "")}},
	}, Fields: []agentField{{Key: "a", Label: "x", How: "x", Why: "x", Type: "text"}}}
	if err := answerSession.save(); err != nil {
		t.Fatal(err)
	}
	rec = post(fmt.Sprintf(`{"sessionId":%q,"message":"","answers":{"a":"v"}}`, answerSession.ID))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("answer chat = %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	waitAgentRun(t, started.RunID)
	loaded, err := loadAgentSession(answerSession.ID)
	if err != nil || loaded.Fields != nil || len(loaded.Messages) < 3 {
		t.Fatalf("answer session = %+v, %v", loaded, err)
	}
	// save failure branch: sessions dir blocked
	blocked := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", blocked)
	if err := os.WriteFile(agentSessionDir(), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if code := post(`{"message":"hi"}`).Code; code != http.StatusBadRequest {
		t.Fatalf("save failure chat = %d", code)
	}
	// loadAISettings error branch for new session
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	acvCorruptAppState(t, "ai-settings")
	rec = post(`{"message":"hi"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("settings error chat = %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	waitAgentRun(t, started.RunID)
	// loadAgentRun validation branches
	if _, ok := loadAgentRun(""); ok {
		t.Fatal("empty run id loaded")
	}
	if _, ok := loadAgentRun("a/b"); ok {
		t.Fatal("slash run id loaded")
	}
	if _, ok := loadAgentRun("bad"); ok {
		t.Fatal("bad run id loaded")
	}
	if _, ok := loadAgentRun(newSession()); ok {
		t.Fatal("missing run id loaded")
	}
}

func acvCorruptAppState(t *testing.T, key string) {
	t.Helper()
	if err := putAppState(key, "{not-json"); err != nil {
		t.Fatal(err)
	}
}

func TestACVAgentAPIHelpersAndRoutes(t *testing.T) {
	// Helper coverage.
	browserReq := httptest.NewRequest(http.MethodGet, "/", nil)
	t.Setenv("DOCKDOG_PASSWORD", "pw")
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	cookie := createSession()
	defer revokeSession(cookie)
	browserReq.AddCookie(&http.Cookie{Name: "dockdog_session", Value: cookie})
	if p, ok := currentAgentPrincipal(browserReq); !ok || !p.CanApprove || !p.Bearer == false {
		// !p.Bearer expected true? browser Bearer false
	}
	if p, ok := currentAgentPrincipal(browserReq); !ok || p.Bearer || !p.CanApprove {
		t.Fatalf("browser principal = %+v, %v", p, ok)
	}
	t.Setenv("DOCKDOG_AGENT_TOKEN", "agent-token")
	t.Setenv("DOCKDOG_AGENT_APPROVAL_TOKEN", "approval-token")
	for _, tc := range []struct {
		header string
		ok     bool
		name   string
	}{
		{"", false, ""},
		{"Bearer", false, ""},
		{"Basic abc", false, ""},
		{"Bearer wrong", false, ""},
		{"bearer agent-token", true, "agent-token"},
		{"Bearer approval-token", true, "approval-token"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		p, ok := currentAgentPrincipal(req)
		if ok != tc.ok {
			t.Errorf("principal %q = %+v, %v", tc.header, p, ok)
		}
		if ok && p.Name != tc.name {
			t.Errorf("principal %q name = %s", tc.header, p.Name)
		}
	}
	if principalHasScope(agentPrincipal{Scopes: []agentlib.Scope{agentlib.ScopeRead}}, agentlib.ScopeOperate) {
		t.Fatal("principalHasScope false branch failed")
	}
	if principalHasScope(agentPrincipal{Scopes: nil}, agentlib.ScopeRead) {
		t.Fatal("empty scopes")
	}
	if publicRun(nil) != nil {
		t.Fatal("publicRun nil")
	}
	runWithMessages := &agentlib.Run{ID: "r1", Messages: []agentlib.Message{{Role: "user", Content: "x"}}}
	public := publicRun(runWithMessages)
	if public == nil || public.Messages != nil || runWithMessages.Messages == nil {
		t.Fatalf("publicRun = %+v", public)
	}
	for _, tc := range []struct {
		err  error
		want int
	}{
		{agentlib.ErrSessionBusy, http.StatusConflict},
		{agentlib.ErrNotAwaiting, http.StatusConflict},
		{agentlib.ErrApprovalExpired, http.StatusConflict},
		{agentlib.ErrInvalidInput, http.StatusBadRequest},
		{agentlib.ErrInvalidApproval, http.StatusBadRequest},
		{agentlib.ErrModelNotConfigured, http.StatusServiceUnavailable},
		{errors.New("other"), http.StatusInternalServerError},
	} {
		if got := agentErrorStatus(tc.err); got != tc.want {
			t.Errorf("agentErrorStatus(%v) = %d want %d", tc.err, got, tc.want)
		}
	}
	// validateApprovalSecrets branches
	for _, secrets := range []map[string]map[string]string{
		func() map[string]map[string]string {
			m := map[string]map[string]string{}
			for i := 0; i < 33; i++ {
				m[fmt.Sprintf("c%d", i)] = nil
			}
			return m
		}(),
		{" ": nil},
		{"c": func() map[string]string {
			m := map[string]string{}
			for i := 0; i < 33; i++ {
				m[fmt.Sprintf("DOCKDOG_SECRET_%d", i)] = "v"
			}
			return m
		}()},
		{"c": {"BAD": "v"}},
		{"c": {"DOCKDOG_SECRET_A": strings.Repeat("x", 8193)}},
		{"c": {"DOCKDOG_SECRET_A": "a\x00b"}},
	} {
		if err := validateApprovalSecrets(secrets); err == nil {
			t.Errorf("invalid secrets accepted: %v", secrets)
		}
	}
	if err := validateApprovalSecrets(map[string]map[string]string{"c": {"DOCKDOG_SECRET_A": "ok"}}); err != nil {
		t.Fatalf("valid secrets rejected: %v", err)
	}
	for _, tc := range []struct {
		method, path string
		ok           bool
	}{
		{http.MethodGet, "/agent/manifest", true},
		{http.MethodGet, "/agent/runs", true},
		{http.MethodGet, "/agent/runs/abc", true},
		{http.MethodGet, "/agent/runs/abc/extra", false},
		{http.MethodGet, "/agent/tools", false},
		{http.MethodPost, "/agent/runs/abc/approve", true},
		{http.MethodPost, "/agent/runs/abc/cancel", false},
		{http.MethodPost, "/agent/runs/a/b/approve", false},
	} {
		if got := approvalTokenRoute(tc.path, tc.method); got != tc.ok {
			t.Errorf("approvalTokenRoute(%s %s) = %v want %v", tc.method, tc.path, got, tc.ok)
		}
	}

	// currentAgentRuntime cache and factory branches.
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_AI_MODEL", "")
	t.Setenv("DOCKDOG_AI_BASE_URL", "")
	rt1, err := currentAgentRuntime()
	if err != nil {
		t.Fatal(err)
	}
	rt2, err := currentAgentRuntime()
	if err != nil || rt1 != rt2 {
		t.Fatal("runtime not cached")
	}
	// database error branch
	badDir := t.TempDir()
	badPath := filepath.Join(badDir, "file")
	if err := os.WriteFile(badPath, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", badPath)
	if _, err := currentAgentRuntime(); err == nil {
		t.Fatal("runtime with bad data dir succeeded")
	}
}

func TestACVAgentAPIRoutesAllBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	t.Setenv("DOCKDOG_AGENT_TOKEN", "agent-token")
	t.Setenv("DOCKDOG_AGENT_APPROVAL_TOKEN", "approval-token")
	t.Setenv("DOCKDOG_AI_MODEL", "")
	t.Setenv("DOCKDOG_AI_BASE_URL", "")
	do := func(method, path, body, bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api"+path, strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		routePath := path
		if index := strings.IndexAny(routePath, "?#"); index >= 0 {
			routePath = routePath[:index]
		}
		if !handleAgentAPI(rec, req, routePath) {
			t.Fatalf("path %s not handled", path)
		}
		return rec
	}
	// unrelated path false
	if handleAgentAPI(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/other", nil), "/other") {
		t.Fatal("unrelated path handled")
	}
	// unauthorized
	if rec := do(http.MethodGet, "/agent/manifest", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth = %d", rec.Code)
	}
	// runtime init error
	badDir := t.TempDir()
	badPath := filepath.Join(badDir, "file")
	if err := os.WriteFile(badPath, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", badPath)
	if rec := do(http.MethodGet, "/agent/manifest", "", "agent-token"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("runtime init error = %d %s", rec.Code, rec.Body.String())
	}
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	// approval token forbidden route
	if rec := do(http.MethodGet, "/agent/tools", "", "approval-token"); rec.Code != http.StatusForbidden {
		t.Fatalf("approval token tools = %d", rec.Code)
	}
	// manifest and tools
	if rec := do(http.MethodGet, "/agent/manifest", "", "agent-token"); rec.Code != http.StatusOK {
		t.Fatalf("manifest = %d", rec.Code)
	}
	if rec := do(http.MethodGet, "/agent/tools", "", "agent-token"); rec.Code != http.StatusOK {
		t.Fatalf("tools = %d", rec.Code)
	}
	// unknown route and method
	if rec := do(http.MethodGet, "/agent/unknown", "", "agent-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d", rec.Code)
	}
	if rec := do(http.MethodGet, "/agent/manifest", "", "agent-token"); rec.Code != http.StatusOK {
		t.Fatalf("manifest repeat = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/manifest", "", "agent-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("manifest post = %d", rec.Code)
	}

	// tools invoke branches
	if rec := do(http.MethodPost, "/agent/tools/a/b/invoke", "{}", "agent-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("invoke bad name = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/tools//invoke", "{}", "agent-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("invoke empty name = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/tools/nope/invoke", "{}", "agent-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("invoke missing tool = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/tools/list_automation/invoke", "bad", "agent-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invoke bad body = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/tools/get_container_details/invoke", `{"arguments":{}}`, "agent-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invoke validation error = %d", rec.Code)
	}
	// low risk success
	if rec := do(http.MethodPost, "/agent/tools/list_automation/invoke", `{"arguments":{}}`, "agent-token"); rec.Code != http.StatusOK {
		t.Fatalf("invoke success = %d %s", rec.Code, rec.Body.String())
	}
	// low risk execution error
	if rec := do(http.MethodPost, "/agent/tools/get_container_details/invoke", `{"arguments":{"container":"--bad"}}`, "agent-token"); rec.Code != http.StatusBadGateway {
		t.Fatalf("invoke execute error = %d %s", rec.Code, rec.Body.String())
	}
	// high risk requires approval with inspect success preview
	rec := do(http.MethodPost, "/agent/tools/publish_launcher_app/invoke", `{"arguments":{"name":"app","url":"https://example.com"}}`, "agent-token")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "requiresApproval") {
		t.Fatalf("invoke approval preview = %d %s", rec.Code, rec.Body.String())
	}
	// high risk inspect error -> 422
	rec = do(http.MethodPost, "/agent/tools/remove_project/invoke", `{"arguments":{"name":"missing"}}`, "agent-token")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invoke inspect error = %d %s", rec.Code, rec.Body.String())
	}
	// high risk approved but execute error
	rec = do(http.MethodPost, "/agent/tools/manage_project/invoke", `{"arguments":{"name":"missing","action":"stop"},"approved":true}`, "agent-token")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("invoke approved error = %d %s", rec.Code, rec.Body.String())
	}
	// high risk approved success
	rec = do(http.MethodPost, "/agent/tools/publish_launcher_app/invoke", `{"arguments":{"name":"app","url":"https://example.com"},"approved":true}`, "agent-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("invoke approved success = %d %s", rec.Code, rec.Body.String())
	}
	// tool inspect with nil not applicable.

	// runs POST branches
	if rec := do(http.MethodPost, "/agent/runs", "bad", "agent-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("runs bad body = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/runs", `{"message":"  "}`, "agent-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("runs empty message = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/runs", `{"message":"`+strings.Repeat("x", 8001)+`"}`, "agent-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("runs long message = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/runs", `{"message":"hi","sessionId":"bad id"}`, "agent-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("runs bad session = %d", rec.Code)
	}
	// model not configured -> 503
	if rec := do(http.MethodPost, "/agent/runs", `{"message":"hi"}`, "agent-token"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("runs model not configured = %d %s", rec.Code, rec.Body.String())
	}
	// corrupt settings -> 503
	acvCorruptAppState(t, "ai-settings")
	if rec := do(http.MethodPost, "/agent/runs", `{"message":"hi"}`, "agent-token"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("runs corrupt settings = %d %s", rec.Code, rec.Body.String())
	}
	// valid settings -> 202
	if _, err := saveAISettings(aiSettings{Model: "m", BaseURL: "http://127.0.0.1:1/v1"}); err != nil {
		t.Fatal(err)
	}
	rec = do(http.MethodPost, "/agent/runs", `{"message":"hi","sessionId":"session-12345"}`, "agent-token")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("runs accepted = %d %s", rec.Code, rec.Body.String())
	}
	var started struct {
		Run struct {
			ID string `json:"id"`
		} `json:"run"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	if started.Run.ID == "" {
		t.Fatalf("run response = %s", rec.Body.String())
	}
	// second start on same active session -> 409 busy possible; immediately maybe active
	// runs GET branches
	for _, query := range []string{"", "?limit=bad", "?limit=0", "?limit=1000", "?limit=5", "?sessionId=session-12345"} {
		rec = do(http.MethodGet, "/agent/runs"+query, "", "agent-token")
		if rec.Code != http.StatusOK {
			t.Fatalf("list runs %s = %d %s", query, rec.Code, rec.Body.String())
		}
	}
	// run detail branches
	if rec := do(http.MethodGet, "/agent/runs/", "", "agent-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("run empty id = %d", rec.Code)
	}
	if rec := do(http.MethodGet, "/agent/runs/a/b/c", "", "agent-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("run extra path = %d", rec.Code)
	}
	if rec := do(http.MethodGet, "/agent/runs/missing-run", "", "agent-token"); rec.Code != http.StatusNotFound {
		t.Fatalf("run missing = %d", rec.Code)
	}
	if started.Run.ID != "" {
		if rec := do(http.MethodGet, "/agent/runs/"+started.Run.ID, "", "agent-token"); rec.Code != http.StatusOK {
			t.Fatalf("run detail = %d %s", rec.Code, rec.Body.String())
		}
	}
	// method not allowed on run path
	if rec := do(http.MethodDelete, "/agent/runs/abc", "", "agent-token"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("run bad method = %d", rec.Code)
	}
	// approve branches
	if rec := do(http.MethodPost, "/agent/runs/missing/approve", `{"decisions":{"c":true}}`, "agent-token"); rec.Code != http.StatusForbidden {
		t.Fatalf("agent token approve = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/runs/missing/approve", "bad", "approval-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("approve bad body = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/runs/missing/approve", `{"decisions":{}}`, "approval-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("approve empty decisions = %d", rec.Code)
	}
	tooMany := map[string]bool{}
	for i := 0; i < 33; i++ {
		tooMany[fmt.Sprintf("c%d", i)] = true
	}
	body, _ := json.Marshal(map[string]any{"decisions": tooMany})
	if rec := do(http.MethodPost, "/agent/runs/missing/approve", string(body), "approval-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("approve too many decisions = %d", rec.Code)
	}
	if rec := do(http.MethodPost, "/agent/runs/missing/approve", `{"decisions":{"c":true},"secrets":{"c":{"BAD":"x"}}}`, "approval-token"); rec.Code != http.StatusBadRequest {
		t.Fatalf("approve invalid secrets = %d", rec.Code)
	}
	rec = do(http.MethodPost, "/agent/runs/missing/approve", `{"decisions":{"c":true}}`, "approval-token")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "expired") {
		t.Fatalf("approve expired = %d %s", rec.Code, rec.Body.String())
	}
}

func TestACVAgentAPIRuntimeErrors(t *testing.T) {
	// ListRuns failure and GetRun error by dropping the table after initialization.
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	t.Setenv("DOCKDOG_AGENT_TOKEN", "agent-token")
	t.Setenv("DOCKDOG_AI_MODEL", "m")
	t.Setenv("DOCKDOG_AI_BASE_URL", "http://127.0.0.1:1/v1")
	req := httptest.NewRequest(http.MethodGet, "/api/agent/manifest", nil)
	req.Header.Set("Authorization", "Bearer agent-token")
	rec := httptest.NewRecorder()
	handleAgentAPI(rec, req, "/agent/manifest")
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest = %d", rec.Code)
	}
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE agent_runs"); err != nil {
		t.Fatal(err)
	}
	// ListRuns error -> 500
	req = httptest.NewRequest(http.MethodGet, "/api/agent/runs", nil)
	req.Header.Set("Authorization", "Bearer agent-token")
	rec = httptest.NewRecorder()
	handleAgentAPI(rec, req, "/agent/runs")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("list runs error = %d %s", rec.Code, rec.Body.String())
	}
	// Start store Save error -> 500
	req = httptest.NewRequest(http.MethodPost, "/api/agent/runs", strings.NewReader(`{"message":"hi"}`))
	req.Header.Set("Authorization", "Bearer agent-token")
	rec = httptest.NewRecorder()
	handleAgentAPI(rec, req, "/agent/runs")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("start store error = %d %s", rec.Code, rec.Body.String())
	}
	// GetRun error -> 500
	req = httptest.NewRequest(http.MethodGet, "/api/agent/runs/some-run-id", nil)
	req.Header.Set("Authorization", "Bearer agent-token")
	rec = httptest.NewRecorder()
	handleAgentAPI(rec, req, "/agent/runs/some-run-id")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("get run error = %d %s", rec.Code, rec.Body.String())
	}
}
