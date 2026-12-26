package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestVerifyComposeIgnoresWarningsOnStderr(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := "#!/bin/sh\nprintf 'time=now level=warning\\n' >&2\nprintf '{\"Service\":\"web\",\"State\":\"running\"}\\n'\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := verifyComposeProject("test-app", "compose.yml", []byte(`{"services":{"web":{}}}`)); err != nil {
		t.Fatal(err)
	}
}

func TestDockerProgressCapturesBothStreams(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\nprintf 'pulling\\n'\nprintf 'started\\n' >&2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var progress strings.Builder
	output, err := dockerWithProgress("compose", func(_, chunk string) {
		progress.WriteString(chunk)
	}, "compose", "up", "-d")
	if err != nil || !strings.Contains(progress.String(), "pulling") || !strings.Contains(progress.String(), "started") ||
		string(output) != strings.TrimSpace(progress.String()) {
		t.Fatalf("output = %q, progress = %q, error = %v", output, progress.String(), err)
	}
}

func TestNormalizeComposeSeparatesDockerWarnings(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dockerPath := filepath.Join(dir, "docker")
	if err := os.WriteFile(dockerPath, []byte("#!/bin/sh\nprintf 'time=now level=warning\\n' >&2\nprintf '{\"services\":{}}\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := buildComposePreflight("test-app", "services: {}")
	if err != nil || !result.Valid {
		t.Fatalf("preflight = %+v, %v", result, err)
	}
}

func TestAppRoutesServePageOnRefresh(t *testing.T) {
	handler := appRoutes(fstest.MapFS{
		"index.html":    {Data: []byte("app entry")},
		"assets/app.js": {Data: []byte("app script")},
	})
	for _, path := range []string{"/", "/overview", "/templates", "/compose", "/images", "/volumes", "/networks", "/ports", "/registries", "/updates", "/deploy", "/settings", "/launcher", "/compose/"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "app entry" {
			t.Errorf("%s returned %d %q", path, rec.Code, rec.Body.String())
		}
	}
	for path, status := range map[string]int{"/assets/app.js": http.StatusOK, "/assets/missing.js": http.StatusNotFound, "/missing": http.StatusNotFound} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != status {
			t.Errorf("%s returned %d, want %d", path, rec.Code, status)
		}
	}
}

func TestPortBindingOverlaps(t *testing.T) {
	for _, binding := range []string{"0.0.0.0:8080->80/tcp", "[::]:8081->80/tcp"} {
		if !portBindingOverlaps("8080-8082", binding) {
			t.Fatalf("expected range to overlap binding %q", binding)
		}
	}
	if portBindingOverlaps("8080-8082", "0.0.0.0:8083->80/tcp") {
		t.Fatal("non-overlapping port range was reported as a conflict")
	}
}

func TestContainerPortRangesAndProtocols(t *testing.T) {
	ports := map[string]managedPort{}
	addContainerPorts(container{ID: "id", Name: "media", State: "running", Ports: "0.0.0.0:8096-8098->8096-8098/tcp, [::]:9000->9000/udp"}, ports)
	if len(ports) != 4 || ports["tcp:8096"].Service != "media" || ports["tcp:8098"].Source != "容器" || ports["udp:9000"].Protocol != "udp" {
		t.Fatalf("container port ranges were not expanded: %#v", ports)
	}
	if !portBindingProtocolOverlaps("8097", "tcp", "0.0.0.0:8096-8098->8096-8098/tcp") {
		t.Fatal("TCP port inside a published range should overlap")
	}
	if portBindingProtocolOverlaps("9000", "tcp", "0.0.0.0:9000->9000/udp") {
		t.Fatal("same port on a different protocol should not overlap")
	}
}

func TestScanProcPortsFiltersListenersAndProtocols(t *testing.T) {
	file := filepath.Join(t.TempDir(), "tcp")
	data := "sl local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n" +
		"0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000 1000 0 1\n" +
		"1: 0100007F:1F91 00000000:0000 01 00000000:00000000 00:00000000 00000000 1000 0 2\n"
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	ports := map[string]managedPort{}
	if err := scanProcPorts(file, "tcp", ports); err != nil {
		t.Fatal(err)
	}
	if len(ports) != 1 || ports["tcp:8080"].Source != "主机" {
		t.Fatalf("unexpected proc listeners: %#v", ports)
	}
}

func TestScanProcPortsSourceAndUDPBinding(t *testing.T) {
	file := filepath.Join(t.TempDir(), "udp")
	data := "sl local_address rem_address st tx_queue rx_queue tr tm->when retrnsmt uid timeout inode\n" +
		"0: 00000000:14E9 00000000:0000 07 00000000:00000000 00:00000000 00000000 1000 0 1\n" +
		"1: 00000000:14EA 0100007F:0035 01 00000000:00000000 00:00000000 00000000 1000 0 2\n"
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	ports := map[string]managedPort{}
	if err := scanProcPortsFrom(file, "udp", "容器网络空间", ports); err != nil {
		t.Fatal(err)
	}
	if len(ports) != 1 || ports["udp:5353"].Source != "容器网络空间" {
		t.Fatalf("unexpected UDP listeners: %#v", ports)
	}
}

func TestHostListenerConflictsHonorsProtocolAndOwnedProject(t *testing.T) {
	request := requestedPort{"8080-8082", "tcp"}
	listeners := []managedPort{{Port: 8081, Protocol: "tcp", Source: "主机"}, {Port: 8082, Protocol: "udp", Source: "主机"}}
	containers := []container{{ID: "own", State: "running", Ports: "0.0.0.0:8081->80/tcp"}}
	if !hostListenerConflicts(request, listeners, containers, map[string]bool{}) {
		t.Fatal("unowned host listener should conflict")
	}
	if hostListenerConflicts(request, listeners, containers, map[string]bool{"own": true}) {
		t.Fatal("project's existing published port should not conflict with itself")
	}
	if hostListenerConflicts(requestedPort{"8082", "tcp"}, listeners, nil, map[string]bool{}) {
		t.Fatal("different protocol should not conflict")
	}
}

func TestStoppedContainersDoNotOccupyPublishedPorts(t *testing.T) {
	ports := map[string]managedPort{}
	addContainerPorts(container{ID: "stopped", Name: "old", State: "exited", Ports: "0.0.0.0:8080->80/tcp"}, ports)
	if len(ports) != 0 {
		t.Fatalf("stopped container was counted as bound: %#v", ports)
	}
}

func TestPortManagerStatePersistsAndValidatesRange(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	state, err := loadPortManagerState()
	if err != nil || state.Start != 1 || state.End != 65535 {
		t.Fatalf("unexpected defaults: %#v, %v", state, err)
	}
	state.Start, state.End = 8000, 9000
	state.Notes["tcp:8080"] = "web"
	state.Reservations["udp:5353"] = "discovery"
	if err := savePortManagerState(state); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadPortManagerState()
	if err != nil || loaded.Start != 8000 || loaded.End != 9000 || loaded.Notes["tcp:8080"] != "web" || loaded.Reservations["udp:5353"] != "discovery" {
		t.Fatalf("port state did not round trip: %#v, %v", loaded, err)
	}
}

func TestExpiredPortReservationsAreRemoved(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	state := portManagerState{Start: 1, End: 65535, Notes: map[string]string{}, Reservations: map[string]string{"tcp:8080": "web", "udp:5353": "discovery"}, ReservationExpires: map[string]time.Time{"tcp:8080": time.Now().Add(-time.Minute), "udp:5353": time.Now().Add(time.Hour)}}
	if err := savePortManagerState(state); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadPortManagerState()
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := loaded.Reservations["tcp:8080"]; exists {
		t.Fatal("expired reservation still blocks its port")
	}
	if loaded.Reservations["udp:5353"] != "discovery" {
		t.Fatalf("active reservation was removed: %#v", loaded.Reservations)
	}
}

func TestExpiredPortReservationCleanupPersists(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	state := portManagerState{Start: 1, End: 65535, Notes: map[string]string{}, Reservations: map[string]string{"tcp:8080": "old", "tcp:8081": "keep"}, ReservationExpires: map[string]time.Time{"tcp:8080": time.Now().Add(-time.Minute), "tcp:8081": time.Now().Add(time.Hour)}}
	if err := savePortManagerState(state); err != nil {
		t.Fatal(err)
	}
	if err := cleanupExpiredPortReservations(); err != nil {
		t.Fatal(err)
	}
	value, ok, err := getAppState("port-manager")
	if err != nil || !ok {
		t.Fatalf("read persisted reservation state: %v", err)
	}
	var saved portManagerState
	if err := json.Unmarshal([]byte(value), &saved); err != nil {
		t.Fatal(err)
	}
	if _, exists := saved.Reservations["tcp:8080"]; exists || saved.Reservations["tcp:8081"] != "keep" {
		t.Fatalf("expiration cleanup did not persist atomically: %#v", saved.Reservations)
	}
}

func TestInvalidPortImportLeavesWholeBatchUnchanged(t *testing.T) {
	state := portManagerState{Start: 1, End: 65535, Notes: map[string]string{}, Reservations: map[string]string{"tcp:8080": "existing"}, ReservationExpires: map[string]time.Time{}}
	requests := []portReservationRequest{{Port: 8081, Protocol: "tcp", Owner: "first"}, {Port: 8082, Protocol: "icmp", Owner: "invalid"}}
	if err := applyPortReservations(&state, requests); err == nil {
		t.Fatal("invalid batch was accepted")
	}
	if len(state.Reservations) != 1 || state.Reservations["tcp:8080"] != "existing" || len(state.ReservationExpires) != 0 {
		t.Fatalf("invalid batch partially changed state: %#v", state)
	}
}

func TestAutomationUsesLastAttemptForRetryInterval(t *testing.T) {
	now := time.Now()
	attempt := now.Add(-30 * time.Minute)
	plan := automationTask{enabled: true, interval: time.Hour, lastRun: &attempt}
	if automationTaskDue(plan, now) {
		t.Fatal("retry became due before one full interval")
	}
	if !automationTaskDue(plan, now.Add(31*time.Minute)) {
		t.Fatal("failed task did not become due after the retry interval")
	}
}

func TestPortRangeEndpointRequiresSessionAndRejectsInvalidRange(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "test-password")
	req := httptest.NewRequest(http.MethodPut, "/api/ports/range", strings.NewReader(`{"start":9000,"end":8000}`))
	response := httptest.NewRecorder()
	api(response, req)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated range update returned %d", response.Code)
	}
	token := createSession()
	defer revokeSession(token)
	req = httptest.NewRequest(http.MethodPut, "/api/ports/range", strings.NewReader(`{"start":9000,"end":8000}`))
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	response = httptest.NewRecorder()
	api(response, req)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid range returned %d: %s", response.Code, response.Body.String())
	}
}

func TestReservedPortsConflictWithComposeRequests(t *testing.T) {
	requests := []requestedPort{{"8080-8082", "tcp"}, {"9000", "udp"}}
	reserved := map[string]string{"tcp:8081": "other", "tcp:8082": "web", "udp:9000": "other"}
	conflicts := reservedPortConflicts(requests, reserved, "web")
	if !conflicts["8080-8082"] || !conflicts["9000"] {
		t.Fatalf("wrong reserved-port conflicts: %#v", conflicts)
	}
	if conflicts := reservedPortConflicts([]requestedPort{{"9000", "tcp"}}, reserved, "web"); len(conflicts) != 0 {
		t.Fatalf("different protocol must not conflict: %#v", conflicts)
	}
}

func TestParseComposeStatuses(t *testing.T) {
	statuses, err := parseComposeStatuses([]byte(`[{"Service":"web","State":"running","Health":"healthy"}]`))
	if err != nil || len(statuses) != 1 || statuses[0].Service != "web" || statuses[0].Health != "healthy" {
		t.Fatalf("unexpected Compose statuses: %#v, %v", statuses, err)
	}
	statuses, err = parseComposeStatuses([]byte("{\"Service\":\"db\",\"State\":\"running\"}\n"))
	if err != nil || len(statuses) != 1 || statuses[0].Service != "db" {
		t.Fatalf("unexpected line-delimited Compose statuses: %#v, %v", statuses, err)
	}
}

func TestEvaluateComposeReadiness(t *testing.T) {
	services := map[string]composeServiceDefinition{
		"web": {DependsOn: map[string]struct {
			Condition string `json:"condition"`
		}{"migrate": {Condition: "service_completed_successfully"}}},
		"migrate": {},
	}
	ready, err := evaluateComposeReadiness(services, []composeStatus{
		{Service: "web", State: "running", Health: "healthy"},
		{Service: "migrate", State: "exited", ExitCode: 0},
	})
	if err != nil || !ready {
		t.Fatalf("successful init plus running service should be ready: %v, %v", ready, err)
	}
	ready, err = evaluateComposeReadiness(map[string]composeServiceDefinition{"web": {}}, []composeStatus{{Service: "web", State: "exited", ExitCode: 0}})
	if err == nil || ready {
		t.Fatal("unexpected zero-exit long-running service was accepted")
	}
	ready, err = evaluateComposeReadiness(map[string]composeServiceDefinition{"web": {}}, []composeStatus{{Service: "web", State: "running", Health: "starting"}})
	if err != nil || ready {
		t.Fatalf("starting health state should remain pending: %v, %v", ready, err)
	}
	if _, err := evaluateComposeReadiness(map[string]composeServiceDefinition{"web": {}}, []composeStatus{{Service: "web", State: "running", Health: "unhealthy"}}); err == nil {
		t.Fatal("unhealthy service should fail readiness")
	}
}

func TestNormalizedBindMountsAndSafeProjectDirectory(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dataDir)
	compose := []byte(`{"services":{"web":{"volumes":[{"type":"bind","source":"/srv/data","target":"/data"},{"type":"volume","source":"db","target":"/db"}]}}}`)
	mounts, err := normalizedBindMounts(compose)
	if err != nil || len(mounts) != 1 || mounts[0] != "/srv/data" {
		t.Fatalf("unexpected bind mount list: %#v, %v", mounts, err)
	}
	outside := filepath.Join(dataDir, "outside")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projectDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(projectDir(), "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureComposeProjectDir("linked"); err == nil {
		t.Fatal("symlinked Compose project directory was accepted")
	}
}

func TestProjectPersistenceAndRollback(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := saveProject("demo", "services:\n  app:\n    image: one"); err != nil {
		t.Fatal(err)
	}
	if err := saveProject("demo", "services:\n  app:\n    image: two"); err != nil {
		t.Fatal(err)
	}
	projects, err := listProjects()
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 || projects[0].Name != "demo" {
		t.Fatalf("unexpected projects: %#v", projects)
	}
	if err := rollbackProject("demo"); err != nil {
		t.Fatal(err)
	}
	yaml, err := projectYAML("demo")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(yaml, "image: one") {
		t.Fatalf("rollback did not restore previous config: %s", yaml)
	}
}

func TestSQLiteImportsLegacyProjectsAndJobs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	if err := os.MkdirAll(filepath.Join(dir, "projects"), 0700); err != nil {
		t.Fatal(err)
	}
	legacyPath := projectPath("legacy")
	if err := os.WriteFile(legacyPath, []byte("services:\n  app:\n    image: old"), 0600); err != nil {
		t.Fatal(err)
	}
	legacyInfo, err := os.Stat(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(projectBackupPath("legacy"), []byte("services:\n  app:\n    image: older"), 0600); err != nil {
		t.Fatal(err)
	}
	legacyJob := map[string]*job{"legacy-id": {ID: "legacy-id", Kind: "deploy", Status: "running", Step: "部署中", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}}
	jobData, err := json.Marshal(legacyJob)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jobsPath(), jobData, 0600); err != nil {
		t.Fatal(err)
	}
	projects, err := listProjects()
	if err != nil || len(projects) != 1 || projects[0].Name != "legacy" {
		t.Fatalf("legacy project was not imported: %#v, %v", projects, err)
	}
	if !projects[0].UpdatedAt.Equal(legacyInfo.ModTime().UTC()) {
		t.Fatalf("legacy project modification time changed: got %s want %s", projects[0].UpdatedAt, legacyInfo.ModTime().UTC())
	}
	if err := os.WriteFile(legacyPath, []byte("stale edit"), 0600); err != nil {
		t.Fatal(err)
	}
	projects, err = listProjects()
	if err != nil || !strings.Contains(projects[0].YAML, "image: old") {
		t.Fatalf("legacy files overrode the imported SQLite data: %#v, %v", projects, err)
	}
	if err := rollbackProject("legacy"); err != nil {
		t.Fatal(err)
	}
	yaml, err := projectYAML("legacy")
	if err != nil || !strings.Contains(yaml, "image: older") {
		t.Fatalf("legacy backup was not imported: %q, %v", yaml, err)
	}
	if err := loadJobs(); err != nil {
		t.Fatal(err)
	}
	item, ok := getJob("legacy-id")
	if !ok || item.Status != "failed" || item.Step != "服务重启，中断任务未恢复" {
		t.Fatalf("legacy in-flight job was not recovered as interrupted: %#v", item)
	}
	info, err := os.Stat(filepath.Join(dir, "dockdog.db"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("SQLite database permissions are not private: %v, %v", info, err)
	}
}

func TestRedactYAML(t *testing.T) {
	input := "environment:\n  MARIADB_ROOT_PASSWORD: super-secret\n  API_KEY: abc123\n  TZ: Asia/Shanghai"
	output := redactYAML(input)
	if strings.Contains(output, "super-secret") || strings.Contains(output, "abc123") {
		t.Fatalf("secret leaked: %s", output)
	}
	if !strings.Contains(output, "TZ: Asia/Shanghai") {
		t.Fatalf("non-secret value changed: %s", output)
	}
}

func TestProjectNameValidation(t *testing.T) {
	for _, name := range []string{"demo", "my_app-2", "a"} {
		if !validProjectName(name) {
			t.Fatalf("expected valid project name %q", name)
		}
	}
	for _, name := range []string{"../escape", "Upper", "", "a/b", "a."} {
		if validProjectName(name) {
			t.Fatalf("expected invalid project name %q", name)
		}
	}
}

func TestParseJSONLines(t *testing.T) {
	items, err := parseJSONLines[imageResource]([]byte("{\"ID\":\"sha256:abc\",\"Repository\":\"nginx\",\"Tag\":\"latest\"}\n"))
	if err != nil || len(items) != 1 || items[0].ID != "sha256:abc" || items[0].Repository != "nginx" {
		t.Fatalf("unexpected parsed inventory: %#v, %v", items, err)
	}
	items, err = parseJSONLines[imageResource](nil)
	if err != nil || len(items) != 0 {
		t.Fatalf("expected an empty inventory, got %#v, %v", items, err)
	}
	if _, err := parseJSONLines[imageResource]([]byte("not json")); err == nil {
		t.Fatal("malformed inventory line must fail")
	}
}

func TestValidResourceID(t *testing.T) {
	for _, id := range []string{"sha256:abc123", "data_volume-1", "bridge"} {
		if !validResourceID(id) {
			t.Fatalf("expected valid resource ID %q", id)
		}
	}
	for _, id := range []string{"", "-f", "../data", "two words"} {
		if validResourceID(id) {
			t.Fatalf("expected invalid resource ID %q", id)
		}
	}
}

func TestResourceEndpointsRequireAuthentication(t *testing.T) {
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	for _, path := range []string{"/api/images", "/api/volumes", "/api/networks", "/api/compose/preflight", "/api/containers/test/terminal", "/api/registries"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		res := httptest.NewRecorder()
		api(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("%s returned %d without a session", path, res.Code)
		}
	}
}

func TestTemporaryDockerConfigPreservesPluginPath(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	hostConfig := t.TempDir()
	t.Setenv("DOCKER_CONFIG", hostConfig)
	dir, cleanup, err := temporaryDockerConfig()
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	target, err := os.Readlink(filepath.Join(dir, "cli-plugins"))
	if err != nil || target != filepath.Join(hostConfig, "cli-plugins") {
		t.Fatalf("plugin directory = %q, %v", target, err)
	}
}

func TestRegistryAddressValidationAndSettings(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	for input, expected := range map[string]string{"ghcr.io": "ghcr.io", "https://registry.example:5443": "registry.example:5443"} {
		actual, err := normalizeRegistry(input)
		if err != nil || actual != expected {
			t.Fatalf("normalizeRegistry(%q) = %q, %v", input, actual, err)
		}
	}
	for _, input := range []string{"", "-evil", "https://user:pass@registry.example", "https://registry.example/path", "registry example"} {
		if _, err := normalizeRegistry(input); err == nil {
			t.Fatalf("normalizeRegistry(%q) accepted invalid address", input)
		}
	}
	settings := registrySettings{Mirrors: []string{"https://mirror.example"}}
	if err := saveRegistrySettings(settings); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadRegistrySettings()
	if err != nil || len(loaded.Mirrors) != 1 || loaded.Mirrors[0] != settings.Mirrors[0] {
		t.Fatalf("registry mirror settings did not persist: %+v, %v", loaded, err)
	}
}

func TestRegistrySettingsEndpointDoesNotExposeAuthData(t *testing.T) {
	t.Setenv("DOCKDOG_PASSWORD", "")
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := saveDockerConfig(map[string]any{"auths": map[string]any{"ghcr.io": map[string]any{"username": "dockdog-user", "auth": "secret-encoded-token"}}}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/registries", nil)
	res := httptest.NewRecorder()
	api(res, req)
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "secret-encoded-token") || !strings.Contains(res.Body.String(), "dockdog-user") {
		t.Fatalf("registry settings response leaked or omitted data: %d %s", res.Code, res.Body.String())
	}
}

func TestRegistryCredentialsAreEncryptedAtRest(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	config := map[string]any{"auths": map[string]any{"ghcr.io": map[string]any{"username": "user", "auth": "secret-token"}}}
	if err := saveDockerConfig(config); err != nil {
		t.Fatal(err)
	}
	ciphertext, err := os.ReadFile(filepath.Join(dockerConfigDir(), "config.enc"))
	if err != nil || strings.Contains(string(ciphertext), "secret-token") {
		t.Fatalf("credentials were stored in plaintext: %v", err)
	}
	loaded, err := loadDockerConfig()
	if err != nil || !strings.Contains(fmt.Sprint(loaded), "secret-token") {
		t.Fatalf("encrypted credentials did not round trip: %#v, %v", loaded, err)
	}
}

func TestContainerTerminalRejectsInvalidID(t *testing.T) {
	t.Setenv("DOCKDOG_PASSWORD", "")
	req := httptest.NewRequest(http.MethodGet, "/api/containers/../terminal", nil)
	res := httptest.NewRecorder()
	api(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("invalid terminal target returned %d: %s", res.Code, res.Body.String())
	}
}

func TestComposePreflightRejectsInvalidProjectNameBeforeDocker(t *testing.T) {
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	token := createSession()
	defer revokeSession(token)
	req := httptest.NewRequest(http.MethodPost, "/api/compose/preflight", strings.NewReader(`{"name":"../escape","yaml":"services: {}"}`))
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	response := httptest.NewRecorder()
	api(response, req)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "项目名称无效") {
		t.Fatalf("invalid project name was not rejected: %d %s", response.Code, response.Body.String())
	}
}

func TestSessionLifecycle(t *testing.T) {
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	token := createSession()
	req, _ := http.NewRequest(http.MethodGet, "/api/session", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	if !authenticated(req) {
		t.Fatal("new session should authenticate")
	}
	revokeSession(token)
	if authenticated(req) {
		t.Fatal("revoked session should not authenticate")
	}
}

func TestJobLifecycle(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	item, err := newJob("test", "demo")
	if err != nil {
		t.Fatal(err)
	}
	updateJob(item.ID, "running", "处理中", nil)
	appendJobLog(item.ID, "处理中", "Compose 已启动")
	got, ok := getJob(item.ID)
	if !ok || got.Status != "running" || got.Step != "处理中" || !strings.Contains(got.Logs, "Compose 已启动") {
		t.Fatalf("unexpected running job: %#v", got)
	}
	updateJob(item.ID, "failed", "失败", fmt.Errorf("boom"))
	got, _ = getJob(item.ID)
	if got.Status != "failed" || got.Error != "boom" {
		t.Fatalf("unexpected failed job: %#v", got)
	}
}

func TestProjectImagesAndUpdaterSettings(t *testing.T) {
	yaml := "services:\n  web:\n    image: nginx:latest\n  api:\n    image: 'ghcr.io/example/api:v2'\n  dynamic:\n    image: ${REGISTRY}/worker:latest\n"
	images := projectImages(yaml)
	if len(images) != 2 || images[0] != "nginx:latest" || images[1] != "ghcr.io/example/api:v2" {
		t.Fatalf("unexpected Compose image refs: %#v", images)
	}
	valid := updaterSettings{IntervalMinutes: 60, DelayMinutes: 15, ExcludedProjects: []string{"database"}}
	if !validUpdaterSettings(valid) {
		t.Fatal("valid updater settings were rejected")
	}
	valid.IntervalMinutes = 14
	if validUpdaterSettings(valid) {
		t.Fatal("interval below the minimum was accepted")
	}
	valid.IntervalMinutes = 60
	valid.ExcludedProjects = []string{"../outside"}
	if validUpdaterSettings(valid) {
		t.Fatal("invalid excluded project name was accepted")
	}
}

func TestAutomationTaskDue(t *testing.T) {
	now := time.Now()
	last := now.Add(-time.Hour)
	if automationTaskDue(automationTask{enabled: false, interval: time.Minute}, now) {
		t.Fatal("disabled task was due")
	}
	if automationTaskDue(automationTask{enabled: true, interval: 2 * time.Hour, lastRun: &last}, now) {
		t.Fatal("task ran before its interval elapsed")
	}
	if !automationTaskDue(automationTask{enabled: true, interval: time.Hour, lastRun: &last}, now) {
		t.Fatal("task should be due after its interval elapsed")
	}
	if !automationTaskDue(automationTask{enabled: true, interval: time.Hour}, now) {
		t.Fatal("task without a previous run should be due")
	}
}

func TestScheduledTaskValidation(t *testing.T) {
	valid := scheduledTask{Name: "Nightly update", Type: "image-update", Enabled: true, IntervalMinutes: 360, Targets: []string{"media"}}
	if !validScheduledTask(valid) {
		t.Fatal("valid image update task was rejected")
	}
	valid.Type = "container-restart"
	if !validScheduledTask(valid) {
		t.Fatal("valid container restart task was rejected")
	}
	valid.Type = "unknown"
	if validScheduledTask(valid) {
		t.Fatal("unknown task type was accepted")
	}
	valid.Type, valid.Targets = "container-restart", []string{"--force"}
	if validScheduledTask(valid) {
		t.Fatal("unsafe container target was accepted")
	}
	valid.Type, valid.Targets = "image-update", []string{"../outside"}
	if validScheduledTask(valid) {
		t.Fatal("invalid project target was accepted")
	}
}

func TestUpdaterAPIAuthAndSettingsPersistence(t *testing.T) {
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	updaterMu.Lock()
	previous := updater
	updaterMu.Unlock()
	defer func() { updaterMu.Lock(); updater = previous; updaterMu.Unlock() }()
	token := createSession()
	defer revokeSession(token)
	unauthorized := httptest.NewRecorder()
	api(unauthorized, httptest.NewRequest(http.MethodGet, "/api/updater", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("updater endpoint returned %d without a session", unauthorized.Code)
	}
	body := `{"enabled":true,"intervalMinutes":120,"delayMinutes":30,"excludedProjects":["database"]}`
	req := httptest.NewRequest(http.MethodPut, "/api/updater/settings", strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	response := httptest.NewRecorder()
	api(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("settings update returned %d: %s", response.Code, response.Body.String())
	}
	data, ok, err := getAppState("updater")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("updater settings were not persisted")
	}
	var state updaterState
	if err := json.Unmarshal([]byte(data), &state); err != nil {
		t.Fatal(err)
	}
	if !state.Settings.Enabled || state.Settings.IntervalMinutes != 120 || state.Settings.DelayMinutes != 30 || len(state.Settings.ExcludedProjects) != 1 {
		t.Fatalf("settings were not persisted: %#v", state.Settings)
	}
}

func TestProjectComposeConfigPersistsAndRollsBackTogether(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	firstYAML := "services:\n  app:\n    image: example/app:1"
	secondYAML := "services:\n  app:\n    image: example/app:2"
	firstEnv := "APP_SECRET=first"
	secondEnv := "APP_SECRET=second"
	firstOverride := "services:\n  app:\n    restart: unless-stopped"
	secondOverride := "services:\n  app:\n    restart: always"
	if err := saveProject("demo", firstYAML, firstEnv, firstOverride); err != nil {
		t.Fatal(err)
	}
	if err := saveProject("demo", secondYAML, secondEnv, secondOverride); err != nil {
		t.Fatal(err)
	}
	environment, override, err := projectComposeConfig("demo")
	if err != nil || environment != secondEnv || override != secondOverride {
		t.Fatalf("saved config = %q, %q, err = %v", environment, override, err)
	}
	if err := rollbackProject("demo"); err != nil {
		t.Fatal(err)
	}
	yaml, err := projectYAML("demo")
	if err != nil || yaml != firstYAML {
		t.Fatalf("rolled back YAML = %q, err = %v", yaml, err)
	}
	environment, override, err = projectComposeConfig("demo")
	if err != nil || environment != firstEnv || override != firstOverride {
		t.Fatalf("rolled back config = %q, %q, err = %v", environment, override, err)
	}
}

func TestComposeImportCreatesPendingProjectWithoutDeploying(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	bin := t.TempDir()
	dockerPath := filepath.Join(bin, "docker")
	if err := os.WriteFile(dockerPath, []byte("#!/bin/sh\ncase \" $* \" in\n  *' config --format json ') echo '{\"services\":{\"app\":{\"image\":\"nginx:alpine\"}}}' ;;\n  *) echo 'unexpected Docker command' >&2; exit 1 ;;\nesac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	token := createSession()
	defer revokeSession(token)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		response := httptest.NewRecorder()
		api(response, req)
		return response
	}
	body := `{"name":"pending","yaml":"services: {app: {image: nginx:alpine}}","environment":"KEY=value","override":"services: {app: {restart: always}}"}`
	if response := request(http.MethodPost, "/api/projects/import", body); response.Code != http.StatusCreated {
		t.Fatalf("import returned %d: %s", response.Code, response.Body)
	}
	if response := request(http.MethodPost, "/api/projects/import", body); response.Code != http.StatusConflict {
		t.Fatalf("duplicate returned %d: %s", response.Code, response.Body)
	}
	projects, err := listProjects()
	if err != nil || len(projects) != 1 || !projects[0].ImportedOnly || projects[0].AutoUpdate {
		t.Fatalf("unexpected card state: %#v, %v", projects, err)
	}
	env, override, err := projectComposeConfig("pending")
	if err != nil || env != "KEY=value" || override != "services: {app: {restart: always}}" {
		t.Fatalf("companion config missing: %q, %q, %v", env, override, err)
	}
	if previous, err := previousDeployedYAML("pending"); err != nil || previous != "" {
		t.Fatalf("import unexpectedly has a deployed version: %q, %v", previous, err)
	}
	job, err := newJob("compose-deploy", "pending")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateJob(job.ID, "running", "test", nil); err != nil {
		t.Fatal(err)
	}
	if err := finishDeployment(job.ID, "pending", projects[0].YAML, env, override); err != nil {
		t.Fatal(err)
	}
	projects, err = listProjects()
	if err != nil || len(projects) != 1 || projects[0].ImportedOnly {
		t.Fatalf("deployment did not clear pending state: %#v, %v", projects, err)
	}
	if err := rollbackProject("pending"); err == nil {
		t.Fatal("pending configuration became a rollback target")
	}
	if response := request(http.MethodDelete, "/api/projects/pending", ""); response.Code != http.StatusConflict {
		t.Fatalf("delete deployed project returned %d: %s", response.Code, response.Body)
	}
	draftBody := strings.Replace(body, `"pending"`, `"discard"`, 1)
	if response := request(http.MethodPost, "/api/projects/import", draftBody); response.Code != http.StatusCreated {
		t.Fatalf("import returned %d: %s", response.Code, response.Body)
	}
	hostFile := filepath.Join(projectDir(), "discard", "data.txt")
	if err := os.WriteFile(hostFile, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if response := request(http.MethodDelete, "/api/projects/discard", ""); response.Code != http.StatusOK {
		t.Fatalf("delete imported project returned %d: %s", response.Code, response.Body)
	}
	if response := request(http.MethodGet, "/api/projects/discard/config", ""); response.Code != http.StatusNotFound {
		t.Fatalf("deleted config returned %d: %s", response.Code, response.Body)
	}
	projects, err = listProjects()
	if err != nil || len(projects) != 1 || projects[0].Name != "pending" {
		t.Fatalf("unexpected projects after deletion: %#v, %v", projects, err)
	}
	if contents, err := os.ReadFile(hostFile); err != nil || string(contents) != "keep" {
		t.Fatalf("delete touched host file: %q, %v", contents, err)
	}
}

func TestLauncherPublicationAPI(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	token := createSession()
	defer revokeSession(token)
	request := func(method, body string, withSession bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/launcher/publications", strings.NewReader(body))
		if withSession {
			req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
		}
		response := httptest.NewRecorder()
		api(response, req)
		return response
	}
	payload := `{"name":"Music","url":"http://nas.local:8096","group":"媒体","iconName":"music"}`
	if response := request(http.MethodPost, payload, false); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated publish returned %d", response.Code)
	}
	if response := request(http.MethodPost, `{"name":"Bad","url":"ftp://nas.local"}`, true); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid URL returned %d", response.Code)
	}
	for range 2 {
		if response := request(http.MethodPost, payload, true); response.Code != http.StatusCreated {
			t.Fatalf("publish returned %d: %s", response.Code, response.Body)
		}
	}
	response := request(http.MethodGet, "", true)
	var result struct{ Apps []publishedApp }
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Apps) != 1 || result.Apps[0].URL != "http://nas.local:8096/" || result.Apps[0].Group != "媒体" || result.Apps[0].IconName != "music" {
		t.Fatalf("unexpected app list: %+v", result.Apps)
	}
}

func TestCompareImageManifests(t *testing.T) {
	local := imageDetails{
		ID: "sha256:local-config", RepoDigests: []string{"example/app@sha256:index"},
		OS: "linux", Architecture: "arm64",
	}
	remote := []byte(`[
		{"Descriptor":{"digest":"sha256:amd","platform":{"os":"linux","architecture":"amd64"}}},
		{"Descriptor":{"digest":"sha256:arm","platform":{"os":"linux","architecture":"arm64"}},"SchemaV2Manifest":{"config":{"digest":"sha256:local-config"}}}
	]`)
	if digest, updated, err := compareImageManifests(local, remote); err != nil || updated || digest != "sha256:arm" {
		t.Fatalf("same arm64 config: %q %t %v", digest, updated, err)
	}
	local.ID = "sha256:older-config"
	if digest, updated, err := compareImageManifests(local, remote); err != nil || !updated || digest != "sha256:arm" {
		t.Fatalf("updated arm64 image: %q %t %v", digest, updated, err)
	}
	single := []byte(`{"Descriptor":{"digest":"sha256:index"}}`)
	if digest, updated, err := compareImageManifests(local, single); err != nil || updated || digest != "sha256:index" {
		t.Fatalf("same repository digest: %q %t %v", digest, updated, err)
	}
	local.Architecture = "s390x"
	if _, _, err := compareImageManifests(local, remote); err == nil {
		t.Fatal("a missing platform should produce an inconclusive result")
	}
}
