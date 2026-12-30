package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	agentlib "dockdog/internal/agent"
)

func atcSetupDocker(t *testing.T, body string) string {
	t.Helper()
	dataDir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dataDir)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	bin := t.TempDir()
	script := "#!/bin/sh\n" + body
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dataDir
}

func atcSetupBrokenDataDir(t *testing.T) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", file)
}

func atcTool(t *testing.T, name string) agentlib.Tool {
	t.Helper()
	for _, tool := range agentTools() {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %s not found", name)
	return agentlib.Tool{}
}

func atcJSON(t *testing.T, payload any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestATCArgHelpers(t *testing.T) {
	if args, err := argMap(nil); err != nil || len(args) != 0 {
		t.Fatalf("nil argMap = %v, %v", args, err)
	}
	if _, err := argMap(json.RawMessage("{")); err == nil {
		t.Fatal("invalid argMap JSON accepted")
	}
	if args, err := argMap(json.RawMessage("null")); err != nil || args == nil || len(args) != 0 {
		t.Fatalf("null argMap = %v, %v", args, err)
	}
	args := map[string]any{
		"s": "  hi  ", "raw": " raw ", "f": float64(4.9), "num": json.Number("7"),
		"badnum": json.Number("x"), "b": true, "str": "nope",
	}
	if got := argString(args, "s"); got != "hi" {
		t.Fatalf("argString = %q", got)
	}
	if got := argRawString(args, "raw"); got != " raw " {
		t.Fatalf("argRawString = %q", got)
	}
	if got := argString(args, "missing"); got != "" {
		t.Fatalf("missing argString = %q", got)
	}
	if got := argRawString(args, "missing"); got != "" {
		t.Fatalf("missing argRawString = %q", got)
	}
	if got := argInt(args, "f", 99); got != 4 {
		t.Fatalf("float argInt = %d", got)
	}
	if got := argInt(args, "num", 99); got != 7 {
		t.Fatalf("json.Number argInt = %d", got)
	}
	if got := argInt(args, "badnum", 99); got != 99 {
		t.Fatalf("bad json.Number argInt = %d", got)
	}
	if got := argInt(args, "str", 99); got != 99 {
		t.Fatalf("string argInt = %d", got)
	}
	if !argBool(args, "b") || argBool(args, "missing") || argBool(args, "str") {
		t.Fatal("argBool mismatch")
	}
}

func TestATCScheduledTaskValidation(t *testing.T) {
	if _, err := agentScheduledTask(json.RawMessage("{")); err == nil {
		t.Fatal("invalid JSON task accepted")
	}
	if _, err := agentScheduledTask(json.RawMessage(`{"name":"","type":"image-update","targets":["app"],"intervalMinutes":60}`)); err == nil {
		t.Fatal("invalid task accepted")
	}
	task, err := agentScheduledTask(json.RawMessage(`{"name":"Update","type":"image-update","targets":["app"],"intervalMinutes":15}`))
	if err != nil || task.IntervalMinutes != 15 {
		t.Fatalf("valid task = %+v, %v", task, err)
	}
}

func TestATCResolveContainerRef(t *testing.T) {
	atcSetupDocker(t, `case "$*" in
"ps -a --format "*)
  printf '%s\n' '{"ID":"abcdef123456","Names":"web","State":"running"}'
  printf '%s\n' '{"ID":"1234567890ab","Names":"db","State":"exited"}'
  ;;
*) exit 1 ;;
esac
`)
	if _, err := resolveContainerRef("bad/name"); err == nil {
		t.Fatal("invalid reference accepted")
	}
	if _, err := resolveContainerRef("zzzzzz"); err == nil {
		t.Fatal("missing reference accepted")
	}
	if _, err := resolveContainerRef("abc"); err == nil {
		t.Fatal("short missing prefix accepted")
	}
	for input, want := range map[string]string{
		"abcdef123456": "abcdef123456",
		"web":          "abcdef123456",
		"abcdef":       "abcdef123456",
	} {
		got, err := resolveContainerRef(input)
		if err != nil || got != want {
			t.Fatalf("resolveContainerRef(%q) = %q, %v", input, got, err)
		}
	}
}

func TestATCResolveContainerRefDockerError(t *testing.T) {
	atcSetupDocker(t, "exit 1\n")
	if _, err := resolveContainerRef("web"); err == nil {
		t.Fatal("docker error ignored")
	}
}

func TestATCTailTextAndComposeRequest(t *testing.T) {
	if got := tailText("short", 10); got != "short" {
		t.Fatalf("short tailText = %q", got)
	}
	got := tailText("ééé", 5)
	if !strings.Contains(got, "仅显示末尾") || !strings.HasSuffix(got, "éé") {
		t.Fatalf("utf8 tailText = %q", got)
	}
	if _, err := composeRequestFromArgs(json.RawMessage("{")); err == nil {
		t.Fatal("invalid compose request JSON accepted")
	}
	if _, err := composeRequestFromArgs(json.RawMessage(`{"name":"Bad Name","yaml":"services: {}"}`)); err == nil {
		t.Fatal("invalid project name accepted")
	}
	if _, err := composeRequestFromArgs(json.RawMessage(`{"name":"app","yaml":"  "}`)); err == nil {
		t.Fatal("empty yaml accepted")
	}
	req, err := composeRequestFromArgs(json.RawMessage(`{"name":"app","yaml":" services: {} ","environment":"A=1","override":"services: {}","replace":true}`))
	if err != nil || req.Name != "app" || req.YAML != " services: {} " || req.Environment != "A=1" || req.Override != "services: {}" || !req.Replace || !req.Confirm || !req.EnforceSafety {
		t.Fatalf("compose request = %+v, %v", req, err)
	}
}

func TestATCReuseDeploySecretsExtra(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if got := reuseDeploySecrets(context.Background(), json.RawMessage("{")); got != nil {
		t.Fatalf("invalid args reused %v", got)
	}
	if got := reuseDeploySecrets(context.Background(), json.RawMessage(`{"name":"Bad Name","replace":true}`)); got != nil {
		t.Fatalf("invalid name reused %v", got)
	}
	if err := saveProject("empty-env", "services: {}", ""); err != nil {
		t.Fatal(err)
	}
	if got := reuseDeploySecrets(context.Background(), json.RawMessage(`{"name":"empty-env","replace":true,"environment":"A=DOCKDOG_SECRET_A"}`)); got != nil {
		t.Fatalf("empty saved env reused %v", got)
	}
	if err := saveProject("quoted", "services: {}", "DB_PASSWORD=\"old secret\"\nEMPTY_PASS=\nHIDDEN=[已隐藏]\nTOKEN=DOCKDOG_SECRET_X\ndb_password=lower\n"); err != nil {
		t.Fatal(err)
	}
	if got := reuseDeploySecrets(context.Background(), json.RawMessage(`{"name":"quoted","replace":true,"environment":"DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD"}`)); got != nil {
		// DB_PASSWORD went through unquote -> placeholder matches DB_PASSWORD.
		_ = got
	}
	reused := reuseDeploySecrets(context.Background(), json.RawMessage(`{"name":"quoted","replace":true,"environment":"DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\nEMPTY_PASS=DOCKDOG_SECRET_EMPTY_PASS\nHIDDEN=DOCKDOG_SECRET_HIDDEN\nTOKEN=DOCKDOG_SECRET_TOKEN\nMISSING=DOCKDOG_SECRET_MISSING\nbad-key=DOCKDOG_SECRET_BAD_KEY\nPLAIN=plain"}`))
	if len(reused) != 1 || reused["DOCKDOG_SECRET_DB_PASSWORD"] != "old secret" {
		t.Fatalf("quoted reused = %v", reused)
	}
	if err := saveProject("lower", "services: {}", "db_password=lower-secret\n"); err != nil {
		t.Fatal(err)
	}
	reused = reuseDeploySecrets(context.Background(), json.RawMessage(`{"name":"lower","replace":true,"environment":"db_password=DOCKDOG_SECRET_DB_PASSWORD"}`))
	if len(reused) != 1 || reused["DOCKDOG_SECRET_DB_PASSWORD"] != "lower-secret" {
		t.Fatalf("lowercase key reused = %v", reused)
	}
	if err := saveProject("noplace", "services: {}", "A=plain\n"); err != nil {
		t.Fatal(err)
	}
	if got := reuseDeploySecrets(context.Background(), json.RawMessage(`{"name":"noplace","replace":true,"environment":"A=plain"}`)); len(got) != 0 {
		t.Fatalf("no placeholders reused %v", got)
	}
}

func TestATCImpactAndActionHelpers(t *testing.T) {
	if got := projectRemoveImpact("app", false); !strings.Contains(got, "保留") {
		t.Fatalf("remove impact = %q", got)
	}
	if got := projectRemoveImpact("app", true); !strings.Contains(got, "不可恢复") {
		t.Fatalf("remove volumes impact = %q", got)
	}
	for action, want := range map[string]string{
		"start": "启动", "restart": "重启", "stop": "停止", "update": "拉取最新镜像", "rollback": "上一版本", "other": "",
	} {
		if got := projectActionImpact("app", action); !strings.Contains(got, want) {
			t.Fatalf("impact %s = %q", action, got)
		}
	}
}

const atcComposeOK = `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx"}}}'
  ;;
*" ps --all --format json"*)
  printf '%s\n' '{"Service":"web","State":"running","Health":""}'
  ;;
"ps -a --format "*)
  exit 0
  ;;
*)
  exit 0
  ;;
esac
`

func TestATCPerformProjectAction(t *testing.T) {
	atcSetupDocker(t, atcComposeOK)
	if status, err := performProjectAction("Bad Name", "start"); status != http.StatusBadRequest || err == nil {
		t.Fatalf("invalid name = %d, %v", status, err)
	}
	if status, err := performProjectAction("ghost", "start"); status != http.StatusNotFound || err == nil {
		t.Fatalf("missing project = %d, %v", status, err)
	}
	if err := saveProject("app", "services:\n  web:\n    image: nginx\n"); err != nil {
		t.Fatal(err)
	}
	if status, err := performProjectAction("app", "bogus"); status != http.StatusBadRequest || err == nil {
		t.Fatalf("unsupported action = %d, %v", status, err)
	}
	if status, err := performProjectAction("app", "start"); status != http.StatusOK || err != nil {
		t.Fatalf("start = %d, %v", status, err)
	}
	if status, err := performProjectAction("app", "rollback"); status != http.StatusConflict || err == nil {
		t.Fatalf("rollback without previous = %d, %v", status, err)
	}
	if err := saveProject("app", "services:\n  web:\n    image: nginx:2\n"); err != nil {
		t.Fatal(err)
	}
	if status, err := performProjectAction("app", "rollback"); status != http.StatusOK || err != nil {
		t.Fatalf("rollback = %d, %v", status, err)
	}
	if status, err := performProjectAction("app", "update"); status != http.StatusOK || err != nil {
		t.Fatalf("update = %d, %v", status, err)
	}
}

func TestATCPerformProjectActionErrors(t *testing.T) {
	// Failing up command leaves rollback compensation also failing.
	atcSetupDocker(t, `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx"}}}'
  ;;
*" up"*)
  echo "up failed" >&2
  exit 1
  ;;
*" start"*)
  echo "start failed" >&2
  exit 1
  ;;
*" ps --all --format json"*)
  printf '%s\n' '{"Service":"web","State":"running","Health":""}'
  ;;
*) exit 0 ;;
esac
`)
	if err := saveProject("app", "services:\n  web:\n    image: nginx\n"); err != nil {
		t.Fatal(err)
	}
	if err := saveProject("app", "services:\n  web:\n    image: nginx:2\n"); err != nil {
		t.Fatal(err)
	}
	status, err := performProjectAction("app", "rollback")
	if status != http.StatusInternalServerError || err == nil || !strings.Contains(err.Error(), "恢复当前版本失败") {
		t.Fatalf("rollback failure = %d, %v", status, err)
	}
	// start action run failure.
	status, err = performProjectAction("app", "start")
	if status != http.StatusInternalServerError || err == nil {
		t.Fatalf("start failure = %d, %v", status, err)
	}
}

func TestATCPerformProjectActionRollbackRestore(t *testing.T) {
	dataDir := t.TempDir()
	marker := filepath.Join(dataDir, "up-once")
	t.Setenv("DOCKDOG_DATA_DIR", dataDir)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	bin := t.TempDir()
	body := fmt.Sprintf(`case "$*" in
*"config --format json"*)
  printf '%%s\n' '{"services":{"web":{"image":"nginx"}}}'
  ;;
*" up"*)
  if [ ! -f %s ]; then touch %s; echo boom; exit 1; fi
  exit 0
  ;;
*" ps --all --format json"*)
  printf '%%s\n' '{"Service":"web","State":"running","Health":""}'
  ;;
*) exit 0 ;;
esac
`, marker, marker)
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n" + body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := saveProject("app", "services:\n  web:\n    image: nginx\n"); err != nil {
		t.Fatal(err)
	}
	if err := saveProject("app", "services:\n  web:\n    image: nginx:2\n"); err != nil {
		t.Fatal(err)
	}
	status, err := performProjectAction("app", "rollback")
	if status != http.StatusInternalServerError || err == nil || strings.Contains(err.Error(), "恢复当前版本失败") {
		t.Fatalf("rollback restore = %d, %v", status, err)
	}
}

func TestATCDeploymentHelpers(t *testing.T) {
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "not-a-number")
	if got := deploymentWaitSeconds(); got != 180 {
		t.Fatalf("invalid env wait = %d", got)
	}
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "  ")
	if got := deploymentWaitSeconds(); got != 180 {
		t.Fatalf("blank env wait = %d", got)
	}
	if got := urlHost(context.Background()); got == "" {
		t.Fatal("urlHost empty")
	}
	for input, want := range map[string]string{
		"":                 "",
		"[]":               "nas",
		":80":              "nas",
		"  nas.local  ":    "nas.local",
		"fe80::1%eth0":     "nas",
		"bad\x01host":      "nas",
		"[::1]":            "[::1]",
	} {
		got := urlHostFrom(input)
		if input == "" {
			if got == "" {
				t.Fatal("empty hostname fallback returned empty")
			}
			continue
		}
		if got != want {
			t.Fatalf("urlHostFrom(%q) = %q, want %q", input, got, want)
		}
	}
	for input, want := range map[any]string{
		json.Number("443"): "443",
		json.Number("0"):   "",
		json.Number("x"):   "",
		float64(80.5):      "",
		float64(0):         "",
		float64(70000):     "",
		"-1":               "",
		" 0":               "",
	} {
		if got := publishedPort(input); got != want {
			t.Fatalf("publishedPort(%v) = %q, want %q", input, got, want)
		}
	}
	if got := composeAccessURLs("Bad Name", "services: {}", "", "", context.Background()); len(got) != 0 {
		t.Fatalf("invalid compose URL = %v", got)
	}
	if got := composeAccessURLs("app", "  ", "", "", context.Background()); len(got) != 0 {
		t.Fatalf("empty compose URL = %v", got)
	}
	normalized := []byte(`{"services":{"web":{"ports":[{"target":80,"published":"8080","protocol":"UDP"},{"target":80,"published":"bad"}]}}}`)
	if got := normalizedAccessURLs(normalized, context.Background()); len(got) != 0 {
		t.Fatalf("non-tcp/bad port URLs = %v", got)
	}
	if got := projectAccessURLs("ghost", context.Background()); len(got) != 0 {
		t.Fatalf("missing project URLs = %v", got)
	}
}

func TestATCProjectAccessURLsSuccess(t *testing.T) {
	atcSetupDocker(t, `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx","ports":[{"target":80,"published":"8080","protocol":"tcp"}]}}}'
  ;;
*) exit 0 ;;
esac
`)
	if err := saveProject("proj", "services:\n  web:\n    image: nginx\n"); err != nil {
		t.Fatal(err)
	}
	urls := projectAccessURLs("proj", context.Background())
	if len(urls) != 1 || !strings.HasSuffix(urls[0], ":8080") {
		t.Fatalf("project access urls = %v", urls)
	}
}

func TestATCWaitForDeployment(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	ctx := context.Background()
	if _, err := waitForDeployment(ctx, "missing", time.Second); err == nil {
		t.Fatal("missing job did not error")
	}
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, item := range []job{
		{ID: "ok", Kind: "compose-deploy", Status: "succeeded", CreatedAt: now, UpdatedAt: now},
		{ID: "failed", Kind: "compose-deploy", Status: "failed", CreatedAt: now, UpdatedAt: now},
		{ID: "running-timeout", Kind: "compose-deploy", Status: "running", CreatedAt: now, UpdatedAt: now},
		{ID: "running-cancel", Kind: "compose-deploy", Status: "running", CreatedAt: now, UpdatedAt: now},
	} {
		item := item
		if err := insertJob(db, &item); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := waitForDeployment(ctx, "ok", time.Second); err != nil || got.Status != "succeeded" {
		t.Fatalf("wait ok = %+v, %v", got, err)
	}
	if got, err := waitForDeployment(ctx, "failed", time.Second); err != nil || got.Status != "failed" {
		t.Fatalf("wait failed = %+v, %v", got, err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := waitForDeployment(cancelCtx, "running-cancel", 5*time.Second); err != nil || got.Status != "running" {
		t.Fatalf("wait cancel = %+v, %v", got, err)
	}
	if got, err := waitForDeployment(ctx, "running-timeout", 20*time.Millisecond); err != nil || got.Status != "running" {
		t.Fatalf("wait timeout = %+v, %v", got, err)
	}
}

const atcReadDockerBody = `case "$*" in
"version --format "*)
  printf '24.0.1\n'
  ;;
"ps -a --format "*)
  printf '%s\n' '{"ID":"abcdef123456","Names":"web","Image":"nginx:latest","State":"running","Status":"Up (healthy)","Ports":"0.0.0.0:8080->80/tcp","Project":"app"}'
  printf '%s\n' '{"ID":"1234567890ab","Names":"old","Image":"redis:7","State":"exited","Status":"Exited (0)","Ports":"","Project":"app"}'
  printf '%s\n' '{"ID":"fail12345678","Names":"fail","Image":"busybox","State":"running","Status":"Up","Ports":"","Project":"other"}'
  ;;
"ps -a --filter volume="*)
  printf 'cid1\tvolc\tnginx\trunning\tUp\t\n'
  printf 'badline\n'
  ;;
"container inspect fail"*)
  echo 'inspect failed' >&2
  exit 1
  ;;
"container inspect "*)
  printf '%s' '[{"Id":"abcdef123456","Name":"/web","Created":"2026-01-01T00:00:00Z","RestartCount":1,"Config":{"Image":"nginx:latest","Env":["PATH=/bin","DB_PASSWORD=secret"],"Labels":{"a":"b"}},"State":{"Status":"running"},"HostConfig":{"RestartPolicy":{"Name":"unless-stopped"}},"Mounts":[{"Type":"volume","Name":"app-data","Source":"/var/lib/docker/volumes/app-data"},{"Type":"bind","Source":"/host/data","Destination":"/data"}],"NetworkSettings":{"Networks":{"bridge":{}}}}]'
  ;;
"stats --no-stream "*)
  printf '%s\n' '{"Name":"web","CPUPerc":"1.50%","MemUsage":"10MiB / 1GiB","MemPerc":"1.00%"}'
  ;;
"logs --tail "*)
  printf '%15000s' '' | tr ' ' 'x'
  ;;
"images --format "*)
  printf '%s\n' '{"id":"img1","repository":"nginx","tag":"latest","size":"10MB","createdAt":"2026-01-01"}'
  ;;
"volume ls --format "*)
  printf '%s\n' '{"name":"app-data","driver":"local","mountpoint":"/var/lib/docker/volumes/app-data/_data"}'
  ;;
"network ls --format "*)
  printf '%s\n' '{"id":"net1","name":"bridge","driver":"bridge","scope":"local"}'
  ;;
"image inspect "*)
  printf '%s' '[{"Id":"img1","RepoTags":["nginx:latest"],"RepoDigests":["nginx@sha256:abc"],"Size":123,"Created":"2026-01-01","Os":"linux","Architecture":"amd64","Config":{"Labels":{"l":"v"}}}]'
  ;;
"volume inspect "*)
  printf '%s' '[{"Name":"app-data","Driver":"local","Mountpoint":"/mnt","CreatedAt":"2026-01-01","Scope":"local","Labels":{"l":"v"}}]'
  ;;
"network inspect "*)
  printf '%s' '[{"Id":"net1","Name":"bridge","Driver":"bridge","Scope":"local","Internal":false,"Attachable":false,"IPAM":{"Config":[{"Subnet":"172.17.0.0/16"}]},"Labels":{"l":"v"},"Containers":{"cid1":{"Name":"web"}}}]'
  ;;
*)
  exit 1
  ;;
esac
`

func TestATCReadToolsSuccess(t *testing.T) {
	atcSetupDocker(t, atcReadDockerBody)
	if err := saveProject("app", "services:\n  web:\n    image: nginx\n    environment:\n      PASSWORD: secret\n", "PASSWORD=secret", "services: {}"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	statusTool := atcTool(t, "system_status")
	statusResult, err := statusTool.Handler(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	statusMap := statusResult.(map[string]any)
	containers := statusMap["containers"].(map[string]any)
	if containers["containerCount"].(int) != 3 || containers["running"].(int) != 2 {
		t.Fatalf("system status containers = %#v", containers)
	}
	if dockerInfo := statusMap["docker"].(map[string]any); dockerInfo["docker"] != true {
		t.Fatalf("docker info = %#v", dockerInfo)
	}
	if statusMap["projects"].(map[string]any)["managed"].(int) != 1 {
		t.Fatalf("managed projects = %#v", statusMap["projects"])
	}

	listContainersTool := atcTool(t, "list_containers")
	for payload, want := range map[string]int{
		`{}`: 3, `{"status":"running"}`: 2, `{"status":"stopped"}`: 1, `{"status":"all"}`: 3, `{"query":"redis"}`: 1, `{"query":"nomatch"}`: 0,
	} {
		res, err := listContainersTool.Handler(ctx, json.RawMessage(payload))
		if err != nil {
			t.Fatalf("%s: %v", payload, err)
		}
		if got := len(res.(map[string]any)["containers"].([]container)); got != want {
			t.Fatalf("%s: got %d containers, want %d", payload, got, want)
		}
	}

	details, err := atcTool(t, "get_container_details").Handler(ctx, json.RawMessage(`{"container":"web"}`))
	if err != nil {
		t.Fatal(err)
	}
	detail := details.(containerDetails)
	if detail.Name != "web" || detail.RestartPolicy != "unless-stopped" || detail.Labels == nil {
		t.Fatalf("details = %+v", detail)
	}
	if len(detail.Environment) != 2 || !strings.Contains(detail.Environment[1], "[已隐藏]") {
		t.Fatalf("details env = %v", detail.Environment)
	}
	if _, err := atcTool(t, "get_container_details").Handler(ctx, json.RawMessage(`{"container":"nope"}`)); err == nil {
		t.Fatal("missing container details succeeded")
	}
	if _, err := atcTool(t, "get_container_details").Handler(ctx, json.RawMessage(`{"container":"fail"}`)); err == nil {
		t.Fatal("inspect failure ignored")
	}

	stats, err := atcTool(t, "get_container_stats").Handler(ctx, nil)
	if err != nil || len(stats.(map[string]resourceStat)) != 1 {
		t.Fatalf("all stats = %v, %v", stats, err)
	}
	stats, err = atcTool(t, "get_container_stats").Handler(ctx, json.RawMessage(`{"container":"web"}`))
	if err != nil || len(stats.(map[string]resourceStat)) != 1 {
		t.Fatalf("container stats = %v, %v", stats, err)
	}
	if _, err := atcTool(t, "get_container_stats").Handler(ctx, json.RawMessage(`{"container":"nope"}`)); err == nil {
		t.Fatal("missing container stats succeeded")
	}

	logs, err := atcTool(t, "get_container_logs").Handler(ctx, json.RawMessage(`{"container":"web","tail":0}`))
	if err != nil {
		t.Fatal(err)
	}
	logsMap := logs.(map[string]any)
	if logsMap["tail"].(int) != 200 || !strings.Contains(logsMap["logs"].(string), "仅显示末尾") {
		t.Fatalf("logs = %#v", logsMap)
	}
	if _, err := atcTool(t, "get_container_logs").Handler(ctx, json.RawMessage(`{"container":"web","tail":5}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := atcTool(t, "get_container_logs").Handler(ctx, json.RawMessage(`{"container":"nope"}`)); err == nil {
		t.Fatal("missing container logs succeeded")
	}

	projects, err := atcTool(t, "list_projects").Handler(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	projectBytes, err := json.Marshal(projects)
	if err != nil || !strings.Contains(string(projectBytes), `"name":"app"`) {
		t.Fatalf("list projects = %s, %v", projectBytes, err)
	}
	project, err := atcTool(t, "get_project").Handler(ctx, json.RawMessage(`{"name":"app"}`))
	if err != nil {
		t.Fatal(err)
	}
	projectMap := project.(map[string]any)
	if projectMap["redacted"] != true || !strings.Contains(projectMap["yaml"].(string), "[已隐藏]") || projectMap["autoUpdate"] != true {
		t.Fatalf("project = %#v", projectMap)
	}
	if _, err := atcTool(t, "get_project").Handler(ctx, json.RawMessage(`{"name":"ghost"}`)); err == nil {
		t.Fatal("missing project succeeded")
	}

	for _, kind := range []string{"images", "volumes", "networks"} {
		res, err := atcTool(t, "list_resources").Handler(ctx, json.RawMessage(fmt.Sprintf(`{"kind":%q}`, kind)))
		if err != nil {
			t.Fatalf("list %s: %v", kind, err)
		}
		if items := res.(map[string]any)["items"]; items == nil {
			t.Fatalf("list %s items nil", kind)
		}
		res, err = atcTool(t, "get_resource_details").Handler(ctx, json.RawMessage(fmt.Sprintf(`{"kind":%q,"reference":"ref"}`, kind)))
		if err != nil {
			t.Fatalf("details %s: %v", kind, err)
		}
		if res == nil {
			t.Fatalf("details %s nil", kind)
		}
	}
	if _, err := atcTool(t, "list_resources").Handler(ctx, json.RawMessage(`{"kind":"bad"}`)); err == nil {
		t.Fatal("invalid resource kind accepted")
	}
	if _, err := atcTool(t, "get_resource_details").Handler(ctx, json.RawMessage(`{"kind":"bad","reference":"x"}`)); err == nil {
		t.Fatal("invalid resource details kind accepted")
	}
	if _, err := atcTool(t, "lookup_deployment_docs").Handler(ctx, json.RawMessage(`{"project":"bad/"}`)); err == nil {
		t.Fatal("invalid docs request succeeded")
	}
}

func TestATCReadToolsDockerError(t *testing.T) {
	atcSetupDocker(t, "exit 1\n")
	ctx := context.Background()
	status, err := atcTool(t, "system_status").Handler(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	statusMap := status.(map[string]any)
	if statusMap["docker"].(map[string]any)["docker"] != false {
		t.Fatalf("docker should be false: %#v", statusMap["docker"])
	}
	if statusMap["containers"].(map[string]any)["error"] == nil {
		t.Fatalf("container error missing: %#v", statusMap["containers"])
	}
	if _, err := atcTool(t, "list_containers").Handler(ctx, nil); err == nil {
		t.Fatal("list_containers error ignored")
	}
	if _, err := atcTool(t, "get_container_details").Handler(ctx, json.RawMessage(`{"container":"web"}`)); err == nil {
		t.Fatal("container details docker error ignored")
	}
	if _, err := atcTool(t, "get_container_stats").Handler(ctx, nil); err == nil {
		t.Fatal("stats docker error ignored")
	}
	if _, err := atcTool(t, "get_container_stats").Handler(ctx, json.RawMessage(`{"container":"web"}`)); err == nil {
		t.Fatal("stats ref docker error ignored")
	}
	if _, err := atcTool(t, "get_container_logs").Handler(ctx, json.RawMessage(`{"container":"web"}`)); err == nil {
		t.Fatal("logs docker error ignored")
	}
	for _, kind := range []string{"images", "volumes", "networks"} {
		if _, err := atcTool(t, "list_resources").Handler(ctx, json.RawMessage(fmt.Sprintf(`{"kind":%q}`, kind))); err == nil {
			t.Fatalf("list %s docker error ignored", kind)
		}
		if _, err := atcTool(t, "get_resource_details").Handler(ctx, json.RawMessage(fmt.Sprintf(`{"kind":%q,"reference":"ref"}`, kind))); err == nil {
			t.Fatalf("details %s docker error ignored", kind)
		}
	}
	if _, err := atcTool(t, "list_ports").Handler(ctx, nil); err == nil {
		t.Fatal("list_ports docker error ignored")
	}
	if _, err := atcTool(t, "list_backups").Handler(ctx, json.RawMessage(`{"project":"app"}`)); err == nil {
		t.Fatal("list_backups docker error ignored")
	}
}

func TestATCListProjectsDatabaseError(t *testing.T) {
	atcSetupDocker(t, "exit 1\n")
	atcSetupBrokenDataDir(t)
	if _, err := atcTool(t, "list_projects").Handler(context.Background(), nil); err == nil {
		t.Fatal("list_projects database error ignored")
	}
	if _, err := atcTool(t, "list_jobs").Handler(context.Background(), nil); err == nil {
		t.Fatal("list_jobs database error ignored")
	}
	if _, err := atcTool(t, "list_backups").Handler(context.Background(), nil); err == nil {
		t.Fatal("list_backups database error ignored")
	}
	if _, err := atcTool(t, "list_ports").Handler(context.Background(), nil); err == nil {
		t.Fatal("list_ports database error ignored")
	}
}

func TestATCListResourcesParseError(t *testing.T) {
	atcSetupDocker(t, `case "$*" in
"images --format "*) printf 'not-json\n' ;;
"volume ls --format "*) printf 'not-json\n' ;;
"network ls --format "*) printf 'not-json\n' ;;
*) exit 1 ;;
esac
`)
	ctx := context.Background()
	for _, kind := range []string{"images", "volumes", "networks"} {
		if _, err := atcTool(t, "list_resources").Handler(ctx, json.RawMessage(fmt.Sprintf(`{"kind":%q}`, kind))); err == nil {
			t.Fatalf("list %s parse error ignored", kind)
		}
	}
}

func TestATCListBackupsCoverage(t *testing.T) {
	dataDir := atcSetupDocker(t, atcReadDockerBody)
	ctx := context.Background()
	if _, err := atcTool(t, "list_backups").Handler(ctx, json.RawMessage(`{"project":"Bad Name"}`)); err == nil {
		t.Fatal("invalid project name accepted")
	}
	for index, item := range []volumeBackup{
		{ID: "a", Kind: "volume", Volume: "app-data", CreatedAt: time.Unix(3, 0)},
		{ID: "b", Kind: "bind", Volume: "/host/data", CreatedAt: time.Unix(2, 0)},
		{ID: "c", Kind: "volume", Volume: "other", CreatedAt: time.Unix(1, 0)},
	} {
		if err := insertVolumeBackup(item); err != nil {
			t.Fatal(index, err)
		}
	}
	res, err := atcTool(t, "list_backups").Handler(ctx, json.RawMessage(`{"project":"app"}`))
	if err != nil {
		t.Fatal(err)
	}
	items := res.(map[string]any)["backups"].([]volumeBackup)
	if len(items) != 2 || items[0].ID != "a" || items[1].ID != "b" {
		t.Fatalf("project backups = %+v", items)
	}
	res, err = atcTool(t, "list_backups").Handler(ctx, json.RawMessage(`{"project":"app","target":"app-data","limit":1}`))
	if err != nil {
		t.Fatal(err)
	}
	items = res.(map[string]any)["backups"].([]volumeBackup)
	if len(items) != 1 || items[0].ID != "a" {
		t.Fatalf("filtered backups = %+v", items)
	}
	_ = dataDir
	// inspect error for project container.
	atcSetupDocker(t, `case "$*" in
"ps -a --format "*)
  printf '%s\n' '{"ID":"cid","Names":"c","Image":"i","State":"running","Status":"Up","Ports":"","Project":"app"}'
  ;;
"container inspect "*) exit 1 ;;
*) exit 1 ;;
esac
`)
	if _, err := atcTool(t, "list_backups").Handler(ctx, json.RawMessage(`{"project":"app"}`)); err == nil {
		t.Fatal("inspect error ignored in list_backups")
	}
}

func TestATCListPortsTruncation(t *testing.T) {
	bindings := make([]string, 0, 221)
	for port := 20000; port < 20221; port++ {
		bindings = append(bindings, fmt.Sprintf("0.0.0.0:%d->%d/tcp", port, port))
	}
	ports := strings.Join(bindings, ", ")
	line := fmt.Sprintf(`{"ID":"cid","Names":"many","Image":"i","State":"running","Status":"Up","Ports":%q,"Project":""}`, ports)
	body := fmt.Sprintf(`case "$*" in
"ps -a --format "*)
  printf '%%s\n' %s
  ;;
*) exit 1 ;;
esac
`, atcShellQuote(line))
	atcSetupDocker(t, body)
	res, err := atcTool(t, "list_ports").Handler(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	result := res.(map[string]any)
	if result["total"].(int) <= 200 || len(result["ports"].([]managedPort)) != 200 {
		t.Fatalf("ports truncation = total %v len %d", result["total"], len(result["ports"].([]managedPort)))
	}
}

func atcShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func TestATCListPortsStateError(t *testing.T) {
	atcSetupDocker(t, "exit 1\n")
	if err := putAppState("port-manager", "{bad"); err != nil {
		t.Fatal(err)
	}
	if _, err := atcTool(t, "list_ports").Handler(context.Background(), nil); err == nil {
		t.Fatal("corrupt port state accepted")
	}
}

func TestATCToolsLauncher(t *testing.T) {
	atcSetupDocker(t, "exit 1\n")
	ctx := context.Background()
	res, err := atcTool(t, "list_launcher_apps").Handler(ctx, nil)
	if err != nil || len(res.(map[string]any)["apps"].([]publishedApp)) != 0 {
		t.Fatalf("initial apps = %v, %v", res, err)
	}
	publish := atcTool(t, "publish_launcher_app")
	if _, err := publish.Inspect(ctx, json.RawMessage(`{"name":"Music","url":"ftp://bad"}`)); err == nil {
		t.Fatal("invalid launcher url accepted")
	}
	if _, err := publish.Handler(ctx, json.RawMessage(`{"name":"","url":"http://nas.local"}`)); err == nil {
		t.Fatal("empty launcher name accepted")
	}
	preview, err := publish.Inspect(ctx, json.RawMessage(`{"name":"Music","url":"http://nas.local:8002"}`))
	if err != nil {
		t.Fatal(err)
	}
	if preview.(publishedApp).Name != "Music" {
		t.Fatalf("preview app = %+v", preview)
	}
	created, err := publish.Handler(ctx, json.RawMessage(`{"name":"Music","url":"http://nas.local:8002"}`))
	if err != nil {
		t.Fatal(err)
	}
	app := created.(publishedApp)
	update := atcTool(t, "update_launcher_app")
	if _, err := update.Inspect(ctx, json.RawMessage(fmt.Sprintf(`{"id":%q,"group":"音乐"}`, app.ID))); err != nil {
		t.Fatal(err)
	}
	if _, err := update.Handler(ctx, json.RawMessage(fmt.Sprintf(`{"id":%q,"group":"音乐"}`, app.ID))); err != nil {
		t.Fatal(err)
	}
	if _, err := update.Handler(ctx, json.RawMessage(`{"id":"missing","group":"x"}`)); err == nil {
		t.Fatal("missing launcher update accepted")
	}
	del := atcTool(t, "delete_launcher_app")
	if _, err := del.Inspect(ctx, json.RawMessage(fmt.Sprintf(`{"id":%q}`, app.ID))); err != nil {
		t.Fatal(err)
	}
	if _, err := del.Handler(ctx, json.RawMessage(fmt.Sprintf(`{"id":%q}`, app.ID))); err != nil {
		t.Fatal(err)
	}
	if err := putAppState("launcher-publications", "{bad"); err != nil {
		t.Fatal(err)
	}
	if _, err := atcTool(t, "list_launcher_apps").Handler(ctx, nil); err == nil {
		t.Fatal("corrupt launcher state accepted")
	}
}

func TestATCToolsAutomation(t *testing.T) {
	atcSetupDocker(t, atcReadDockerBody)
	previous := automationSnapshot()
	t.Cleanup(func() {
		automationMu.Lock()
		automation = previous
		automationMu.Unlock()
	})
	automationMu.Lock()
	automation = automationState{Tasks: []scheduledTask{}}
	automationMu.Unlock()
	ctx := context.Background()
	backupDir := t.TempDir()

	create := atcTool(t, "create_automation_task")
	if _, err := create.Inspect(ctx, json.RawMessage("{")); err == nil {
		t.Fatal("invalid task JSON accepted by inspect")
	}
	if _, err := create.Inspect(ctx, json.RawMessage(`{"name":"Update","type":"image-update","targets":["missing"],"enabled":true,"intervalMinutes":60}`)); err == nil {
		t.Fatal("missing project target accepted by inspect")
	}
	validPayload := atcJSON(t, map[string]any{
		"name": "Backup", "type": "directory-backup", "targets": []string{backupDir},
		"enabled": true, "intervalMinutes": 60,
	})
	if _, err := create.Inspect(ctx, validPayload); err != nil {
		t.Fatalf("valid create inspect: %v", err)
	}
	if _, err := create.Handler(ctx, json.RawMessage("{")); err == nil {
		t.Fatal("invalid task JSON accepted by handler")
	}
	if _, err := create.Handler(ctx, json.RawMessage(`{"name":"Update","type":"image-update","targets":["missing"],"enabled":true,"intervalMinutes":60}`)); err == nil {
		t.Fatal("missing project target accepted by handler")
	}
	saved, err := create.Handler(ctx, validPayload)
	if err != nil {
		t.Fatal(err)
	}
	task := saved.(scheduledTask)
	if task.ID == "" || len(automationSnapshot().Tasks) != 1 {
		t.Fatalf("saved task = %+v", task)
	}

	update := atcTool(t, "update_automation_task")
	updPayload := atcJSON(t, map[string]any{"id": task.ID, "enabled": false, "name": "Backup2"})
	if _, err := update.Inspect(ctx, updPayload); err != nil {
		t.Fatalf("update inspect: %v", err)
	}
	if _, err := update.Handler(ctx, updPayload); err != nil {
		t.Fatalf("update handler: %v", err)
	}
	if _, err := update.Handler(ctx, json.RawMessage(`{"id":"missing","enabled":false}`)); err == nil {
		t.Fatal("missing task update succeeded")
	}
	res, err := atcTool(t, "list_automation").Handler(ctx, nil)
	if err != nil || len(res.(map[string]any)["tasks"].([]scheduledTask)) != 1 {
		t.Fatalf("list automation = %v, %v", res, err)
	}
	del := atcTool(t, "delete_automation_task")
	delPayload := atcJSON(t, map[string]any{"id": task.ID})
	if _, err := del.Inspect(ctx, delPayload); err != nil {
		t.Fatalf("delete inspect: %v", err)
	}
	if _, err := del.Handler(ctx, delPayload); err != nil {
		t.Fatalf("delete handler: %v", err)
	}
	if len(automationSnapshot().Tasks) != 0 {
		t.Fatal("task not deleted")
	}
	if _, err := del.Handler(ctx, delPayload); err == nil {
		t.Fatal("missing task delete succeeded")
	}
}

func TestATCToolsSetProjectAutoUpdate(t *testing.T) {
	atcSetupDocker(t, "exit 1\n")
	updaterMu.Lock()
	prevSettings := updater.Settings
	updaterMu.Unlock()
	t.Cleanup(func() {
		updaterMu.Lock()
		updater.Settings = prevSettings
		updaterMu.Unlock()
	})
	if err := saveProject("autoapp", "services: {}"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	tool := atcTool(t, "set_project_auto_update")
	if _, err := tool.Inspect(ctx, json.RawMessage(`{"name":"missing","enabled":true}`)); err == nil {
		t.Fatal("missing project inspect accepted")
	}
	if _, err := tool.Inspect(ctx, json.RawMessage(`{"name":"autoapp","enabled":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"autoapp","enabled":false}`)); err != nil {
		t.Fatal(err)
	}
	projects, err := listProjects()
	if err != nil || len(projects) != 1 || projects[0].AutoUpdate {
		t.Fatalf("auto update disabled = %+v, %v", projects, err)
	}
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"autoapp","enabled":true}`)); err != nil {
		t.Fatal(err)
	}
	projects, err = listProjects()
	if err != nil || len(projects) != 1 || !projects[0].AutoUpdate {
		t.Fatalf("auto update enabled = %+v, %v", projects, err)
	}
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"missing","enabled":true}`)); err == nil {
		t.Fatal("missing project handler accepted")
	}
}

const atcDeployConfigPorts = `{"services":{"web":{"image":"nginx","ports":[{"target":80,"published":"8080","protocol":"tcp"}]}}}`

func TestATCToolsJobsAndGetJob(t *testing.T) {
	atcSetupDocker(t, `case "$*" in
*"config --format json"*)
  printf '%s\n' '`+atcDeployConfigPorts+`'
  ;;
*) exit 0 ;;
esac
`)
	if err := saveProject("proj", "services:\n  web:\n    image: nginx\n"); err != nil {
		t.Fatal(err)
	}
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for index, item := range []job{
		{ID: "job-fail", Kind: "compose-deploy", Project: "proj", Status: "failed", Step: "失败", Logs: strings.Repeat("L", 9000), Error: "boom"},
		{ID: "job-ok", Kind: "compose-deploy", Project: "proj", Status: "succeeded", Step: "完成", Logs: "done"},
		{ID: "job-ghost", Kind: "compose-deploy", Project: "ghost", Status: "succeeded", Step: "完成"},
		{ID: "job-noproj", Kind: "compose-deploy", Status: "succeeded", Step: "完成"},
	} {
		item := item
		item.CreatedAt = now.Add(time.Duration(index) * time.Second)
		item.UpdatedAt = item.CreatedAt
		if err := insertJob(db, &item); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	res, err := atcTool(t, "list_jobs").Handler(ctx, json.RawMessage(`{"project":"proj","limit":10}`))
	if err != nil {
		t.Fatal(err)
	}
	jobs := res.(map[string]any)["jobs"].([]job)
	if len(jobs) != 2 || jobs[0].ID != "job-ok" {
		t.Fatalf("list jobs = %+v", jobs)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := atcTool(t, "list_jobs").Handler(cancelCtx, nil); err == nil {
		t.Fatal("canceled list_jobs succeeded")
	}
	if _, err := atcTool(t, "get_job").Handler(ctx, json.RawMessage(`{"jobId":"missing"}`)); err == nil {
		t.Fatal("missing job succeeded")
	}
	failed, err := atcTool(t, "get_job").Handler(ctx, json.RawMessage(`{"jobId":"job-fail"}`))
	if err != nil {
		t.Fatal(err)
	}
	failedMap := failed.(map[string]any)
	if failedMap["error"] != "boom" || !strings.Contains(failedMap["logs"].(string), "仅显示末尾") {
		t.Fatalf("failed job = %#v", failedMap)
	}
	okRes, err := atcTool(t, "get_job").Handler(ctx, json.RawMessage(`{"jobId":"job-ok"}`))
	if err != nil {
		t.Fatal(err)
	}
	if urls, found := okRes.(map[string]any)["accessUrls"]; !found || len(urls.([]string)) != 1 {
		t.Fatalf("job access urls = %#v", okRes)
	}
	for _, id := range []string{"job-ghost", "job-noproj"} {
		res, err := atcTool(t, "get_job").Handler(ctx, json.RawMessage(fmt.Sprintf(`{"jobId":%q}`, id)))
		if err != nil {
			t.Fatal(err)
		}
		if _, found := res.(map[string]any)["accessUrls"]; found {
			t.Fatalf("%s unexpected accessUrls: %#v", id, res)
		}
	}
}

func TestATCPreflightComposeTool(t *testing.T) {
	ctx := context.Background()
	tool := atcTool(t, "preflight_compose")
	if _, err := tool.Handler(ctx, json.RawMessage("{")); err == nil {
		t.Fatal("invalid JSON preflight accepted")
	}
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"Bad Name","yaml":"services: {}"}`)); err == nil {
		t.Fatal("invalid name preflight accepted")
	}
	atcSetupDocker(t, "exit 1\n")
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"app","yaml":"services: {}"}`)); err == nil {
		t.Fatal("docker failure accepted in preflight")
	}
	atcSetupDocker(t, `case "$*" in
*"config --format json"*)
  printf '%s\n' '`+atcDeployConfigPorts+`'
  ;;
*" ps "*|"ps "*)
  exit 0
  ;;
*) exit 0 ;;
esac
`)
	res, err := tool.Handler(ctx, json.RawMessage(`{"name":"app","yaml":"services: {}\n"}`))
	if err != nil {
		t.Fatal(err)
	}
	result := res.(map[string]any)
	if result["name"] != "app" || len(result["accessUrls"].([]string)) != 1 {
		t.Fatalf("preflight result = %#v", result)
	}
}

func TestATCDeployProjectInspect(t *testing.T) {
	ctx := context.Background()
	tool := atcTool(t, "deploy_project")
	if _, err := tool.Inspect(ctx, json.RawMessage("{")); err == nil {
		t.Fatal("invalid JSON deploy inspect accepted")
	}
	atcSetupDocker(t, "exit 1\n")
	if _, err := tool.Inspect(ctx, json.RawMessage(`{"name":"app","yaml":"services: {}"}`)); err == nil {
		t.Fatal("docker failure deploy inspect accepted")
	}
	riskyScript := `case "$*" in
*"config --format json"*) printf '%s\n' '{"services":{"web":{"image":"nginx","privileged":true}}}' ;;
*) exit 0 ;;
esac
`
	atcSetupDocker(t, riskyScript)
	if _, err := tool.Inspect(ctx, json.RawMessage(`{"name":"app","yaml":"services: {}"}`)); err == nil || !strings.Contains(err.Error(), "高风险") {
		t.Fatalf("risky inspect error = %v", err)
	}
	conflictScript := `case "$*" in
*"config --format json"*)
  printf '%s\n' '` + atcDeployConfigPorts + `'
  ;;
*"label=com.docker.compose.project="*)
  exit 0
  ;;
*"ps -a --format "*)
  printf '%s\n' '{"ID":"other","Names":"other","Image":"nginx","State":"running","Status":"Up","Ports":"0.0.0.0:8080->80/tcp","Project":"other"}'
  ;;
*) exit 0 ;;
esac
`
	atcSetupDocker(t, conflictScript)
	if _, err := tool.Inspect(ctx, json.RawMessage(`{"name":"app","yaml":"services: {}"}`)); err == nil || !strings.Contains(err.Error(), "端口已被占用") {
		t.Fatalf("port conflict inspect error = %v", err)
	}
	existsScript := `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx"}}}'
  ;;
*) exit 0 ;;
esac
`
	atcSetupDocker(t, existsScript)
	if err := saveProject("existing", "services: {}"); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Inspect(ctx, json.RawMessage(`{"name":"existing","yaml":"services: {}"}`)); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("existing project inspect error = %v", err)
	}
	res, err := tool.Inspect(ctx, json.RawMessage(`{"name":"existing","yaml":"services: {}","replace":true}`))
	if err != nil {
		t.Fatal(err)
	}
	preview := res.(map[string]any)
	if preview["projectExists"] != true || preview["replace"] != true {
		t.Fatalf("replace preview = %#v", preview)
	}
}

func TestATCDeployProjectHandlerErrors(t *testing.T) {
	ctx := context.Background()
	tool := atcTool(t, "deploy_project")
	if _, err := tool.Handler(ctx, json.RawMessage("{")); err == nil {
		t.Fatal("invalid JSON deploy accepted")
	}
	atcSetupDocker(t, `case "$*" in
*"config --format json"*) printf '%s\n' '{"services":{"web":{"image":"nginx","privileged":true}}}' ;;
*) exit 0 ;;
esac
`)
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"app","yaml":"services: {}"}`)); err == nil {
		t.Fatal("risky deploy accepted")
	}
}

func TestATCDeployProjectHandlerSuccessAndFailure(t *testing.T) {
	ctx := context.Background()
	t.Setenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS", "10")
	tool := atcTool(t, "deploy_project")

	successScript := `case "$*" in
*"config --format json"*)
  printf '%s\n' '` + atcDeployConfigPorts + `'
  ;;
*" ps --all --format json"*)
  printf '%s\n' '{"Service":"web","State":"running","Health":""}'
  ;;
*"label=com.docker.compose.project="*)
  exit 0
  ;;
*"ps -a --format "*)
  exit 0
  ;;
*" up"*)
  exit 0
  ;;
*) exit 0 ;;
esac
`
	atcSetupDocker(t, successScript)
	res, err := tool.Handler(ctx, json.RawMessage(`{"name":"app","yaml":"services: {}"}`))
	if err != nil {
		t.Fatalf("deploy success: %v", err)
	}
	result := res.(map[string]any)
	if result["ok"] != true || len(result["accessUrls"].([]string)) != 1 {
		t.Fatalf("deploy success result = %#v", result)
	}

	noPortsScript := `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx"}}}'
  ;;
*" ps --all --format json"*)
  printf '%s\n' '{"Service":"web","State":"running","Health":""}'
  ;;
*"label=com.docker.compose.project="*)
  exit 0
  ;;
*"ps -a --format "*)
  exit 0
  ;;
*) exit 0 ;;
esac
`
	atcSetupDocker(t, noPortsScript)
	res, err = tool.Handler(ctx, json.RawMessage(`{"name":"noports","yaml":"services: {}"}`))
	if err != nil {
		t.Fatalf("deploy no ports: %v", err)
	}
	if res.(map[string]any)["note"] == nil {
		t.Fatalf("deploy no ports missing note: %#v", res)
	}

	failLogsScript := `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx"}}}'
  ;;
*" up"*)
  echo "boom failure log"
  exit 1
  ;;
*) exit 0 ;;
esac
`
	atcSetupDocker(t, failLogsScript)
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"failwithlogs","yaml":"services: {}"}`)); err == nil || !strings.Contains(err.Error(), "日志末尾") {
		t.Fatalf("deploy failure with logs error = %v", err)
	}

	failSilentScript := `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx"}}}'
  ;;
*" up"*)
  exit 1
  ;;
*) exit 0 ;;
esac
`
	atcSetupDocker(t, failSilentScript)
	if _, err := tool.Handler(ctx, json.RawMessage(`{"name":"failsilent","yaml":"services: {}"}`)); err == nil || strings.Contains(err.Error(), "日志末尾") || !strings.Contains(err.Error(), "部署失败") {
		t.Fatalf("deploy silent failure error = %v", err)
	}
}

func TestATCManageProjectAndContainerTools(t *testing.T) {
	dataDir := atcSetupDocker(t, `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx"}}}'
  ;;
*" ps --all --format json"*)
  printf '%s\n' '{"Service":"web","State":"running","Health":""}'
  ;;
"ps -a --format "*)
  printf '%s\n' '{"ID":"abcdef123456","Names":"web","Image":"nginx","State":"running","Status":"Up","Ports":"","Project":"app"}'
  ;;
"container inspect "*)
  printf '%s' '[{"Id":"abcdef123456","Name":"/web","Config":{"Image":"nginx"},"State":{"Status":"running"}}]'
  ;;
" volume inspect "*|" volume "*)
  [ "$1 $2" = "volume inspect" ] && printf '%s' '[{"Name":"vol1","Driver":"local"}]'
  ;;
*) exit 0 ;;
esac
`)
	ctx := context.Background()
	if err := saveProject("app", "services:\n  web:\n    image: nginx\n"); err != nil {
		t.Fatal(err)
	}
	manage := atcTool(t, "manage_project")
	if _, err := manage.Inspect(ctx, json.RawMessage(`{"name":"missing","action":"start"}`)); err == nil {
		t.Fatal("missing project inspect accepted")
	}
	preview, err := manage.Inspect(ctx, json.RawMessage(`{"name":"app","action":"start"}`))
	if err != nil || preview.(map[string]any)["impact"] == "" {
		t.Fatalf("manage preview = %v, %v", preview, err)
	}
	res, err := manage.Handler(ctx, json.RawMessage(`{"name":"app","action":"start"}`))
	if err != nil || res.(map[string]any)["ok"] != true {
		t.Fatalf("manage handler = %v, %v", res, err)
	}
	if _, err := manage.Handler(ctx, json.RawMessage(`{"name":"app","action":"bogus"}`)); err == nil {
		t.Fatal("unsupported action accepted")
	}

	remove := atcTool(t, "remove_project")
	if _, err := remove.Inspect(ctx, json.RawMessage(`{"name":"missing"}`)); err == nil {
		t.Fatal("missing remove inspect accepted")
	}
	removePreview, err := remove.Inspect(ctx, json.RawMessage(`{"name":"app","removeVolumes":true}`))
	if err != nil || removePreview.(map[string]any)["removeVolumes"] != true {
		t.Fatalf("remove preview = %v, %v", removePreview, err)
	}
	if extra, ok := removePreview.(map[string]any)["declaredVolumes"]; ok {
		t.Fatalf("unexpected declared volumes: %v", extra)
	}
	removeRes, err := remove.Handler(ctx, json.RawMessage(`{"name":"app"}`))
	if err != nil || removeRes.(map[string]any)["removed"] != true {
		t.Fatalf("remove handler = %v, %v", removeRes, err)
	}
	if _, err := remove.Handler(ctx, json.RawMessage(`{"name":"app"}`)); err == nil {
		t.Fatal("removing missing project succeeded")
	}

	// Project with declared volumes to cover declaredVolumes preview.
	volScript := `case "$*" in
*"config --format json"*)
  printf '%s\n' '{"services":{"web":{"image":"nginx"}},"volumes":{"zvol":{},"avol":{}}}'
  ;;
*) exit 0 ;;
esac
`
	atcSetupDocker(t, volScript)
	if err := saveProject("volapp", "services:\n  web:\n    image: nginx\nvolumes:\n  avol: {}\n  zvol: {}\n"); err != nil {
		t.Fatal(err)
	}
	volPreview, err := remove.Inspect(ctx, json.RawMessage(`{"name":"volapp"}`))
	if err != nil {
		t.Fatal(err)
	}
	volumes := volPreview.(map[string]any)["declaredVolumes"].([]string)
	if !slices.Equal(volumes, []string{"avol", "zvol"}) {
		t.Fatalf("declared volumes = %v", volumes)
	}

	atcSetupDocker(t, `case "$*" in
"ps -a --format "*)
  printf '%s\n' '{"ID":"abcdef123456","Names":"web","Image":"nginx","State":"running","Status":"Up","Ports":"","Project":"app"}'
  ;;
"container inspect "*)
  printf '%s' '[{"Id":"abcdef123456","Name":"/web","Config":{"Image":"nginx"},"State":{"Status":"running"}}]'
  ;;
*) exit 0 ;;
esac
`)
	container := atcTool(t, "manage_container")
	if _, err := container.Inspect(ctx, json.RawMessage(`{"container":"bad/name","action":"start"}`)); err == nil {
		t.Fatal("invalid container inspect accepted")
	}
	if _, err := container.Inspect(ctx, json.RawMessage(`{"container":"web","action":"start"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := container.Handler(ctx, json.RawMessage(`{"container":"web","action":"restart"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := container.Handler(ctx, json.RawMessage(`{"container":"web","action":"remove"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := container.Handler(ctx, json.RawMessage(`{"container":"nope","action":"start"}`)); err == nil {
		t.Fatal("missing container action succeeded")
	}
	_ = dataDir
}

func TestATCManageContainerInspectAndActionErrors(t *testing.T) {
	atcSetupDocker(t, `case "$*" in
"ps -a --format "*)
  printf '%s\n' '{"ID":"abcdef123456","Names":"web","Image":"nginx","State":"running","Status":"Up","Ports":"","Project":"app"}'
  printf '%s\n' '{"ID":"fail12345678","Names":"fail","Image":"nginx","State":"running","Status":"Up","Ports":"","Project":"app"}'
  ;;
"container inspect fail"*)
  exit 1
  ;;
"container inspect "*)
  printf '%s' '[{"Id":"abcdef123456","Name":"/web","Config":{"Image":"nginx"},"State":{"Status":"running"}}]'
  ;;
*)
  exit 1
  ;;
esac
`)
	ctx := context.Background()
	container := atcTool(t, "manage_container")
	if _, err := container.Inspect(ctx, json.RawMessage(`{"container":"web","action":"start"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := container.Inspect(ctx, json.RawMessage(`{"container":"fail","action":"start"}`)); err == nil {
		t.Fatal("inspect error ignored")
	}
	if _, err := container.Handler(ctx, json.RawMessage(`{"container":"web","action":"start"}`)); err == nil {
		t.Fatal("failed container action ignored")
	}
}

func TestATCExtraCoverage(t *testing.T) {
	ctx := context.Background()
	values := envTextValues("=x\nNOKEY\nKEY= val \n")
	if _, ok := values[""]; ok || len(values) != 1 || values["KEY"] != "val" {
		t.Fatalf("envTextValues edge = %v", values)
	}
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := saveProject("conflict", "services: {}", "DB_PASSWORD=one\ndb_password=two\n"); err != nil {
		t.Fatal(err)
	}
	reused := reuseDeploySecrets(ctx, json.RawMessage(`{"name":"conflict","replace":true,"environment":"DB_PASSWORD=DOCKDOG_SECRET_DB_PASSWORD\ndb_password=DOCKDOG_SECRET_DB_PASSWORD"}`))
	if len(reused) != 0 {
		t.Fatalf("conflicting saved values reused: %v", reused)
	}
	atcSetupBrokenDataDir(t)
	if got := reuseDeploySecrets(ctx, json.RawMessage(`{"name":"app","replace":true,"environment":"A=DOCKDOG_SECRET_A"}`)); got != nil {
		t.Fatalf("managedProjectExists error reused: %v", got)
	}
	if got := normalizedAccessURLs([]byte("bad"), ctx); len(got) != 0 {
		t.Fatalf("invalid normalized JSON urls = %v", got)
	}
	httpsNorm := []byte(`{"services":{"web":{"ports":[{"target":443,"published":"8443","protocol":"tcp"}]}}}`)
	got := normalizedAccessURLs(httpsNorm, ctx)
	if len(got) != 1 || !strings.HasPrefix(got[0], "https://") {
		t.Fatalf("https normalized urls = %v", got)
	}
	for input, want := range map[string]string{
		"nas.local:3000": "nas.local",
		"a/b":            "nas",
	} {
		if got := urlHostFrom(input); got != want {
			t.Fatalf("urlHostFrom(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestATCExtraToolBranches(t *testing.T) {
	ctx := context.Background()
	var sb strings.Builder
	sb.WriteString("case \"$*\" in\n\"ps -a --format \"*)\n  cat <<'EOF'\n")
	for i := 0; i < 105; i++ {
		sb.WriteString(fmt.Sprintf("{\"ID\":\"id%03d\",\"Names\":\"c%d\",\"Image\":\"img\",\"State\":\"running\",\"Status\":\"Up\",\"Ports\":\"\",\"Project\":\"\"}\n", i, i))
	}
	sb.WriteString("EOF\n  ;;\n*) exit 1 ;;\nesac\n")
	atcSetupDocker(t, sb.String())
	res, err := atcTool(t, "list_containers").Handler(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	result := res.(map[string]any)
	if result["total"].(int) != 105 || len(result["containers"].([]container)) != 100 {
		t.Fatalf("truncated list_containers = total %v len %d", result["total"], len(result["containers"].([]container)))
	}

	atcSetupDocker(t, `case "$*" in
"ps -a --format "*)
  printf '%s\n' '{"ID":"abcdef123456","Names":"web","Image":"nginx","State":"running","Status":"Up","Ports":"","Project":"app"}'
  ;;
"logs --tail "*)
  exit 1
  ;;
*) exit 1 ;;
esac
`)
	if _, err := atcTool(t, "get_container_logs").Handler(ctx, json.RawMessage(`{"container":"web"}`)); err == nil {
		t.Fatal("logs docker error ignored")
	}
}

