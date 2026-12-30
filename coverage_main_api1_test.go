package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func api1Setup(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	t.Setenv("DOCKDOG_PASSWORD", "api1-secret")
	token := createSession()
	t.Cleanup(func() { revokeSession(token) })
	return dir, token
}

func api1Request(method, path, body, token string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	if token != "" {
		req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	}
	rec := httptest.NewRecorder()
	api(rec, req)
	return rec
}

func api1Docker(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\n"+script+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func api1Corrupt(t *testing.T, key string) {
	t.Helper()
	if err := putAppState(key, "{not-json"); err != nil {
		t.Fatal(err)
	}
}

func api1BlockAppState(t *testing.T, key string) {
	t.Helper()
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"INSERT", "UPDATE"} {
		name := fmt.Sprintf("api1_block_%s_%s", strings.ReplaceAll(key, "-", "_"), strings.ToLower(op))
		statement := fmt.Sprintf("CREATE TRIGGER %s BEFORE %s ON app_state WHEN NEW.key='%s' BEGIN SELECT RAISE(FAIL, 'api1 blocked'); END", name, op, key)
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

func api1ResetAutomation(t *testing.T) {
	t.Helper()
	automationMu.Lock()
	previous := automation
	automationMu.Unlock()
	t.Cleanup(func() {
		automationMu.Lock()
		automation = previous
		automationRunning = map[string]bool{}
		automationMu.Unlock()
	})
}

func api1ResetUpdater(t *testing.T) {
	t.Helper()
	updaterMu.Lock()
	previous := updater
	updaterMu.Unlock()
	t.Cleanup(func() {
		updaterMu.Lock()
		updater = previous
		updaterMu.Unlock()
	})
}

func api1WaitJob(t *testing.T, id string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if item, ok := getJob(id); ok && (item.Status == "succeeded" || item.Status == "failed") {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
}

func api1WaitUpdaterIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		updaterMu.Lock()
		running := updaterRunning
		updaterMu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("updater did not become idle")
}

type api1NoFlush struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (w *api1NoFlush) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *api1NoFlush) Write(p []byte) (int, error) { return w.body.Write(p) }

func (w *api1NoFlush) WriteHeader(status int) { w.code = status }

func TestAPI1SessionLoginLogout(t *testing.T) {
	dir, token := api1Setup(t)
	api1Docker(t, "exit 0")

	res := api1Request(http.MethodGet, "/api/session", "", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "\"required\":true") {
		t.Fatalf("session without auth = %d %s", res.Code, res.Body.String())
	}
	res = api1Request(http.MethodGet, "/api/session", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "\"authenticated\":true") {
		t.Fatalf("session with auth = %d %s", res.Code, res.Body.String())
	}

	// Login failures.
	if res := api1Request(http.MethodPost, "/api/login", "not-json", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("invalid login body = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/login", `{"password":"wrong"}`, ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password = %d", res.Code)
	}

	// Login success issues a session cookie and persists session in memory.
	req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"password":"api1-secret"}`))
	rec := httptest.NewRecorder()
	api(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login = %d %s", rec.Code, rec.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "dockdog_session" {
			cookie = c
		}
	}
	if cookie == nil || cookie.Value == "" {
		t.Fatal("login did not set a session cookie")
	}
	loginToken := cookie.Value

	// Logout without a cookie and with a valid cookie.
	if res := api1Request(http.MethodPost, "/api/logout", "", ""); res.Code != http.StatusOK {
		t.Fatalf("logout without cookie = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/logout", "", loginToken); res.Code != http.StatusOK {
		t.Fatalf("logout = %d", res.Code)
	}
	if res := api1Request(http.MethodGet, "/api/system", "", loginToken); res.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session returned %d", res.Code)
	}

	// Ensure data dir exists for cleanup path and error branch of login when auth disabled.
	_ = dir
	if err := putAppState("ai-settings", "{bad"); err != nil {
		t.Fatal(err)
	}
	if res := api1Request(http.MethodGet, "/api/ai/settings", "", token); res.Code != http.StatusInternalServerError {
		t.Fatalf("ai settings corrupt state = %d", res.Code)
	}
	if res := api1Request(http.MethodGet, "/api/ai/settings", "", token); res.Code != http.StatusInternalServerError {
		t.Fatalf("ai settings corrupt state repeat = %d", res.Code)
	}
	if res := api1Request(http.MethodGet, "/api/ai/settings", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("ai settings unauthorized = %d", res.Code)
	}
}

func TestAPI1LoginDisabledAndAISettings(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "")
	res := api1Request(http.MethodGet, "/api/session", "", "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "\"required\":false") {
		t.Fatalf("session with auth disabled = %d %s", res.Code, res.Body.String())
	}
	if res := api1Request(http.MethodPost, "/api/login", `{"password":"x"}`, ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("login while auth disabled = %d", res.Code)
	}
	// AI settings GET succeeds when no settings are stored.
	if res := api1Request(http.MethodGet, "/api/ai/settings", "", ""); res.Code != http.StatusOK {
		t.Fatalf("ai settings when auth disabled = %d %s", res.Code, res.Body.String())
	}
	// Agent API delegations return before the ordinary routes.
	if res := api1Request(http.MethodGet, "/api/agent", "", ""); res.Code == 0 {
		t.Fatal("agent api delegation did not respond")
	}
	if res := api1Request(http.MethodGet, "/api/ai/sessions", "", ""); res.Code == 0 {
		t.Fatal("legacy agent api delegation did not respond")
	}
}

func TestAPI1SystemTemplatesAndAdminDelegation(t *testing.T) {
	dir, token := api1Setup(t)
	api1Docker(t, `if [ "$1" = "version" ]; then echo "27.1.0"; exit 0; fi
exit 0`)

	if res := api1Request(http.MethodGet, "/api/system", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("system unauthorized = %d", res.Code)
	}
	res := api1Request(http.MethodGet, "/api/system", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"docker":true`) {
		t.Fatalf("system = %d %s", res.Code, res.Body.String())
	}

	// General auth gate on a protected route.
	if res := api1Request(http.MethodGet, "/api/templates/local", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("templates unauthorized = %d", res.Code)
	}
	// Missing appstore.json.
	if res := api1Request(http.MethodGet, "/api/templates/local", "", token); res.Code != http.StatusOK {
		t.Fatalf("templates missing = %d %s", res.Code, res.Body.String())
	}
	// Invalid JSON.
	if err := os.WriteFile(filepath.Join(dir, "appstore.json"), []byte("{bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if res := api1Request(http.MethodGet, "/api/templates/local", "", token); res.Code != http.StatusInternalServerError {
		t.Fatalf("templates invalid = %d", res.Code)
	}
	// Valid JSON.
	if err := os.WriteFile(filepath.Join(dir, "appstore.json"), []byte(`[{"name":"demo"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	res = api1Request(http.MethodGet, "/api/templates/local", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "demo") {
		t.Fatalf("templates valid = %d %s", res.Code, res.Body.String())
	}

	// Admin API delegation.
	if res := api1Request(http.MethodGet, "/api/security/sessions", "", token); res.Code != http.StatusOK {
		t.Fatalf("admin delegation = %d %s", res.Code, res.Body.String())
	}
}

func TestAPI1JobsEndpoints(t *testing.T) {
	_, token := api1Setup(t)

	if res := api1Request(http.MethodPost, "/api/jobs/abc/cancel", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("cancel unauthorized = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/jobs/missing/cancel", "", token); res.Code != http.StatusNotFound {
		t.Fatalf("cancel missing = %d", res.Code)
	}

	// Cancel a running compose-deploy job.
	deployJob, err := newJob("compose-deploy", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateJob(deployJob.ID, "running", "running", nil); err != nil {
		t.Fatal(err)
	}
	cancelled := false
	deployCancels.Store(deployJob.ID, context.CancelFunc(func() { cancelled = true }))
	defer deployCancels.Delete(deployJob.ID)
	if res := api1Request(http.MethodPost, "/api/jobs/"+deployJob.ID+"/cancel", "", token); res.Code != http.StatusAccepted {
		t.Fatalf("cancel running = %d %s", res.Code, res.Body.String())
	}
	if !cancelled {
		t.Fatal("cancel function was not invoked")
	}

	// Non-deploy job kind is rejected.
	otherJob, err := newJob("test", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if res := api1Request(http.MethodPost, "/api/jobs/"+otherJob.ID+"/cancel", "", token); res.Code != http.StatusNotFound {
		t.Fatalf("cancel non-deploy = %d", res.Code)
	}

	// Finished job is rejected.
	if err := updateJob(deployJob.ID, "succeeded", "done", nil); err != nil {
		t.Fatal(err)
	}
	if res := api1Request(http.MethodPost, "/api/jobs/"+deployJob.ID+"/cancel", "", token); res.Code != http.StatusConflict {
		t.Fatalf("cancel finished = %d", res.Code)
	}

	// Running job without a registered cancel func is rejected.
	orphanJob, err := newJob("compose-deploy", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateJob(orphanJob.ID, "running", "running", nil); err != nil {
		t.Fatal(err)
	}
	if res := api1Request(http.MethodPost, "/api/jobs/"+orphanJob.ID+"/cancel", "", token); res.Code != http.StatusConflict {
		t.Fatalf("cancel without canceller = %d", res.Code)
	}

	// GET job details.
	if res := api1Request(http.MethodGet, "/api/jobs/"+deployJob.ID, "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("job unauthorized = %d", res.Code)
	}
	if res := api1Request(http.MethodGet, "/api/jobs/missing", "", token); res.Code != http.StatusNotFound {
		t.Fatalf("job missing = %d", res.Code)
	}
	res := api1Request(http.MethodGet, "/api/jobs/"+deployJob.ID, "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), deployJob.ID) {
		t.Fatalf("job get = %d %s", res.Code, res.Body.String())
	}
	// access=1 on a succeeded compose-deploy job.
	res = api1Request(http.MethodGet, "/api/jobs/"+deployJob.ID+"?access=1", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "accessUrls") {
		t.Fatalf("job access = %d %s", res.Code, res.Body.String())
	}
	// access=1 on another kind falls through to plain job.
	res = api1Request(http.MethodGet, "/api/jobs/"+otherJob.ID+"?access=1", "", token)
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "accessUrls") {
		t.Fatalf("job access other = %d %s", res.Code, res.Body.String())
	}

	// Events route.
	if res := api1Request(http.MethodGet, "/api/jobs/"+deployJob.ID+"/events", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("events unauthorized = %d", res.Code)
	}
	if res := api1Request(http.MethodGet, "/api/jobs/missing/events", "", token); res.Code != http.StatusNotFound {
		t.Fatalf("events missing = %d", res.Code)
	}
	res = api1Request(http.MethodGet, "/api/jobs/"+deployJob.ID+"/events", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "event: job") {
		t.Fatalf("events terminal = %d %s", res.Code, res.Body.String())
	}
	// Non-flusher ResponseWriter.
	req := httptest.NewRequest(http.MethodGet, "/api/jobs/"+deployJob.ID+"/events", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	noFlush := &api1NoFlush{}
	api(noFlush, req)
	if noFlush.code != http.StatusInternalServerError {
		t.Fatalf("events non-flusher status = %d", noFlush.code)
	}
}

func TestAPI1LauncherPublications(t *testing.T) {
	_, token := api1Setup(t)

	if res := api1Request(http.MethodGet, "/api/launcher/publications", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("launcher unauthorized = %d", res.Code)
	}
	res := api1Request(http.MethodGet, "/api/launcher/publications", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"apps":[]`) {
		t.Fatalf("launcher empty = %d %s", res.Code, res.Body.String())
	}
	if res := api1Request(http.MethodPost, "/api/launcher/publications", "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("launcher invalid body = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/launcher/publications", `{"name":"Bad","url":"ftp://x"}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("launcher invalid app = %d", res.Code)
	}
	payload := `{"name":"Media","url":"http://nas.local:8096","group":"home","iconName":"music"}`
	res = api1Request(http.MethodPost, "/api/launcher/publications", payload, token)
	if res.Code != http.StatusCreated {
		t.Fatalf("launcher publish = %d %s", res.Code, res.Body.String())
	}
	var app publishedApp
	if err := json.Unmarshal(res.Body.Bytes(), &app); err != nil || app.ID == "" {
		t.Fatalf("launcher publish response = %s, %v", res.Body.String(), err)
	}
	if res := api1Request(http.MethodPost, "/api/launcher/publications", payload, token); res.Code != http.StatusCreated {
		t.Fatalf("launcher duplicate = %d %s", res.Code, res.Body.String())
	}

	// PATCH / DELETE.
	if res := api1Request(http.MethodPatch, "/api/launcher/publications/"+app.ID, "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("launcher patch bad json = %d", res.Code)
	}
	if res := api1Request(http.MethodPatch, "/api/launcher/publications/"+app.ID, "{}", token); res.Code != http.StatusBadRequest {
		t.Fatalf("launcher patch empty = %d", res.Code)
	}
	res = api1Request(http.MethodPatch, "/api/launcher/publications/"+app.ID, `{"name":"Renamed"}`, token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Renamed") {
		t.Fatalf("launcher patch = %d %s", res.Code, res.Body.String())
	}
	if res := api1Request(http.MethodPatch, "/api/launcher/publications/missing", `{"name":"X"}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("launcher patch missing = %d", res.Code)
	}
	if res := api1Request(http.MethodDelete, "/api/launcher/publications/missing", "", token); res.Code != http.StatusBadRequest {
		t.Fatalf("launcher delete missing = %d", res.Code)
	}
	if res := api1Request(http.MethodDelete, "/api/launcher/publications/"+app.ID, "", token); res.Code != http.StatusOK {
		t.Fatalf("launcher delete = %d %s", res.Code, res.Body.String())
	}

	// Corrupt state error paths.
	api1Corrupt(t, "launcher-publications")
	if res := api1Request(http.MethodGet, "/api/launcher/publications", "", token); res.Code != http.StatusInternalServerError {
		t.Fatalf("launcher get corrupt = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/launcher/publications", payload, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("launcher publish corrupt = %d", res.Code)
	}
}

func TestAPI1PortsList(t *testing.T) {
	_, token := api1Setup(t)
	api1Docker(t, `if [ "$1" = "ps" ]; then
  if [ -n "$API1_PS_FAIL" ]; then echo "denied" >&2; exit 1; fi
  exit 0
fi
exit 0`)
	if res := api1Request(http.MethodGet, "/api/ports", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("ports unauthorized = %d", res.Code)
	}
	res := api1Request(http.MethodGet, "/api/ports", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"start":1`) {
		t.Fatalf("ports = %d %s", res.Code, res.Body.String())
	}
	t.Setenv("API1_PS_FAIL", "1")
	if res := api1Request(http.MethodGet, "/api/ports", "", token); res.Code != http.StatusBadGateway {
		t.Fatalf("ports docker fail = %d", res.Code)
	}
	t.Setenv("API1_PS_FAIL", "")
	api1Corrupt(t, "port-manager")
	if res := api1Request(http.MethodGet, "/api/ports", "", token); res.Code != http.StatusInternalServerError {
		t.Fatalf("ports state corrupt = %d", res.Code)
	}
}

func TestAPI1PortsRange(t *testing.T) {
	_, token := api1Setup(t)
	invalid := []string{"{bad", `{"start":0,"end":10}`, `{"start":10,"end":5}`, `{"start":1,"end":70000}`}
	for _, body := range invalid {
		if res := api1Request(http.MethodPut, "/api/ports/range", body, token); res.Code != http.StatusBadRequest {
			t.Fatalf("range %q = %d", body, res.Code)
		}
	}
	res := api1Request(http.MethodPut, "/api/ports/range", `{"start":1000,"end":2000}`, token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"start":1000`) {
		t.Fatalf("range valid = %d %s", res.Code, res.Body.String())
	}
	api1Corrupt(t, "port-manager")
	if res := api1Request(http.MethodPut, "/api/ports/range", `{"start":1000,"end":2000}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("range load error = %d", res.Code)
	}
	if err := putAppState("port-manager", `{"start":1,"end":65535,"notes":{},"reservations":{}}`); err != nil {
		t.Fatal(err)
	}
	api1BlockAppState(t, "port-manager")
	if res := api1Request(http.MethodPut, "/api/ports/range", `{"start":1000,"end":2000}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("range save error = %d", res.Code)
	}
}

func TestAPI1PortsNote(t *testing.T) {
	_, token := api1Setup(t)
	invalid := []string{"{bad", `{"port":0,"protocol":"tcp","note":"x"}`, `{"port":80,"protocol":"icmp","note":"x"}`, `{"port":80,"protocol":"tcp","note":"` + strings.Repeat("a", 201) + `"}`}
	for _, body := range invalid {
		if res := api1Request(http.MethodPut, "/api/ports/note", body, token); res.Code != http.StatusBadRequest {
			t.Fatalf("note %q = %d", body, res.Code)
		}
	}
	if res := api1Request(http.MethodPut, "/api/ports/note", `{"port":8080,"protocol":"tcp","note":" web "}`, token); res.Code != http.StatusOK {
		t.Fatalf("note set = %d %s", res.Code, res.Body.String())
	}
	state, err := loadPortManagerState()
	if err != nil || state.Notes["tcp:8080"] != "web" {
		t.Fatalf("note not stored: %#v, %v", state.Notes, err)
	}
	if res := api1Request(http.MethodPut, "/api/ports/note", `{"port":8080,"protocol":"tcp","note":"   "}`, token); res.Code != http.StatusOK {
		t.Fatalf("note clear = %d", res.Code)
	}
	state, err = loadPortManagerState()
	if err != nil || state.Notes["tcp:8080"] != "" {
		t.Fatalf("note not cleared: %#v, %v", state.Notes, err)
	}
	api1Corrupt(t, "port-manager")
	if res := api1Request(http.MethodPut, "/api/ports/note", `{"port":8080,"protocol":"tcp","note":"x"}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("note load error = %d", res.Code)
	}
	if err := putAppState("port-manager", `{"start":1,"end":65535,"notes":{},"reservations":{}}`); err != nil {
		t.Fatal(err)
	}
	api1BlockAppState(t, "port-manager")
	if res := api1Request(http.MethodPut, "/api/ports/note", `{"port":8080,"protocol":"tcp","note":"x"}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("note save error = %d", res.Code)
	}
}

func TestAPI1PortReservations(t *testing.T) {
	_, token := api1Setup(t)
	api1Docker(t, `if [ "$1" = "ps" ]; then exit 0; fi
exit 0`)
	invalid := []string{"{bad", `{"port":0,"protocol":"tcp","owner":"me"}`, `{"port":80,"protocol":"icmp","owner":"me"}`, `{"port":80,"protocol":"tcp","owner":"   "}`, `{"port":80,"protocol":"tcp","owner":"me","expiresInMinutes":-1}`, `{"port":80,"protocol":"tcp","owner":"me","expiresInMinutes":600000}`}
	for _, body := range invalid {
		if res := api1Request(http.MethodPost, "/api/ports/reservations", body, token); res.Code != http.StatusBadRequest {
			t.Fatalf("reservation %q = %d", body, res.Code)
		}
	}
	if res := api1Request(http.MethodPost, "/api/ports/reservations", `{"port":9000,"protocol":"tcp","owner":"me","expiresInMinutes":60}`, token); res.Code != http.StatusOK {
		t.Fatalf("reservation create = %d %s", res.Code, res.Body.String())
	}
	state, err := loadPortManagerState()
	if err != nil || state.Reservations["tcp:9000"] != "me" {
		t.Fatalf("reservation not stored: %#v, %v", state.Reservations, err)
	}
	// Duplicate reservation conflicts.
	if res := api1Request(http.MethodPost, "/api/ports/reservations", `{"port":9000,"protocol":"tcp","owner":"me"}`, token); res.Code != http.StatusConflict {
		t.Fatalf("reservation duplicate = %d", res.Code)
	}
	// DELETE reservation (no owner required).
	if res := api1Request(http.MethodDelete, "/api/ports/reservations", `{"port":9000,"protocol":"tcp"}`, token); res.Code != http.StatusOK {
		t.Fatalf("reservation delete = %d %s", res.Code, res.Body.String())
	}
	state, err = loadPortManagerState()
	if err != nil || state.Reservations["tcp:9000"] != "" {
		t.Fatalf("reservation not deleted: %#v, %v", state.Reservations, err)
	}
	// DELETE validation error.
	if res := api1Request(http.MethodDelete, "/api/ports/reservations", `{"port":99999,"protocol":"tcp"}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("reservation delete invalid = %d", res.Code)
	}
	// Load error.
	api1Corrupt(t, "port-manager")
	if res := api1Request(http.MethodPost, "/api/ports/reservations", `{"port":9000,"protocol":"tcp","owner":"me"}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("reservation load error = %d", res.Code)
	}
	if err := putAppState("port-manager", `{"start":1,"end":65535,"notes":{},"reservations":{}}`); err != nil {
		t.Fatal(err)
	}
	// Save error.
	api1BlockAppState(t, "port-manager")
	if res := api1Request(http.MethodPost, "/api/ports/reservations", `{"port":9001,"protocol":"tcp","owner":"me"}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("reservation save error = %d", res.Code)
	}
}

func TestAPI1PortReservationImport(t *testing.T) {
	_, token := api1Setup(t)
	api1Docker(t, `if [ "$1" = "ps" ]; then exit 0; fi
exit 0`)
	if res := api1Request(http.MethodPost, "/api/ports/reservations/import", "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("import bad json = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/ports/reservations/import", `{"reservations":[]}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("import empty = %d", res.Code)
	}
	many, _ := json.Marshal(map[string]any{"reservations": make([]portReservationRequest, 501)})
	if res := api1Request(http.MethodPost, "/api/ports/reservations/import", string(many), token); res.Code != http.StatusBadRequest {
		t.Fatalf("import too many = %d", res.Code)
	}
	res := api1Request(http.MethodPost, "/api/ports/reservations/import", `{"reservations":[{"port":9100,"protocol":"tcp","owner":"a"}]}`, token)
	if res.Code != http.StatusCreated || !strings.Contains(res.Body.String(), `"imported":1`) {
		t.Fatalf("import = %d %s", res.Code, res.Body.String())
	}
	// Conflict (already reserved).
	if res := api1Request(http.MethodPost, "/api/ports/reservations/import", `{"reservations":[{"port":9100,"protocol":"tcp","owner":"b"}]}`, token); res.Code != http.StatusConflict {
		t.Fatalf("import conflict = %d", res.Code)
	}
	api1Corrupt(t, "port-manager")
	if res := api1Request(http.MethodPost, "/api/ports/reservations/import", `{"reservations":[{"port":9101,"protocol":"tcp","owner":"a"}]}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("import load error = %d", res.Code)
	}
	if err := putAppState("port-manager", `{"start":1,"end":65535,"notes":{},"reservations":{}}`); err != nil {
		t.Fatal(err)
	}
	api1BlockAppState(t, "port-manager")
	if res := api1Request(http.MethodPost, "/api/ports/reservations/import", `{"reservations":[{"port":9102,"protocol":"tcp","owner":"a"}]}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("import save error = %d", res.Code)
	}
}

func TestAPI1ComposePreflight(t *testing.T) {
	_, token := api1Setup(t)
	api1Docker(t, `if [ "$1" = "compose" ]; then
  case "$*" in
    *"config --format json"*) printf '%s
' '{"services":{"app":{"image":"nginx:alpine"}}}' ;;
  esac
  exit 0
fi
exit 0`)
	if res := api1Request(http.MethodPost, "/api/compose/preflight", "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("preflight bad json = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/compose/preflight", `{"name":"Bad Name","yaml":"services: {}"}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("preflight invalid project = %d", res.Code)
	}
	res := api1Request(http.MethodPost, "/api/compose/preflight", `{"name":"demo","yaml":"services:\n  app:\n    image: nginx:alpine\n"}`, token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"valid":true`) {
		t.Fatalf("preflight = %d %s", res.Code, res.Body.String())
	}
}

func TestAPI1AutomationTasks(t *testing.T) {
	_, token := api1Setup(t)
	api1ResetAutomation(t)
	api1Docker(t, `case "$1" in
  ps) printf '%s
' '{"ID":"c1","Names":"web","Image":"nginx","State":"running","Status":"Up","Ports":"","Project":""}' ;;
  restart) exit 0 ;;
  *) exit 1 ;;
esac`)

	if res := api1Request(http.MethodGet, "/api/automation", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("automation unauthorized = %d", res.Code)
	}
	if res := api1Request(http.MethodGet, "/api/automation", "", token); res.Code != http.StatusOK {
		t.Fatalf("automation = %d %s", res.Code, res.Body.String())
	}

	// POST /automation/tasks
	if res := api1Request(http.MethodPost, "/api/automation/tasks", "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("task post bad json = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/automation/tasks", `{"name":"","type":"container-restart","enabled":true,"intervalMinutes":30,"targets":["web"]}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("task post invalid = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/automation/tasks", `{"name":"Img","type":"image-update","enabled":true,"intervalMinutes":30,"targets":["missing"]}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("task post missing target = %d", res.Code)
	}
	res := api1Request(http.MethodPost, "/api/automation/tasks", `{"name":"Restart","type":"container-restart","enabled":true,"intervalMinutes":30,"targets":["web"]}`, token)
	if res.Code != http.StatusOK {
		t.Fatalf("task post = %d %s", res.Code, res.Body.String())
	}
	var task scheduledTask
	if err := json.Unmarshal(res.Body.Bytes(), &task); err != nil || task.ID == "" {
		t.Fatalf("task post response = %s, %v", res.Body.String(), err)
	}

	// PUT /automation/tasks/:id
	if res := api1Request(http.MethodPut, "/api/automation/tasks/"+task.ID, "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("task put bad json = %d", res.Code)
	}
	if res := api1Request(http.MethodPut, "/api/automation/tasks/"+task.ID, `{"id":"other","name":"Restart","type":"container-restart","enabled":true,"intervalMinutes":30,"targets":["web"]}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("task put id mismatch = %d", res.Code)
	}
	if res := api1Request(http.MethodPut, "/api/automation/tasks/missing", `{"id":"missing","name":"Restart","type":"container-restart","enabled":true,"intervalMinutes":30,"targets":["web"]}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("task put missing = %d", res.Code)
	}
	res = api1Request(http.MethodPut, "/api/automation/tasks/"+task.ID, `{"id":"`+task.ID+`","name":"Restart 2","type":"container-restart","enabled":true,"intervalMinutes":45,"targets":["web"]}`, token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "Restart 2") {
		t.Fatalf("task put = %d %s", res.Code, res.Body.String())
	}

	// POST /automation/tasks/:id/run
	if res := api1Request(http.MethodPost, "/api/automation/tasks/missing/run", "", token); res.Code != http.StatusConflict {
		t.Fatalf("task run missing = %d", res.Code)
	}
	res = api1Request(http.MethodPost, "/api/automation/tasks/"+task.ID+"/run", "", token)
	if res.Code != http.StatusAccepted {
		t.Fatalf("task run = %d %s", res.Code, res.Body.String())
	}
	var runJob struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &runJob); err != nil || runJob.ID == "" {
		t.Fatalf("task run response = %s, %v", res.Body.String(), err)
	}
	api1WaitJob(t, runJob.ID)
	deadline := time.Now().Add(3 * time.Second)
	for {
		automationMu.Lock()
		running := automationRunning[task.ID]
		automationMu.Unlock()
		if !running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("automation task stayed running")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// DELETE
	if res := api1Request(http.MethodDelete, "/api/automation/tasks/missing", "", token); res.Code != http.StatusNotFound {
		t.Fatalf("task delete missing = %d", res.Code)
	}
	if res := api1Request(http.MethodDelete, "/api/automation/tasks/"+task.ID, "", token); res.Code != http.StatusOK {
		t.Fatalf("task delete = %d %s", res.Code, res.Body.String())
	}
}

func TestAPI1UpdaterEndpoints(t *testing.T) {
	_, token := api1Setup(t)
	api1ResetUpdater(t)

	if res := api1Request(http.MethodGet, "/api/updater", "", token); res.Code != http.StatusOK {
		t.Fatalf("updater = %d %s", res.Code, res.Body.String())
	}
	if res := api1Request(http.MethodPut, "/api/updater/settings", "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("updater settings bad json = %d", res.Code)
	}
	if res := api1Request(http.MethodPut, "/api/updater/settings", `{"enabled":true,"intervalMinutes":1,"delayMinutes":0,"excludedProjects":[]}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("updater settings invalid = %d", res.Code)
	}
	validSettings := `{"enabled":true,"intervalMinutes":60,"delayMinutes":0,"excludedProjects":["db","db"]}`
	res := api1Request(http.MethodPut, "/api/updater/settings", validSettings, token)
	if res.Code != http.StatusOK {
		t.Fatalf("updater settings = %d %s", res.Code, res.Body.String())
	}
	// Persist failure maps to 400.
	api1BlockAppState(t, "updater")
	if res := api1Request(http.MethodPut, "/api/updater/settings", validSettings, token); res.Code != http.StatusBadRequest {
		t.Fatalf("updater settings save error = %d", res.Code)
	}

	// Conflict when an update job is already running.
	updaterMu.Lock()
	updaterRunning = true
	updaterMu.Unlock()
	if res := api1Request(http.MethodPost, "/api/updater/check", "", token); res.Code != http.StatusConflict {
		t.Fatalf("updater check conflict = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/updater/run", "", token); res.Code != http.StatusConflict {
		t.Fatalf("updater run conflict = %d", res.Code)
	}
	updaterMu.Lock()
	updaterRunning = false
	updaterMu.Unlock()

	// Successful check and run jobs.
	for _, path := range []string{"/api/updater/check", "/api/updater/run"} {
		res := api1Request(http.MethodPost, path, "", token)
		if res.Code != http.StatusAccepted {
			t.Fatalf("%s = %d %s", path, res.Code, res.Body.String())
		}
		var item struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &item); err != nil || item.ID == "" {
			t.Fatalf("%s response = %s, %v", path, res.Body.String(), err)
		}
		api1WaitJob(t, item.ID)
		api1WaitUpdaterIdle(t)
	}
	// Run again to cover updateSettings persistence failure path on a second write
	// is not needed; trigger remains for updater key but no further writes occur.
}

func TestAPI1ContainersSummaryStorage(t *testing.T) {
	_, token := api1Setup(t)
	api1Docker(t, `case "$1" in
  ps)
    if [ -n "$API1_PS_FAIL" ]; then echo "denied" >&2; exit 1; fi
    if [ -n "$API1_PS_RUNNING" ]; then
      printf '%s
' '{"ID":"c1","Names":"web","Image":"nginx","State":"running","Status":"Up","Ports":"","Project":""}' '{"ID":"c2","Names":"db","Image":"postgres","State":"exited","Status":"Exited","Ports":"","Project":""}'
    fi
    exit 0 ;;
  container)
    if [ "$2" = "inspect" ]; then
      printf '%s
' '[{"Id":"c1","Name":"/web","Created":"2024-01-01T00:00:00Z","RestartCount":0,"Config":{"Image":"nginx","Env":["SECRET_KEY=abc"],"Labels":{}},"State":{"Status":"running"},"HostConfig":{"RestartPolicy":{"Name":"no"}},"Mounts":[],"NetworkSettings":{"Networks":{}}}]'
      exit 0
    fi
    exit 1 ;;
  *) exit 1 ;;
esac`)

	// /containers error path.
	t.Setenv("API1_PS_FAIL", "1")
	res := api1Request(http.MethodGet, "/api/containers", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"containers":[]`) {
		t.Fatalf("containers error = %d %s", res.Code, res.Body.String())
	}
	// /summary error path.
	res = api1Request(http.MethodGet, "/api/summary", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"containers":[]`) {
		t.Fatalf("summary error = %d %s", res.Code, res.Body.String())
	}
	t.Setenv("API1_PS_FAIL", "")
	t.Setenv("API1_PS_RUNNING", "1")

	res = api1Request(http.MethodGet, "/api/containers", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "web") {
		t.Fatalf("containers = %d %s", res.Code, res.Body.String())
	}
	res = api1Request(http.MethodGet, "/api/summary", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"total":2`) || !strings.Contains(res.Body.String(), `"running":1`) {
		t.Fatalf("summary = %d %s", res.Code, res.Body.String())
	}

	// Container details success and error.
	res = api1Request(http.MethodGet, "/api/containers/c1/details", "", token)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "SECRET_KEY=[已隐藏]") {
		t.Fatalf("container details = %d %s", res.Code, res.Body.String())
	}
	res = api1Request(http.MethodGet, "/api/containers/-bad/details", "", token)
	if res.Code != http.StatusBadGateway {
		t.Fatalf("container details invalid = %d %s", res.Code, res.Body.String())
	}

	// Storage.
	if res := api1Request(http.MethodGet, "/api/storage", "", token); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "writable") {
		t.Fatalf("storage = %d %s", res.Code, res.Body.String())
	}
	// /stats error path (fake docker exits non-zero for stats).
	if res := api1Request(http.MethodGet, "/api/stats", "", token); res.Code != http.StatusOK {
		t.Fatalf("stats error = %d %s", res.Code, res.Body.String())
	}
}

type api1DeleteHeaderWriter struct {
	*httptest.ResponseRecorder
	jobID   string
	deleted bool
}

func (w *api1DeleteHeaderWriter) Header() http.Header {
	if !w.deleted {
		w.deleted = true
		if db, err := database(); err == nil {
			_, _ = db.Exec("DELETE FROM jobs WHERE id=?", w.jobID)
		}
	}
	return w.ResponseRecorder.Header()
}

func TestAPI1JobEventsStreaming(t *testing.T) {
	_, token := api1Setup(t)

	// Job disappears between the existence check and the first loop read.
	gone, err := newJob("compose-deploy", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateJob(gone.ID, "running", "running", nil); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/jobs/"+gone.ID+"/events", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	writer := &api1DeleteHeaderWriter{ResponseRecorder: httptest.NewRecorder(), jobID: gone.ID}
	api(writer, req)
	if writer.Code != http.StatusOK {
		t.Fatalf("vanishing job events = %d", writer.Code)
	}

	// Request context cancelled while waiting between events.
	waiting, err := newJob("compose-deploy", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateJob(waiting.ID, "running", "running", nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancelReq := httptest.NewRequest(http.MethodGet, "/api/jobs/"+waiting.ID+"/events", nil).WithContext(ctx)
	cancelReq.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	go func() {
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	cancelRec := httptest.NewRecorder()
	api(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusOK || !strings.Contains(cancelRec.Body.String(), "event: job") {
		t.Fatalf("cancelled events = %d %s", cancelRec.Code, cancelRec.Body.String())
	}

	// Job transitions to terminal after one waiting cycle (covers time.After path).
	changing, err := newJob("compose-deploy", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateJob(changing.ID, "running", "running", nil); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		_ = updateJob(changing.ID, "succeeded", "done", nil)
	}()
	changeReq := httptest.NewRequest(http.MethodGet, "/api/jobs/"+changing.ID+"/events", nil)
	changeReq.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	changeRec := httptest.NewRecorder()
	api(changeRec, changeReq)
	if changeRec.Code != http.StatusOK || strings.Count(changeRec.Body.String(), "event: job") < 2 {
		t.Fatalf("changing events = %d %s", changeRec.Code, changeRec.Body.String())
	}
}

func TestAPI1RegistriesVersionAndMirrors(t *testing.T) {
	_, token := api1Setup(t)

	// GET /registries success.
	if res := api1Request(http.MethodGet, "/api/registries", "", token); res.Code != http.StatusOK {
		t.Fatalf("registries = %d %s", res.Code, res.Body.String())
	}
	if res := api1Request(http.MethodGet, "/api/registries", "", ""); res.Code != http.StatusUnauthorized {
		t.Fatalf("registries unauthorized = %d", res.Code)
	}
	// GET /registries corrupt state -> 500.
	api1Corrupt(t, "registry-settings")
	if res := api1Request(http.MethodGet, "/api/registries", "", token); res.Code != http.StatusInternalServerError {
		t.Fatalf("registries corrupt = %d", res.Code)
	}
	if err := putAppState("registry-settings", `{"mirrors":[]}`); err != nil {
		t.Fatal(err)
	}

	// /registries/mirrors validation.
	if res := api1Request(http.MethodPut, "/api/registries/mirrors", "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("mirrors bad json = %d", res.Code)
	}
	many, _ := json.Marshal(map[string]any{"mirrors": make([]string, 21)})
	if res := api1Request(http.MethodPut, "/api/registries/mirrors", string(many), token); res.Code != http.StatusBadRequest {
		t.Fatalf("mirrors too many = %d", res.Code)
	}
	if res := api1Request(http.MethodPut, "/api/registries/mirrors", `{"mirrors":["-bad"]}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("mirrors invalid = %d", res.Code)
	}
	res := api1Request(http.MethodPut, "/api/registries/mirrors", `{"mirrors":["https://mirror.example/","mirror.example"]}`, token)
	if res.Code != http.StatusOK {
		t.Fatalf("mirrors = %d %s", res.Code, res.Body.String())
	}
	var mirrorResp struct {
		Mirrors []string `json:"mirrors"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &mirrorResp); err != nil || len(mirrorResp.Mirrors) != 1 || mirrorResp.Mirrors[0] != "https://mirror.example" {
		t.Fatalf("mirrors response = %s, %v", res.Body.String(), err)
	}
	api1BlockAppState(t, "registry-settings")
	if res := api1Request(http.MethodPut, "/api/registries/mirrors", `{"mirrors":["https://mirror.example"]}`, token); res.Code != http.StatusInternalServerError {
		t.Fatalf("mirrors save error = %d", res.Code)
	}
}

func TestAPI1RegistryLoginAndRemove(t *testing.T) {
	_, token := api1Setup(t)
	api1Docker(t, `if [ "$1" = "login" ]; then
  if [ -n "$API1_LOGIN_FAIL" ]; then echo "login failed" >&2; exit 1; fi
  printf '%s' '{"auths":{"reg.example":{"username":"user","auth":"abc"}}}' > "$DOCKER_CONFIG/config.json"
  exit 0
fi
if [ "$1" = "logout" ]; then
  if [ -n "$API1_LOGOUT_FAIL" ]; then echo "logout failed" >&2; exit 1; fi
  exit 0
fi
exit 1`)

	if res := api1Request(http.MethodPost, "/api/registries/login", "{bad", token); res.Code != http.StatusBadRequest {
		t.Fatalf("login bad json = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/registries/login", `{"registry":"reg.example","username":"","password":"x"}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("login empty user = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/registries/login", `{"registry":"reg.example","username":"u","password":""}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("login empty password = %d", res.Code)
	}
	if res := api1Request(http.MethodPost, "/api/registries/login", `{"registry":"-bad","username":"u","password":"x"}`, token); res.Code != http.StatusBadRequest {
		t.Fatalf("login invalid registry = %d", res.Code)
	}
	// Login command failure -> 502.
	t.Setenv("API1_LOGIN_FAIL", "1")
	if res := api1Request(http.MethodPost, "/api/registries/login", `{"registry":"reg.example","username":"u","password":"x"}`, token); res.Code != http.StatusBadGateway {
		t.Fatalf("login docker failure = %d", res.Code)
	}
	t.Setenv("API1_LOGIN_FAIL", "")
	// Successful login, then list registries, then remove.
	if res := api1Request(http.MethodPost, "/api/registries/login", `{"registry":"https://reg.example","username":"u","password":"x"}`, token); res.Code != http.StatusOK {
		t.Fatalf("login = %d %s", res.Code, res.Body.String())
	}
	if res := api1Request(http.MethodGet, "/api/registries", "", token); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "reg.example") {
		t.Fatalf("registries after login = %d %s", res.Code, res.Body.String())
	}
	if res := api1Request(http.MethodDelete, "/api/registries/-bad", "", token); res.Code != http.StatusBadRequest {
		t.Fatalf("remove invalid = %d", res.Code)
	}
	// Remove fails -> 502.
	t.Setenv("API1_LOGOUT_FAIL", "1")
	if res := api1Request(http.MethodDelete, "/api/registries/reg.example", "", token); res.Code != http.StatusBadGateway {
		t.Fatalf("remove docker failure = %d", res.Code)
	}
	t.Setenv("API1_LOGOUT_FAIL", "")
	// Remove success.
	if res := api1Request(http.MethodDelete, "/api/registries/reg.example", "", token); res.Code != http.StatusOK {
		t.Fatalf("remove = %d %s", res.Code, res.Body.String())
	}
}
