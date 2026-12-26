package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	agentlib "dockdog/internal/agent"
)

func TestAgentPublishesLauncherAppOnce(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	registry := agentlib.NewRegistry()
	registry.MustRegister(agentTools()...)
	raw := json.RawMessage(`{"name":"Music","url":"http://nas.local:8002","group":"媒体"}`)
	for range 2 {
		if _, err := registry.Execute(context.Background(), "publish_launcher_app", raw); err != nil {
			t.Fatal(err)
		}
	}
	apps, err := publishedApps()
	if err != nil || len(apps) != 1 || apps[0].URL != "http://nas.local:8002/" || apps[0].Group != "媒体" {
		t.Fatalf("published apps = %+v, %v", apps, err)
	}
}

func TestAgentScheduledTaskArguments(t *testing.T) {
	task, err := agentScheduledTask(json.RawMessage(`{"name":"Update app","type":"image-update","targets":["app"],"enabled":true,"intervalMinutes":1440,"delayMinutes":60}`))
	if err != nil || !task.Enabled || task.IntervalMinutes != 1440 || task.DelayMinutes != 60 || !slices.Equal(task.Targets, []string{"app"}) {
		t.Fatalf("scheduled task = %+v, %v", task, err)
	}
}

func TestAgentUpdatesAndDeletesPublishedApp(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	app, err := publishLauncherApp(publishedApp{Name: "Music", URL: "http://nas.local:8002/", Group: "媒体"})
	if err != nil {
		t.Fatal(err)
	}
	registry := agentlib.NewRegistry()
	registry.MustRegister(agentTools()...)
	update, _ := json.Marshal(map[string]string{"id": app.ID, "group": "音乐"})
	remove, _ := json.Marshal(map[string]string{"id": app.ID})
	tool, _ := registry.Get("update_launcher_app")
	if _, err := tool.Inspect(context.Background(), update); err != nil {
		t.Fatal(err)
	}
	apps, err := publishedApps()
	if err != nil || len(apps) != 1 || apps[0] != app {
		t.Fatalf("preview changed publication: %+v, %v", apps, err)
	}
	if _, err := registry.Execute(context.Background(), "update_launcher_app", update); err != nil {
		t.Fatal(err)
	}
	apps, err = publishedApps()
	app.Group = "音乐"
	if err != nil || len(apps) != 1 || apps[0] != app {
		t.Fatalf("patched publication = %+v, %v", apps, err)
	}
	if _, err := registry.Execute(context.Background(), "delete_launcher_app", remove); err != nil {
		t.Fatal(err)
	}
	apps, err = publishedApps()
	if err != nil || len(apps) != 0 {
		t.Fatalf("deleted publication = %+v, %v", apps, err)
	}
}

func TestAgentUpdatesAndDeletesAutomationTask(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	previous := automationSnapshot()
	t.Cleanup(func() {
		automationMu.Lock()
		automation = previous
		automationMu.Unlock()
	})
	target := t.TempDir()
	attempt := time.Now().UTC().Truncate(time.Second)
	state, err := json.Marshal(automationState{Tasks: []scheduledTask{{
		ID: "task-test", Name: "Backup", Type: "directory-backup", Enabled: true,
		IntervalMinutes: 60, Targets: []string{target}, LastAttempt: &attempt,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := putAppState("automation", string(state)); err != nil {
		t.Fatal(err)
	}
	if err := loadAutomation(); err != nil {
		t.Fatal(err)
	}
	registry := agentlib.NewRegistry()
	registry.MustRegister(agentTools()...)
	if _, err := registry.Execute(context.Background(), "update_automation_task", json.RawMessage(`{"id":"task-test","enabled":false}`)); err != nil {
		t.Fatal(err)
	}
	tasks := automationSnapshot().Tasks
	if len(tasks) != 1 || tasks[0].Enabled || tasks[0].IntervalMinutes != 60 || !slices.Equal(tasks[0].Targets, []string{target}) ||
		tasks[0].LastAttempt == nil || !tasks[0].LastAttempt.Equal(attempt) {
		t.Fatalf("unexpected updated tasks: %+v", tasks)
	}
	if _, err := registry.Execute(context.Background(), "delete_automation_task", json.RawMessage(`{"id":"task-test"}`)); err != nil {
		t.Fatal(err)
	}
	if len(automationSnapshot().Tasks) != 0 {
		t.Fatal("task was not deleted")
	}
}

func TestAgentListJobs(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	for index, item := range []job{
		{ID: "older", Project: "app", Status: "failed"},
		{ID: "latest", Project: "app", Status: "failed", Logs: "details"},
		{ID: "other-status", Project: "app", Status: "succeeded"},
		{ID: "other-project", Project: "other", Status: "failed"},
	} {
		item.Kind = "compose-deploy"
		item.CreatedAt = time.Unix(int64(index+1), 0)
		item.UpdatedAt = item.CreatedAt
		if err := insertJob(db, &item); err != nil {
			t.Fatal(err)
		}
	}
	registry := agentlib.NewRegistry()
	registry.MustRegister(agentTools()...)
	result, err := registry.Execute(context.Background(), "list_jobs", json.RawMessage(`{"project":"app","status":"failed","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	items := result.(map[string]any)["jobs"].([]job)
	if len(items) != 1 || items[0].ID != "latest" || items[0].Logs != "" {
		t.Fatalf("expected newest matching job summary, got %+v", items)
	}
}

func TestAgentReadToolsAndBackupFilter(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	registry := agentlib.NewRegistry()
	registry.MustRegister(agentTools()...)
	for _, name := range []string{"get_container_stats", "get_resource_details", "list_backups"} {
		tool, ok := registry.Get(name)
		if !ok || tool.Scope != agentlib.ScopeRead || tool.Risk != agentlib.RiskLow {
			t.Fatalf("%s is missing or not classified as low-risk read", name)
		}
	}
	for index, volume := range []string{"app-data", "app-data", "other-data"} {
		item := volumeBackup{ID: string(rune('a' + index)), Kind: "volume", Volume: volume, CreatedAt: time.Unix(int64(index+1), 0)}
		if err := insertVolumeBackup(item); err != nil {
			t.Fatal(err)
		}
	}
	result, err := registry.Execute(context.Background(), "list_backups", json.RawMessage(`{"target":"app-data","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	items := result.(map[string]any)["backups"].([]volumeBackup)
	if len(items) != 1 || items[0].ID != "b" {
		t.Fatalf("expected newest matching backup, got %+v", items)
	}
}

func TestURLHostFrom(t *testing.T) {
	cases := map[string]string{
		"nas.local:3000":    "nas.local",
		"192.168.1.10:8080": "192.168.1.10",
		"192.168.1.10":      "192.168.1.10",
		"[::1]:3000":        "[::1]",
		"::1":               "[::1]",
		"NASKY:80":          "NASKY",
		"evil host/path":    "nas",
		"evil\r\nX: 1":      "nas",
	}
	for input, want := range cases {
		if got := urlHostFrom(input); got != want {
			t.Errorf("urlHostFrom(%q) = %q, want %q", input, got, want)
		}
	}
	if got := urlHostFrom(""); got == "" {
		t.Error("urlHostFrom(\"\") returned an empty host")
	}
}

func TestNormalizedAccessURLs(t *testing.T) {
	normalized := []byte(`{"services":{` +
		`"web":{"ports":[{"target":80,"published":"8080","protocol":"tcp"},{"target":443,"published":"8443","protocol":"tcp"},{"target":443,"published":"443","protocol":"tcp"}]},` +
		`"dns":{"ports":[{"target":53,"published":"5353","protocol":"udp"}]},` +
		`"range":{"ports":[{"target":9000,"published":"9000-9002","protocol":"tcp"}]},` +
		`"app":{"ports":[{"target":8096,"published":8920,"protocol":""},{"target":8920,"published":"0"},{"target":80},{"target":80,"published":"8080","protocol":"tcp"}]}` +
		`}}`)
	host := urlHost(context.Background())
	got := normalizedAccessURLs(normalized, context.Background())
	want := []string{"http://" + host + ":8080", "http://" + host + ":8920", "https://" + host + ":443", "https://" + host + ":8443"}
	if !slices.Equal(got, want) {
		t.Fatalf("normalizedAccessURLs = %v, want %v", got, want)
	}
	if got := normalizedAccessURLs([]byte(`{"services":{"web":{"ports":[]}}}`), context.Background()); len(got) != 0 {
		t.Fatalf("no published ports should yield no URLs: %v", got)
	}
	if got := normalizedAccessURLs([]byte(`not json`), context.Background()); len(got) != 0 {
		t.Fatalf("invalid normalized JSON should yield no URLs: %v", got)
	}
}

func TestPublishedPort(t *testing.T) {
	cases := map[any]string{
		"8080":         "8080",
		" 443 ":        "443",
		float64(8920):  "8920",
		"0":            "",
		"9000-9002":    "",
		"http":         "",
		float64(70000): "",
		nil:            "",
		"80.5":         "",
	}
	for input, want := range cases {
		if got := publishedPort(input); got != want {
			t.Errorf("publishedPort(%v) = %q, want %q", input, got, want)
		}
	}
}

func TestValidateApprovalSecrets(t *testing.T) {
	ok := map[string]map[string]string{
		"call-1": {"DOCKDOG_SECRET_DB_PASSWORD": "value"},
	}
	if err := validateApprovalSecrets(ok); err != nil {
		t.Fatalf("valid secrets rejected: %v", err)
	}
	if err := validateApprovalSecrets(nil); err != nil {
		t.Fatalf("nil secrets rejected: %v", err)
	}
	bad := []map[string]map[string]string{
		{"call-1": {"password": "value"}},
		{"call-1": {"DOCKDOG_SECRET_lower": "value"}},
		{"": {"DOCKDOG_SECRET_DB_PASSWORD": "value"}},
		{"call-1": {"DOCKDOG_SECRET_DB_PASSWORD": strings.Repeat("x", 8193)}},
		{"call-1": {"DOCKDOG_SECRET_DB_PASSWORD": "bad\x00value"}},
	}
	for index, secrets := range bad {
		if err := validateApprovalSecrets(secrets); err == nil {
			t.Errorf("case %d: invalid secrets accepted", index)
		}
	}
	tooMany := map[string]map[string]string{}
	for index := 0; index < 33; index++ {
		tooMany[string(rune('a'+index))] = map[string]string{"DOCKDOG_SECRET_X": "value"}
	}
	if err := validateApprovalSecrets(tooMany); err == nil {
		t.Error("too many calls accepted")
	}
}

func TestDeploymentWaitSeconds(t *testing.T) {
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "")
	if got := deploymentWaitSeconds(); got != 180 {
		t.Fatalf("default wait = %d", got)
	}
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "1")
	if got := deploymentWaitSeconds(); got != 10 {
		t.Fatalf("clamped low wait = %d", got)
	}
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "9999")
	if got := deploymentWaitSeconds(); got != 600 {
		t.Fatalf("clamped high wait = %d", got)
	}
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "45")
	if got := deploymentWaitSeconds(); got != 45 {
		t.Fatalf("configured wait = %d", got)
	}
}

func TestNormalizedSafetyIssues(t *testing.T) {
	risky := []byte(`{"services":{"zeta":{
		"privileged":true,"network_mode":"host","pid":"host","ipc":"host","uts":"host","userns_mode":"host","cgroup":"host",
		"cap_add":["ALL","CAP_SYS_ADMIN","SYS_MODULE","SYS_PTRACE","SYS_RAWIO","DAC_READ_SEARCH","NET_ADMIN"],
		"security_opt":["apparmor:unconfined","seccomp=unconfined","label:disable","no-new-privileges:true"],
		"devices":[{"source":"/dev/sda","target":"/dev/sda"}],
		"volumes":[
			{"type":"bind","source":"/var/run/docker.sock","target":"/var/run/docker.sock"},
			{"type":"bind","source":"/run/podman/podman.sock","target":"/run/podman/podman.sock"},
			{"type":"bind","source":"/run/containerd/containerd.sock","target":"/run/containerd/containerd.sock"},
			{"type":"bind","source":"/volume1/docker/data","target":"/data"}
		]}, "alpha":{"image":"nginx","network_mode":"bridge","cap_add":["NET_ADMIN"],"security_opt":["no-new-privileges:true"],"volumes":[{"type":"volume","source":"data","target":"/data"}]}}}`)
	issues, err := normalizedSafetyIssues(risky)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(issues, "\n")
	for _, want := range []string{
		"zeta: 启用了 privileged", "zeta: network_mode 使用 host", "zeta: pid 使用 host", "zeta: ipc 使用 host",
		"zeta: uts 使用 host", "zeta: userns_mode 使用 host", "zeta: cgroup 使用 host",
		"cap_add 添加了危险权限 ALL", "cap_add 添加了危险权限 SYS_ADMIN", "cap_add 添加了危险权限 SYS_MODULE",
		"cap_add 添加了危险权限 SYS_PTRACE", "cap_add 添加了危险权限 SYS_RAWIO", "cap_add 添加了危险权限 DAC_READ_SEARCH",
		"security_opt 关闭了安全隔离 (apparmor:unconfined)", "security_opt 关闭了安全隔离 (seccomp=unconfined)",
		"security_opt 关闭了安全隔离 (label:disable)", "zeta: 映射了宿主机设备",
		"/var/run/docker.sock", "/run/podman/podman.sock", "/run/containerd/containerd.sock",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing issue %q in:\n%s", want, joined)
		}
	}
	for _, unwanted := range []string{"NET_ADMIN", "no-new-privileges", "/volume1/docker/data", "alpha:"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("unexpected issue containing %q in:\n%s", unwanted, joined)
		}
	}
	if !slices.IsSorted(issues) {
		t.Errorf("issues are not sorted: %v", issues)
	}

	safe := []byte(`{"services":{"web":{"image":"nginx","ports":[{"published":"8080","target":80,"protocol":"tcp"}],
		"cap_add":["NET_BIND_SERVICE"],"security_opt":["no-new-privileges:true"],
		"volumes":[{"type":"bind","source":"/volume1/docker/web","target":"/usr/share/nginx/html"},{"type":"volume","source":"docker.sock","target":"/x"}]}}}`)
	issues, err = normalizedSafetyIssues(safe)
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 0 {
		t.Fatalf("safe config reported issues: %v", issues)
	}
}

func TestEnvTextValuesAndUnquote(t *testing.T) {
	values := envTextValues("# comment\nexport DB_PASSWORD=first\nDB_PASSWORD=second\nREDIS_PASSWORD=\"quoted value\"\nEMPTY=\nTZ=Asia/Shanghai\r\nnot a pair\n")
	if values["DB_PASSWORD"] != "second" || values["TZ"] != "Asia/Shanghai" || values["EMPTY"] != "" {
		t.Fatalf("env values = %v", values)
	}
	if got := unquoteEnvValue(values["REDIS_PASSWORD"]); got != "quoted value" {
		t.Fatalf("unquote = %q", got)
	}
	if got := unquoteEnvValue("plain"); got != "plain" {
		t.Fatalf("unquote plain = %q", got)
	}
}

func TestReuseDeploySecrets(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := saveProject("immich", "services:\n  db:\n    environment:\n      POSTGRES_PASSWORD: ${DB_PASSWORD}\n", "DB_PASSWORD=old-db-secret\nREDIS_PASSWORD=\"old-redis-secret\"\nTZ=Asia/Shanghai\n"); err != nil {
		t.Fatal(err)
	}
	args := func(payload map[string]any) json.RawMessage {
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}

	reused := reuseDeploySecrets(context.Background(), args(map[string]any{
		"name": "immich", "replace": true,
		"yaml":        "services:\n  db:\n    environment:\n      POSTGRES_PASSWORD: ${DB_PASSWORD}\n      REDIS_PASSWORD: ${REDIS_PASSWORD}\n",
		"environment": "DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\nREDIS_PASSWORD=\"DOCKDOG_SECRET_REDIS_PASSWORD\"\nNEW_KEY=DOCKDOG_SECRET_NEW_KEY\nTZ=UTC",
	}))
	if len(reused) != 2 || reused["DOCKDOG_SECRET_DB_PASSWORD"] != "old-db-secret" || reused["DOCKDOG_SECRET_REDIS_PASSWORD"] != "old-redis-secret" {
		t.Fatalf("reused secrets = %v", reused)
	}

	// A rotated value uses a different placeholder name and must be asked from the user.
	rotated := reuseDeploySecrets(context.Background(), args(map[string]any{
		"name": "immich", "replace": true, "yaml": "services: {}",
		"environment": "DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD_NEW\nTZ=UTC",
	}))
	if len(rotated) != 0 {
		t.Fatalf("rotated placeholder was reused: %v", rotated)
	}

	// Without replace, when the project does not exist, or when the placeholder
	// only appears in the Compose YAML, nothing is reused.
	for label, payload := range map[string]map[string]any{
		"no replace": {"name": "immich", "yaml": "services: {}", "environment": "DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"},
		"missing":    {"name": "ghost", "replace": true, "yaml": "services: {}", "environment": "DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"},
		"yaml only":  {"name": "immich", "replace": true, "yaml": "services:\n  db:\n    environment:\n      DB_PASSWORD: DOCKDOG_SECRET_DB_PASSWORD\n"},
	} {
		if got := reuseDeploySecrets(context.Background(), args(payload)); len(got) != 0 {
			t.Errorf("%s: reused = %v, want none", label, got)
		}
	}
}

func TestRemoveComposeProjectValidatesName(t *testing.T) {
	if err := removeComposeProject("../etc", false); err == nil || !strings.Contains(err.Error(), "项目名称无效") {
		t.Fatalf("invalid name error = %v", err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := removeComposeProject("ghost", false); err == nil || !strings.Contains(err.Error(), "项目不存在") {
		t.Fatalf("missing project error = %v", err)
	}
	if impact := projectRemoveImpact("immich", false); !strings.Contains(impact, "保留") || strings.Contains(impact, "不可恢复") {
		t.Fatalf("keep-volumes impact = %q", impact)
	}
	if impact := projectRemoveImpact("immich", true); !strings.Contains(impact, "不可恢复") {
		t.Fatalf("remove-volumes impact = %q", impact)
	}
}
