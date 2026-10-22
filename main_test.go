package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestedPorts(t *testing.T) {
	yaml := "services:\n  web:\n    ports:\n      - \"8080:80\"\n      - 8443:443\n"
	ports := requestedPorts(yaml)
	if len(ports) != 2 || ports[0] != "8080" || ports[1] != "8443" {
		t.Fatalf("unexpected ports: %#v", ports)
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
	for _, path := range []string{"/api/images", "/api/volumes", "/api/networks"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		res := httptest.NewRecorder()
		api(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("%s returned %d without a session", path, res.Code)
		}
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
	item := newJob("test", "demo")
	updateJob(item.ID, "running", "处理中", nil)
	got, ok := getJob(item.ID)
	if !ok || got.Status != "running" || got.Step != "处理中" {
		t.Fatalf("unexpected running job: %#v", got)
	}
	updateJob(item.ID, "failed", "失败", fmt.Errorf("boom"))
	got, _ = getJob(item.ID)
	if got.Status != "failed" || got.Error != "boom" {
		t.Fatalf("unexpected failed job: %#v", got)
	}
}
