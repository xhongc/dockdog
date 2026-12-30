package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func auResetState(t *testing.T) {
	t.Helper()
	updaterMu.Lock()
	savedUpdater, savedRunning := updater, updaterRunning
	updater = updaterState{Settings: updaterSettings{IntervalMinutes: 360, ExcludedProjects: []string{}}, History: []updateItem{}, FirstSeen: map[string]time.Time{}}
	updaterRunning = false
	updaterMu.Unlock()
	automationMu.Lock()
	savedAutomation, savedAutomationRunning := automation, automationRunning
	automation = automationState{Tasks: []scheduledTask{}}
	automationRunning = map[string]bool{}
	automationMu.Unlock()
	sessionMu.Lock()
	savedSessions := sessions
	sessions = map[string]adminSession{}
	sessionMu.Unlock()
	t.Cleanup(func() {
		updaterMu.Lock()
		updater, updaterRunning = savedUpdater, savedRunning
		updaterMu.Unlock()
		automationMu.Lock()
		automation, automationRunning = savedAutomation, savedAutomationRunning
		automationMu.Unlock()
		sessionMu.Lock()
		sessions = savedSessions
		sessionMu.Unlock()
	})
}

func auUseDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	return dir
}

func auUseBlockedDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", blocked)
	return blocked
}

func auInstallFakeDocker(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

const auDockerScript = `
case "$1" in
  image)
    if [ "$2" = "inspect" ]; then
      if [ -n "$AU_IMAGE_FAIL" ]; then exit 1; fi
      printf '%s' '[{"Id":"sha256:local","RepoDigests":["repo/image@sha256:old"],"Os":"linux","Architecture":"amd64"}]'
      exit 0
    fi ;;
  manifest)
    if [ -n "$AU_MANIFEST_FAIL" ]; then exit 1; fi
    if [ -n "$AU_MANIFEST_SAME" ]; then
      printf '%s' '[{"Descriptor":{"digest":"sha256:old","platform":{"os":"linux","architecture":"amd64"}},"SchemaV2Manifest":{"config":{"digest":"sha256:cfg"}}}]'
    else
      printf '%s' '[{"Descriptor":{"digest":"sha256:new","platform":{"os":"linux","architecture":"amd64"}},"SchemaV2Manifest":{"config":{"digest":"sha256:cfg"}}}]'
    fi
    exit 0 ;;
  volume)
    if [ -n "$AU_VOLUME_FAIL" ]; then exit 1; fi
    exit 0 ;;
  restart)
    if [ -n "$AU_RESTART_FAIL" ]; then exit 1; fi
    exit 0 ;;
  run)
    cat "$AU_TAR_PATH"
    exit 0 ;;
  ps)
    if [ -n "$AU_PS_FAIL" ]; then exit 1; fi
    printf '%s\n' '{"ID":"c1","Names":"web","Image":"nginx","State":"running","Status":"Up","Ports":"","Project":"proj"}'
    exit 0 ;;
  stats)
    printf '%s
' '{"Name":"web","CPUPerc":"95.5%","MemUsage":"10MiB / 1GiB","MemPerc":"91.2%"}'
    exit 0 ;;
  compose)
    if [ -n "$AU_COMPOSE_FAIL" ]; then
      case "$*" in
        *"config --format json"*) ;;
        *) exit 1 ;;
      esac
    fi
    case "$*" in
      *"config --format json"*) printf '%s
' '{"services":{"web":{}}}' ;;
      *"ps --all --format json"*) printf '%s
' '[{"Service":"web","State":"running"}]' ;;
    esac
    exit 0 ;;
esac
exit 1
`

func auInstallMainFakeDocker(t *testing.T) {
	t.Helper()
	auInstallFakeDocker(t, auDockerScript)
}

func auWriteTarGz(t *testing.T) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	payload := []byte("hello")
	if err := tw.WriteHeader(&tar.Header{Name: "./data.txt", Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(payload))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sample.tar.gz")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func auExec(t *testing.T, query string, args ...any) {
	t.Helper()
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func auFailAppState(t *testing.T) {
	t.Helper()
	auExec(t, `CREATE TRIGGER IF NOT EXISTS au_fail_app_state_insert BEFORE INSERT ON app_state BEGIN SELECT RAISE(ABORT, 'app state blocked'); END`)
	auExec(t, `CREATE TRIGGER IF NOT EXISTS au_fail_app_state_update BEFORE UPDATE ON app_state BEGIN SELECT RAISE(ABORT, 'app state blocked'); END`)
}

func auFailJobs(t *testing.T) {
	t.Helper()
	auExec(t, `CREATE TRIGGER IF NOT EXISTS au_fail_jobs_insert BEFORE INSERT ON jobs BEGIN SELECT RAISE(ABORT, 'jobs blocked'); END`)
}

func auWaitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func auAdminRequest(t *testing.T, method, path, body string, cookie *http.Cookie) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handled := handleAdminAPI(rec, req, strings.TrimPrefix(req.URL.Path, "/api"))
	return rec, handled
}

func TestAUAdminPasswordAndSessions(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	t.Setenv("DOCKDOG_PASSWORD", "")
	if authenticationEnabled() {
		t.Fatal("authentication should be disabled without password")
	}
	if err := validateStartupAuthentication(); err == nil {
		t.Fatal("expected startup authentication error")
	}
	if err := saveAdminPassword("short"); err == nil {
		t.Fatal("expected short password rejection")
	}
	if err := saveAdminPassword(strings.Repeat("a", 1025)); err == nil {
		t.Fatal("expected long password rejection")
	}
	if err := saveAdminPassword("valid-password-123"); err != nil {
		t.Fatal(err)
	}
	if !authenticationEnabled() {
		t.Fatal("authentication should be enabled")
	}
	if err := validateStartupAuthentication(); err != nil {
		t.Fatal(err)
	}
	if !verifyAdminPassword("valid-password-123") || verifyAdminPassword("wrong-password") {
		t.Fatal("stored password verification mismatch")
	}
	if err := putAppState("admin-password", "not-json"); err != nil {
		t.Fatal(err)
	}
	if verifyAdminPassword("valid-password-123") {
		t.Fatal("malformed credential accepted")
	}
	if err := putAppState("admin-password", `{"salt":"!!!","hash":"!!!"}`); err != nil {
		t.Fatal(err)
	}
	if verifyAdminPassword("x") {
		t.Fatal("invalid base64 credential accepted")
	}
	shortB64 := "c2hvcnQ"
	if err := putAppState("admin-password", `{"salt":"`+shortB64+`","hash":"`+shortB64+`"}`); err != nil {
		t.Fatal(err)
	}
	if verifyAdminPassword("x") {
		t.Fatal("wrong-length credential accepted")
	}

	auExec(t, `DELETE FROM app_state WHERE key='admin-password'`)
	t.Setenv("DOCKDOG_PASSWORD", "env-password")
	if err := validateStartupAuthentication(); err != nil {
		t.Fatal(err)
	}
	if !verifyAdminPassword("env-password") || verifyAdminPassword("other") {
		t.Fatal("environment password verification mismatch")
	}

	current := createSession()
	other := createSession()
	defer revokeSession(current)
	defer revokeSession(other)
	sessionMu.Lock()
	sessions["expired-token"] = adminSession{ID: "expired", ExpiresAt: time.Now().Add(-time.Hour), CreatedAt: time.Now().Add(-2 * time.Hour)}
	sessions["future-token"] = adminSession{ID: "future", ExpiresAt: time.Now().Add(time.Hour), CreatedAt: time.Now()}
	sessionMu.Unlock()
	list := listAdminSessions(current)
	if len(list) != 3 {
		t.Fatalf("sessions = %d, want 3", len(list))
	}
	foundCurrent := false
	for _, item := range list {
		if item["id"] == "expired" {
			t.Fatal("expired session listed")
		}
		if item["current"] == true {
			foundCurrent = true
		}
	}
	if !foundCurrent {
		t.Fatal("current session flag missing")
	}
	if revokeAdminSession("does-not-exist") {
		t.Fatal("revoked nonexistent session")
	}
	if !revokeAdminSession(sessions[other].ID) {
		t.Fatal("failed to revoke existing session")
	}
	if removed := revokeOtherAdminSessions(current); removed != 2 {
		t.Fatalf("other sessions removed = %d, want 2", removed)
	}
}

func TestAUAdminPasswordBlockedStore(t *testing.T) {
	auResetState(t)
	auUseBlockedDataDir(t)
	t.Setenv("DOCKDOG_PASSWORD", "")
	if !authenticationEnabled() {
		t.Fatal("auth should fail closed")
	}
	if err := validateStartupAuthentication(); err == nil {
		t.Fatal("expected blocked-store startup error")
	}
	if err := saveAdminPassword("valid-password-123"); err == nil {
		t.Fatal("expected save failure")
	}
	if verifyAdminPassword("valid-password-123") {
		t.Fatal("expected verify failure on blocked store")
	}
	recordAudit(nil, "blocked", "x")
	if _, err := listAuditEvents(); err == nil {
		t.Fatal("expected list audit failure")
	}
}

func TestAUAuditEvents(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	recordAudit(req, "test.action", "detail-1")
	recordAudit(nil, "test.nil", "detail-2")
	events, err := listAuditEvents()
	if err != nil || len(events) != 2 {
		t.Fatalf("events = %+v, err = %v", events, err)
	}
	if events[0].Action != "test.nil" || events[1].Remote != "10.0.0.1:1234" {
		t.Fatalf("unexpected events: %+v", events)
	}
	auExec(t, `DELETE FROM audit_events`)
	auExec(t, `DROP TABLE audit_events`)
	auExec(t, `CREATE TABLE audit_events (id INTEGER PRIMARY KEY AUTOINCREMENT, action TEXT, detail TEXT, remote TEXT, created_at TEXT)`)
	auExec(t, `INSERT INTO audit_events(action,detail,remote,created_at) VALUES('a','b','c','not-a-number')`)
	if _, err := listAuditEvents(); err == nil {
		t.Fatal("expected scan error")
	}
	auExec(t, `DROP TABLE audit_events`)
	if _, err := listAuditEvents(); err == nil {
		t.Fatal("expected query error")
	}
}

func TestAUAdminSecurityAndNotificationsAPI(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	t.Setenv("DOCKDOG_PASSWORD", "old-password")
	current := createSession()
	other := createSession()
	currentCookie := &http.Cookie{Name: "dockdog_session", Value: current}

	rec, handled := auAdminRequest(t, http.MethodPut, "/api/security/password", "not-json", currentCookie)
	if !handled || rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad body password rotation = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/security/password", `{"current":"wrong","new":"new-password-123"}`, currentCookie)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong current password = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/security/password", `{"current":"old-password","new":"short"}`, currentCookie)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("short new password = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/security/password", `{"current":"old-password","new":"new-password-123"}`, currentCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("password rotation = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := sessions[other]; ok {
		t.Fatal("other session not revoked")
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/security/password", `{"current":"new-password-123","new":"new-password-456"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("password rotation without cookie = %d: %s", rec.Code, rec.Body.String())
	}

	createSession()
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/security/sessions", "", currentCookie)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sessions"`) {
		t.Fatalf("list sessions = %d: %s", rec.Code, rec.Body.String())
	}
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/security/sessions", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list sessions no cookie = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPost, "/api/security/sessions/revoke-others", "", currentCookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke others = %d", rec.Code)
	}
	createSession()
	rec, _ = auAdminRequest(t, http.MethodPost, "/api/security/sessions/revoke-others", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke others no cookie = %d", rec.Code)
	}
	current = createSession()
	currentCookie = &http.Cookie{Name: "dockdog_session", Value: current}

	// current session cannot be deleted
	sessionMu.RLock()
	currentID := sessions[current].ID
	sessionMu.RUnlock()
	rec, _ = auAdminRequest(t, http.MethodDelete, "/api/security/sessions/"+currentID, "", currentCookie)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete current session = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodDelete, "/api/security/sessions/missing", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete missing session = %d", rec.Code)
	}
	victim := createSession()
	sessionMu.RLock()
	victimID := sessions[victim].ID
	sessionMu.RUnlock()
	rec, _ = auAdminRequest(t, http.MethodDelete, "/api/security/sessions/"+victimID, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete session = %d: %s", rec.Code, rec.Body.String())
	}

	rec, _ = auAdminRequest(t, http.MethodGet, "/api/security/audit", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"events"`) {
		t.Fatalf("audit = %d: %s", rec.Code, rec.Body.String())
	}

	rec, _ = auAdminRequest(t, http.MethodGet, "/api/notifications", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatalf("notifications default = %d: %s", rec.Code, rec.Body.String())
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/notifications", "bad", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("notifications bad body = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/notifications", `{"webhookUrl":"ftp://example.test/x","failure":true}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("notifications invalid url = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/notifications", `{"webhookUrl":"","success":true,"failure":true}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("notifications empty = %d: %s", rec.Code, rec.Body.String())
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/notifications", `{"webhookUrl":"https://notify.example.test/hook","success":true,"failure":true}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":true`) {
		t.Fatalf("notifications valid = %d: %s", rec.Code, rec.Body.String())
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/notifications", `{"webhookUrl":"","success":false,"failure":true}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":true`) {
		t.Fatalf("notifications preserve = %d: %s", rec.Code, rec.Body.String())
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/notifications", `{"webhookUrl":"","clear":true,"success":false,"failure":true}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatalf("notifications clear = %d: %s", rec.Code, rec.Body.String())
	}
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/notifications", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("notifications get = %d", rec.Code)
	}

	rec, _ = auAdminRequest(t, http.MethodPost, "/api/notifications/test", "", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("test without webhook = %d", rec.Code)
	}
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer ok.Close()
	if err := saveNotificationSettings(notificationSettings{WebhookURL: ok.URL, Success: true, Failure: true}); err != nil {
		t.Fatal(err)
	}
	rec, _ = auAdminRequest(t, http.MethodPost, "/api/notifications/test", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("test webhook = %d: %s", rec.Code, rec.Body.String())
	}
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer fail.Close()
	if err := saveNotificationSettings(notificationSettings{WebhookURL: fail.URL, Failure: true}); err != nil {
		t.Fatal(err)
	}
	rec, _ = auAdminRequest(t, http.MethodPost, "/api/notifications/test", "", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("failing webhook = %d", rec.Code)
	}
	if err := putAppState("notifications", "{bad"); err != nil {
		t.Fatal(err)
	}
	rec, _ = auAdminRequest(t, http.MethodPost, "/api/notifications/test", "", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("broken stored notifications = %d", rec.Code)
	}

	if err := putAppState("monitoring", "{bad"); err != nil {
		t.Fatal(err)
	}
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/monitoring/settings", "", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("monitoring settings broken = %d", rec.Code)
	}
	if err := putAppState("monitoring", `{"cpuPercent":85,"memoryPercent":80}`); err != nil {
		t.Fatal(err)
	}
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/monitoring/settings", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cpuPercent":85`) {
		t.Fatalf("monitoring settings = %d: %s", rec.Code, rec.Body.String())
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/monitoring/settings", "bad", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("monitoring invalid body = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/monitoring/settings", `{"cpuPercent":200,"memoryPercent":50}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("monitoring out of range = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/monitoring/settings", `{"cpuPercent":75,"memoryPercent":65}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("monitoring valid = %d: %s", rec.Code, rec.Body.String())
	}

	rec, _ = auAdminRequest(t, http.MethodGet, "/api/monitoring/history", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("history default = %d: %s", rec.Code, rec.Body.String())
	}
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/monitoring/history?hours=0", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("history zero = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/monitoring/history?hours=abc", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("history invalid = %d", rec.Code)
	}

	auInstallMainFakeDocker(t)
	t.Setenv("AU_TAR_PATH", auWriteTarGz(t))
	rec, _ = auAdminRequest(t, http.MethodPost, "/api/monitoring/sample", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("monitoring sample = %d: %s", rec.Code, rec.Body.String())
	}

	rec, handled = auAdminRequest(t, http.MethodGet, "/api/unknown", "", nil)
	if handled || rec.Code != http.StatusOK {
		t.Fatalf("unknown handled=%v code=%d", handled, rec.Code)
	}
}

func TestAUAdminAPIErrorBranches(t *testing.T) {
	auResetState(t)
	auUseBlockedDataDir(t)
	rec, _ := auAdminRequest(t, http.MethodGet, "/api/security/audit", "", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("audit blocked = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/notifications", "", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("notifications blocked = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPost, "/api/notifications/test", "", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("notifications test blocked = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/notifications", `{"webhookUrl":"https://example.test/hook","failure":true}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("notifications save blocked = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodGet, "/api/monitoring/settings", "", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("monitoring get blocked = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPut, "/api/monitoring/settings", `{"cpuPercent":50,"memoryPercent":50}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("monitoring save blocked = %d", rec.Code)
	}
	rec, _ = auAdminRequest(t, http.MethodPost, "/api/monitoring/sample", "", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("monitoring sample blocked = %d", rec.Code)
	}
}

func TestAUAdminSettingsAndMonitoring(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	t.Setenv("DOCKDOG_PASSWORD", "configured")
	if !authenticationEnabled() {
		t.Fatal("environment password should enable authentication")
	}
	urlCases := []struct {
		raw  string
		want bool
	}{
		{"https://example.test/hook", true},
		{"http://example.test:8080/hook", true},
		{"", false},
		{"ftp://example.test/hook", false},
		{"http://", false},
		{"http://user:pass@example.test/hook", false},
		{"https://example.test/" + strings.Repeat("a", 2100), false},
	}
	for _, tc := range urlCases {
		if got := validWebhookURL(tc.raw); got != tc.want {
			t.Fatalf("validWebhookURL(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
	if err := saveNotificationSettings(notificationSettings{WebhookURL: "ftp://bad"}); err == nil {
		t.Fatal("expected invalid webhook rejection")
	}
	if err := putAppState("notifications", "{bad"); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadNotificationSettings()
	if err == nil || !loaded.Failure || loaded.WebhookURL != "" {
		t.Fatalf("broken notification settings = %+v, %v", loaded, err)
	}
	if err := putAppState("monitoring", "{bad"); err != nil {
		t.Fatal(err)
	}
	mon, err := loadMonitoringSettings()
	if err == nil || mon.CPUPercent != 90 || mon.MemoryPercent != 90 {
		t.Fatalf("broken monitoring settings = %+v, %v", mon, err)
	}
	for _, bad := range []monitoringSettings{{CPUPercent: -1}, {CPUPercent: 101}, {MemoryPercent: -1}, {MemoryPercent: 101}} {
		if err := saveMonitoringSettings(bad); err == nil {
			t.Fatalf("expected monitoring range error for %+v", bad)
		}
	}
	if err := saveMonitoringSettings(monitoringSettings{CPUPercent: 80, MemoryPercent: 70}); err != nil {
		t.Fatal(err)
	}
	if loaded, err := loadMonitoringSettings(); err != nil || loaded.CPUPercent != 80 || loaded.MemoryPercent != 70 {
		t.Fatalf("loaded monitoring = %+v, %v", loaded, err)
	}
	if percentValue("12.5%") != 12.5 || percentValue(" 30 ") != 30 || percentValue("bad") != 0 {
		t.Fatal("percentValue mismatch")
	}

	if err := postWebhook(notificationSettings{}, "test", "x"); err == nil {
		t.Fatal("expected missing webhook error")
	}
	if err := postWebhook(notificationSettings{WebhookURL: "://bad"}, "test", "x"); err == nil {
		t.Fatal("expected invalid request URL error")
	}
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	if err := postWebhook(notificationSettings{WebhookURL: closedURL}, "test", "x"); err == nil {
		t.Fatal("expected connection error")
	}
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer failing.Close()
	if err := postWebhook(notificationSettings{WebhookURL: failing.URL}, "test", "x"); err == nil {
		t.Fatal("expected non-2xx error")
	}
	working := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer working.Close()
	if err := postWebhook(notificationSettings{WebhookURL: working.URL}, "test", "x"); err != nil {
		t.Fatal(err)
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, working.URL, http.StatusFound)
	}))
	defer redirect.Close()
	if err := postWebhook(notificationSettings{WebhookURL: redirect.URL}, "test", "x"); err == nil {
		t.Fatal("expected redirect response to be treated as non-2xx")
	}

	if err := saveNotificationSettings(notificationSettings{WebhookURL: closedURL, Failure: true}); err != nil {
		t.Fatal(err)
	}
	notifyEvent("failure", "container exploded")
	auWaitFor(t, time.Second, func() bool {
		events, err := listAuditEvents()
		if err != nil {
			return false
		}
		for _, event := range events {
			if event.Action == "notification.failed" {
				return true
			}
		}
		return false
	})
	// Event filtered out by settings: must not schedule a webhook call.
	if err := saveNotificationSettings(notificationSettings{WebhookURL: closedURL, Success: false, Failure: false}); err != nil {
		t.Fatal(err)
	}
	notifyEvent("success", "ignored")
}

func TestAUCollectMonitoringSample(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	auInstallFakeDocker(t, "exit 1\n")
	if err := collectMonitoringSample(); err == nil {
		t.Fatal("expected docker error")
	}

	auInstallMainFakeDocker(t)
	t.Setenv("AU_TAR_PATH", auWriteTarGz(t))
	if err := saveMonitoringSettings(monitoringSettings{CPUPercent: 90, MemoryPercent: 90}); err != nil {
		t.Fatal(err)
	}
	if err := putAppState("monitoring-alerts", "{bad"); err != nil {
		t.Fatal(err)
	}
	if err := collectMonitoringSample(); err != nil {
		t.Fatal(err)
	}
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM metric_samples").Scan(&count); err != nil || count != 1 {
		t.Fatalf("metric samples = %d, err = %v", count, err)
	}
	if err := collectMonitoringSample(); err != nil {
		t.Fatal(err)
	}
	if err := saveMonitoringSettings(monitoringSettings{CPUPercent: 0, MemoryPercent: 0}); err != nil {
		t.Fatal(err)
	}
	if err := collectMonitoringSample(); err != nil {
		t.Fatal(err)
	}
	history, err := monitoringHistory(24)
	if err != nil || len(history["web"]) == 0 {
		t.Fatalf("history = %+v, err = %v", history, err)
	}
	if _, err := monitoringHistory(0); err == nil {
		t.Fatal("expected low hours error")
	}
	if _, err := monitoringHistory(169); err == nil {
		t.Fatal("expected high hours error")
	}
	// Delete failure inside transaction.
	auExec(t, `INSERT INTO metric_samples(container,cpu_percent,memory_percent,sampled_at) VALUES('old',0,0,1)`)
	auExec(t, `CREATE TRIGGER au_fail_metric_delete BEFORE DELETE ON metric_samples BEGIN SELECT RAISE(ABORT, 'delete blocked'); END`)
	if err := collectMonitoringSample(); err == nil {
		t.Fatal("expected delete failure")
	}
	auExec(t, `DROP TRIGGER au_fail_metric_delete`)
	// Load monitoring settings failure after commit.
	if err := putAppState("monitoring", "{bad"); err != nil {
		t.Fatal(err)
	}
	if err := collectMonitoringSample(); err == nil {
		t.Fatal("expected settings load failure")
	}
	if err := saveMonitoringSettings(monitoringSettings{CPUPercent: 90, MemoryPercent: 90}); err != nil {
		t.Fatal(err)
	}
	// Insert failure due to broken schema.
	auExec(t, `DROP TABLE metric_samples`)
	auExec(t, `CREATE TABLE metric_samples (container TEXT)`)
	if err := collectMonitoringSample(); err == nil {
		t.Fatal("expected insert failure")
	}
	if _, err := monitoringHistory(24); err == nil {
		t.Fatal("expected history query failure")
	}
	// Scan failure in history.
	auExec(t, `DROP TABLE metric_samples`)
	auExec(t, `CREATE TABLE metric_samples (container TEXT, cpu_percent REAL, memory_percent REAL, sampled_at TEXT)`)
	auExec(t, `INSERT INTO metric_samples VALUES('web', 1, 2, 'bad')`)
	if _, err := monitoringHistory(24); err == nil {
		t.Fatal("expected history scan failure")
	}
}

func TestAUCollectMonitoringBlocked(t *testing.T) {
	auResetState(t)
	dir := t.TempDir()
	auInstallMainFakeDocker(t)
	t.Setenv("AU_TAR_PATH", auWriteTarGz(t))
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	if err := os.MkdirAll(filepath.Join(dir, "dockdog.db"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := collectMonitoringSample(); err == nil {
		t.Fatal("expected database error")
	}
	if _, err := monitoringHistory(24); err == nil {
		t.Fatal("expected history database error")
	}
}

func TestAUCollectMonitoringBeginError(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	auInstallMainFakeDocker(t)
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := collectMonitoringSample(); err == nil {
		t.Fatal("expected transaction begin error")
	}
}

func TestAUUpdaterStateAndSettings(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	if err := loadUpdater(); err != nil {
		t.Fatal(err)
	}
	raw := `{"settings":{},"history":null,"firstSeen":null}`
	if err := putAppState("updater", raw); err != nil {
		t.Fatal(err)
	}
	if err := loadUpdater(); err != nil {
		t.Fatal(err)
	}
	updaterMu.Lock()
	got := updater
	updaterMu.Unlock()
	if got.Settings.IntervalMinutes != 360 || got.History == nil || got.Settings.ExcludedProjects == nil || got.FirstSeen == nil {
		t.Fatalf("updater defaults = %+v", got)
	}
	if err := putAppState("updater", "{bad"); err != nil {
		t.Fatal(err)
	}
	if err := loadUpdater(); err == nil {
		t.Fatal("expected corrupt updater error")
	}
	invalidSettings := []updaterSettings{
		{IntervalMinutes: 14},
		{IntervalMinutes: 10081},
		{IntervalMinutes: 60, DelayMinutes: -1},
		{IntervalMinutes: 60, DelayMinutes: 10081},
		{IntervalMinutes: 60, ExcludedProjects: []string{"bad name"}},
	}
	for _, settings := range invalidSettings {
		if validUpdaterSettings(settings) {
			t.Fatalf("settings %+v should be invalid", settings)
		}
		if err := updateSettings(settings); err == nil {
			t.Fatalf("updateSettings %+v should fail", settings)
		}
	}
	valid := updaterSettings{IntervalMinutes: 60, DelayMinutes: 5, ExcludedProjects: []string{"b", "a", "b"}}
	if !validUpdaterSettings(valid) {
		t.Fatal("valid settings rejected")
	}
	if err := updateSettings(valid); err != nil {
		t.Fatal(err)
	}
	updaterMu.Lock()
	if len(updater.Settings.ExcludedProjects) != 2 || updater.Settings.ExcludedProjects[0] != "a" || updater.Settings.ExcludedProjects[1] != "b" {
		t.Fatalf("excluded projects not normalized: %+v", updater.Settings.ExcludedProjects)
	}
	updater.History = make([]updateItem, 100)
	updaterMu.Unlock()
	recordUpdate(updateItem{Project: "p", Status: "new"})
	snapshot := updaterSnapshot()
	items := snapshot["history"].([]updateItem)
	if len(items) != 100 || items[0].Status != "new" {
		t.Fatalf("history trim failed: len=%d", len(items))
	}

	updaterMu.Lock()
	updater.Settings.ExcludedProjects = []string{}
	updaterMu.Unlock()
	if err := setProjectAutoUpdate("bad name", true); err == nil {
		t.Fatal("expected invalid project name error")
	}
	if err := setProjectAutoUpdate("missing", true); err == nil {
		t.Fatal("expected missing project error")
	}
	if err := saveProject("proj", "services:\n  web:\n    image: repo/image:latest\n"); err != nil {
		t.Fatal(err)
	}
	if err := setProjectAutoUpdate("proj", false); err != nil {
		t.Fatal(err)
	}
	if err := setProjectAutoUpdate("proj", false); err != nil {
		t.Fatal(err)
	}
	updaterMu.Lock()
	excluded := append([]string{}, updater.Settings.ExcludedProjects...)
	updaterMu.Unlock()
	if len(excluded) != 1 || excluded[0] != "proj" {
		t.Fatalf("excluded after disable = %+v", excluded)
	}
	if err := setProjectAutoUpdate("proj", true); err != nil {
		t.Fatal(err)
	}
	updaterMu.Lock()
	if len(updater.Settings.ExcludedProjects) != 0 {
		t.Fatalf("excluded not cleared: %+v", updater.Settings.ExcludedProjects)
	}
	updaterMu.Unlock()

	auFailAppState(t)
	if err := updateSettings(updaterSettings{IntervalMinutes: 60}); err == nil {
		t.Fatal("expected persist failure for settings")
	}
	if err := setProjectAutoUpdate("proj", false); err == nil {
		t.Fatal("expected persist failure for auto update")
	}
	auExec(t, `DROP TRIGGER au_fail_app_state_insert`)
	auExec(t, `DROP TRIGGER au_fail_app_state_update`)
	updaterMu.Lock()
	if len(updater.Settings.ExcludedProjects) != 0 {
		t.Fatalf("excluded rollback failed: %+v", updater.Settings.ExcludedProjects)
	}
	updaterMu.Unlock()
}

func TestAUUpdaterBlockedStore(t *testing.T) {
	auResetState(t)
	auUseBlockedDataDir(t)
	if err := loadUpdater(); err == nil {
		t.Fatal("expected load error")
	}
	updaterMu.Lock()
	err := persistUpdaterLocked()
	updaterMu.Unlock()
	if err == nil {
		t.Fatal("expected persist error")
	}
	updaterMu.Lock()
	updater.History = append(updater.History, updateItem{Project: "x"})
	updaterMu.Unlock()
	recordUpdate(updateItem{Project: "y"})
}

func TestAUAutomationLoadAndValidation(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	auInstallMainFakeDocker(t)
	if err := loadAutomation(); err != nil {
		t.Fatal(err)
	}
	if len(automationSnapshot().Tasks) != 0 {
		t.Fatal("expected empty automation")
	}
	auExec(t, `DELETE FROM app_state WHERE key='automation'`)
	updaterMu.Lock()
	updater.Settings = updaterSettings{Enabled: true, IntervalMinutes: 60, DelayMinutes: 5, ExcludedProjects: []string{}}
	updaterMu.Unlock()
	if err := loadAutomation(); err != nil {
		t.Fatal(err)
	}
	if len(automationSnapshot().Tasks) != 0 {
		t.Fatal("expected no legacy targets")
	}
	if err := saveProject("proj", "services:\n  web:\n    image: repo/image:latest\n"); err != nil {
		t.Fatal(err)
	}
	auExec(t, `DELETE FROM app_state WHERE key='automation'`)
	if err := loadAutomation(); err != nil {
		t.Fatal(err)
	}
	tasks := automationSnapshot().Tasks
	if len(tasks) != 1 || tasks[0].Type != "image-update" || len(tasks[0].Targets) != 1 || tasks[0].Targets[0] != "proj" || tasks[0].IntervalMinutes != 60 || tasks[0].DelayMinutes != 5 {
		t.Fatalf("legacy tasks = %+v", tasks)
	}
	if err := putAppState("automation", "{bad"); err != nil {
		t.Fatal(err)
	}
	if err := loadAutomation(); err == nil {
		t.Fatal("expected corrupt automation error")
	}
	if err := putAppState("automation", `{"tasks":null}`); err != nil {
		t.Fatal(err)
	}
	if err := loadAutomation(); err != nil || automationSnapshot().Tasks == nil {
		t.Fatalf("null tasks load: %v", err)
	}

	longName := strings.Repeat("a", 81)
	zero := 0
	hundredOne := 101
	retentionTwo := 2
	validTasks := []scheduledTask{
		{Name: "t", Type: "image-update", IntervalMinutes: 15, Targets: []string{"proj"}},
		{Name: "t", Type: "container-restart", IntervalMinutes: 15, Targets: []string{"c1"}},
		{Name: "t", Type: "volume-backup", IntervalMinutes: 15, Targets: []string{"vol_1"}, RetentionCount: &retentionTwo},
		{Name: "t", Type: "directory-backup", IntervalMinutes: 10080, Targets: []string{"/tmp"}, RetentionCount: &retentionTwo},
	}
	for _, task := range validTasks {
		if !validScheduledTask(task) {
			t.Fatalf("valid task rejected: %+v", task)
		}
	}
	invalidTasks := []scheduledTask{
		{Name: " ", Type: "image-update", IntervalMinutes: 15, Targets: []string{"proj"}},
		{Name: longName, Type: "image-update", IntervalMinutes: 15, Targets: []string{"proj"}},
		{Name: "t", Type: "image-update", IntervalMinutes: 14, Targets: []string{"proj"}},
		{Name: "t", Type: "image-update", IntervalMinutes: 10081, Targets: []string{"proj"}},
		{Name: "t", Type: "other", IntervalMinutes: 15, Targets: []string{"proj"}},
		{Name: "t", Type: "image-update", IntervalMinutes: 15, DelayMinutes: -1, Targets: []string{"proj"}},
		{Name: "t", Type: "image-update", IntervalMinutes: 15, DelayMinutes: 10081, Targets: []string{"proj"}},
		{Name: "t", Type: "image-update", IntervalMinutes: 15, Targets: []string{"proj"}, RetentionCount: &retentionTwo},
		{Name: "t", Type: "volume-backup", IntervalMinutes: 15, Targets: []string{"vol"}, RetentionCount: &zero},
		{Name: "t", Type: "volume-backup", IntervalMinutes: 15, Targets: []string{"vol"}, RetentionCount: &hundredOne},
		{Name: "t", Type: "image-update", IntervalMinutes: 15},
		{Name: "t", Type: "image-update", IntervalMinutes: 15, Targets: []string{"bad name"}},
		{Name: "t", Type: "image-update", IntervalMinutes: 15, Targets: []string{""}},
		{Name: "t", Type: "container-restart", IntervalMinutes: 15, Targets: []string{"c1\nd"}},
		{Name: "t", Type: "container-restart", IntervalMinutes: 15, Targets: []string{"bad id"}},
		{Name: "t", Type: "volume-backup", IntervalMinutes: 15, Targets: []string{"-bad"}},
		{Name: "t", Type: "directory-backup", IntervalMinutes: 15, Targets: []string{"relative/path"}},
		{Name: "t", Type: "directory-backup", IntervalMinutes: 15, Targets: []string{"/tmp/../tmp"}},
	}
	for _, task := range invalidTasks {
		if validScheduledTask(task) {
			t.Fatalf("invalid task accepted: %+v", task)
		}
	}

	if err := validateScheduledTargets(scheduledTask{Type: "image-update", Targets: []string{"missing"}}); err == nil {
		t.Fatal("expected missing project target error")
	}
	if err := validateScheduledTargets(scheduledTask{Type: "image-update", Targets: []string{"proj"}}); err != nil {
		t.Fatal(err)
	}
	if err := validateScheduledTargets(scheduledTask{Type: "volume-backup", Targets: []string{"vol1"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AU_VOLUME_FAIL", "1")
	if err := validateScheduledTargets(scheduledTask{Type: "volume-backup", Targets: []string{"vol1"}}); err == nil {
		t.Fatal("expected volume inspect error")
	}
	t.Setenv("AU_VOLUME_FAIL", "")
	dir := t.TempDir()
	if err := validateScheduledTargets(scheduledTask{Type: "directory-backup", Targets: []string{dir}}); err != nil {
		t.Fatal(err)
	}
	if err := validateScheduledTargets(scheduledTask{Type: "directory-backup", Targets: []string{filepath.Join(dir, "missing")}}); err == nil {
		t.Fatal("expected missing directory error")
	}
	for _, target := range []string{"c1", "web"} {
		if err := validateScheduledTargets(scheduledTask{Type: "container-restart", Targets: []string{target}}); err != nil {
			t.Fatalf("container target %q rejected: %v", target, err)
		}
	}
	if err := validateScheduledTargets(scheduledTask{Type: "container-restart", Targets: []string{"missing"}}); err == nil {
		t.Fatal("expected missing container error")
	}
	t.Setenv("AU_PS_FAIL", "1")
	if err := validateScheduledTargets(scheduledTask{Type: "container-restart", Targets: []string{"c1"}}); err == nil {
		t.Fatal("expected list containers error")
	}
	t.Setenv("AU_PS_FAIL", "")
}

func TestAUAutomationMutation(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	auInstallMainFakeDocker(t)
	if err := saveProject("proj", "services: {}\n"); err != nil {
		t.Fatal(err)
	}
	if err := saveProject("p2", "services: {}\n"); err != nil {
		t.Fatal(err)
	}
	retention := 3
	automationMu.Lock()
	automation.Tasks = []scheduledTask{
		{ID: "t1", Name: "task1", Type: "image-update", Enabled: true, IntervalMinutes: 60, Targets: []string{"proj"}},
		{ID: "t2", Name: "task2", Type: "volume-backup", Enabled: true, IntervalMinutes: 60, Targets: []string{"vol1"}, RetentionCount: &retention},
	}
	automationMu.Unlock()

	if _, err := changeAutomationFromArgs(json.RawMessage(`{"id":"nope"}`), false, false); err == nil {
		t.Fatal("expected missing task error")
	}
	if _, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t1"}`), false, false); err == nil {
		t.Fatal("expected no fields error")
	}
	if _, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t1","intervalMinutes":"bad"}`), false, false); err == nil {
		t.Fatal("expected decode error")
	}
	if _, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t1","name":""}`), false, false); err == nil {
		t.Fatal("expected validation error")
	}
	preview, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t1","name":"renamed","retentionCount":0}`), true, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := preview.(map[string]any); !ok {
		t.Fatalf("preview result = %T", preview)
	}
	if _, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t1","targets":["missing"]}`), true, false); err == nil {
		t.Fatal("expected preview target validation error")
	}
	saved, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t1","name":"renamed2"}`), false, false)
	if err != nil {
		t.Fatal(err)
	}
	if task := saved.(scheduledTask); task.Name != "renamed2" {
		t.Fatalf("saved = %+v", task)
	}
	cloned, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t2","name":"task2b"}`), true, false)
	if err != nil {
		t.Fatal(err)
	}
	after := cloned.(map[string]any)["after"].(scheduledTask)
	if after.RetentionCount == nil || *after.RetentionCount != 3 {
		t.Fatalf("retention not cloned: %+v", after)
	}
	removedPreview, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t1"}`), true, true)
	if err != nil || removedPreview.(scheduledTask).ID != "t1" {
		t.Fatalf("remove preview = %+v, %v", removedPreview, err)
	}
	if _, err := changeAutomationFromArgs(json.RawMessage(`{"id":"t1"}`), false, true); err != nil {
		t.Fatal(err)
	}
	for _, task := range automationSnapshot().Tasks {
		if task.ID == "t1" {
			t.Fatal("task t1 not deleted")
		}
	}

	if _, err := saveScheduledTask(scheduledTask{}); err == nil {
		t.Fatal("expected invalid task error")
	}
	if _, err := saveScheduledTask(scheduledTask{Name: "x", Type: "image-update", IntervalMinutes: 60, Targets: []string{"missing"}}); err == nil {
		t.Fatal("expected target validation error")
	}
	created, err := saveScheduledTask(scheduledTask{Name: "new", Type: "image-update", Enabled: true, IntervalMinutes: 60, Targets: []string{"p2", "proj", "p2"}})
	if err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || len(created.Targets) != 2 || created.Targets[0] != "p2" || created.Targets[1] != "proj" {
		t.Fatalf("created = %+v", created)
	}
	automationMu.Lock()
	automationRunning[created.ID] = true
	automationMu.Unlock()
	if _, err := saveScheduledTask(scheduledTask{ID: created.ID, Name: "new2", Type: "image-update", IntervalMinutes: 60, Targets: []string{"proj"}}); err == nil {
		t.Fatal("expected running task error")
	}
	automationMu.Lock()
	delete(automationRunning, created.ID)
	automationMu.Unlock()
	if _, err := saveScheduledTask(scheduledTask{ID: "missing", Name: "x", Type: "image-update", IntervalMinutes: 60, Targets: []string{"proj"}}); err == nil {
		t.Fatal("expected missing update task error")
	}
	now := time.Now().UTC().Add(-time.Hour)
	automationMu.Lock()
	for i := range automation.Tasks {
		if automation.Tasks[i].ID == created.ID {
			automation.Tasks[i].LastRun = &now
			automation.Tasks[i].LastAttempt = &now
		}
	}
	automationMu.Unlock()
	updated, err := saveScheduledTask(scheduledTask{ID: created.ID, Name: "new3", Type: "image-update", IntervalMinutes: 60, Targets: []string{"proj"}})
	if err != nil || updated.LastRun == nil || updated.LastAttempt == nil {
		t.Fatalf("updated = %+v, err = %v", updated, err)
	}
	auFailAppState(t)
	before := automationSnapshot().Tasks
	if _, err := saveScheduledTask(scheduledTask{ID: created.ID, Name: "new4", Type: "image-update", IntervalMinutes: 60, Targets: []string{"proj"}}); err == nil {
		t.Fatal("expected persist error on save")
	}
	afterRollback := automationSnapshot().Tasks
	if len(afterRollback) != len(before) {
		t.Fatalf("rollback length mismatch: %d vs %d", len(afterRollback), len(before))
	}
	for i := range before {
		if before[i].Name != afterRollback[i].Name {
			t.Fatalf("rollback content mismatch: %+v vs %+v", before[i], afterRollback[i])
		}
	}

	automationMu.Lock()
	automationRunning[created.ID] = true
	automationMu.Unlock()
	if err := deleteScheduledTask(created.ID); err == nil {
		t.Fatal("expected running delete error")
	}
	automationMu.Lock()
	delete(automationRunning, created.ID)
	automationMu.Unlock()
	if err := deleteScheduledTask("missing"); err == nil {
		t.Fatal("expected missing delete error")
	}
	if err := deleteScheduledTask(created.ID); err == nil {
		t.Fatal("expected persist error on delete")
	}
	auExec(t, `DROP TRIGGER au_fail_app_state_insert`)
	auExec(t, `DROP TRIGGER au_fail_app_state_update`)
	if err := deleteScheduledTask(created.ID); err != nil {
		t.Fatal(err)
	}
	if err := deleteScheduledTask(created.ID); err == nil {
		t.Fatal("expected second delete error")
	}
}

func TestAUScheduledTasksRun(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	auInstallMainFakeDocker(t)
	t.Setenv("AU_TAR_PATH", auWriteTarGz(t))
	if err := saveProject("proj", "services: {}\n"); err != nil {
		t.Fatal(err)
	}
	imgYAML := "services:\n  web:\n    image: repo/image:latest\n"
	if err := saveProject("imgproj", imgYAML); err != nil {
		t.Fatal(err)
	}
	if err := runScheduledTask(scheduledTask{Type: "unknown", Targets: []string{"x"}}); err == nil {
		t.Fatal("expected unsupported task type error")
	}
	if err := runScheduledTask(scheduledTask{Type: "image-update", Targets: []string{"missing"}}); err == nil {
		t.Fatal("expected missing project error")
	}
	if err := runScheduledTask(scheduledTask{Type: "image-update", Targets: []string{"proj"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AU_IMAGE_FAIL", "1")
	if err := runScheduledTask(scheduledTask{Type: "image-update", Targets: []string{"imgproj"}}); err == nil {
		t.Fatal("expected image update failure")
	}
	t.Setenv("AU_IMAGE_FAIL", "")
	if err := runScheduledTask(scheduledTask{Type: "container-restart", Targets: []string{"bad id"}}); err == nil {
		t.Fatal("expected invalid container id error")
	}
	t.Setenv("AU_RESTART_FAIL", "1")
	if err := runScheduledTask(scheduledTask{Type: "container-restart", Targets: []string{"c1"}}); err == nil {
		t.Fatal("expected restart failure")
	}
	t.Setenv("AU_RESTART_FAIL", "")
	if err := runScheduledTask(scheduledTask{Type: "container-restart", Targets: []string{"c1"}}); err != nil {
		t.Fatal(err)
	}
	if err := runScheduledTask(scheduledTask{Type: "volume-backup", Targets: []string{"-bad"}}); err == nil {
		t.Fatal("expected invalid volume error")
	}
	if err := runScheduledTask(scheduledTask{Type: "volume-backup", Targets: []string{"vol1"}}); err != nil {
		t.Fatal(err)
	}
	keep := 2
	if err := runScheduledTask(scheduledTask{Type: "volume-backup", Targets: []string{"vol1"}, RetentionCount: &keep}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AU_VOLUME_FAIL", "1")
	if err := runScheduledTask(scheduledTask{Type: "volume-backup", Targets: []string{"vol2"}}); err == nil {
		t.Fatal("expected volume backup failure")
	}
	t.Setenv("AU_VOLUME_FAIL", "")
	if err := runScheduledTask(scheduledTask{Type: "directory-backup", Targets: []string{filepath.Join(t.TempDir(), "missing")}}); err == nil {
		t.Fatal("expected missing directory error")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "data.txt"), []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runScheduledTask(scheduledTask{Type: "directory-backup", Targets: []string{dir}}); err != nil {
		t.Fatal(err)
	}
	one := 1
	if err := runScheduledTask(scheduledTask{Type: "directory-backup", Targets: []string{dir}, RetentionCount: &one}); err != nil {
		t.Fatal(err)
	}

	automationMu.Lock()
	automation.Tasks = []scheduledTask{
		{ID: "run1", Name: "restart job", Type: "container-restart", Enabled: true, IntervalMinutes: 60, Targets: []string{"c1"}},
	}
	automationRunning["run1"] = true
	automationMu.Unlock()
	if item := startScheduledTask("run1"); item != nil {
		t.Fatal("expected already running to return nil")
	}
	if item := startScheduledTask("missing"); item != nil {
		t.Fatal("expected missing task to return nil")
	}
	automationMu.Lock()
	delete(automationRunning, "run1")
	automation.Tasks = append(automation.Tasks, scheduledTask{ID: "run3", Name: "blocked", Type: "container-restart", Enabled: true, IntervalMinutes: 60, Targets: []string{"c1"}})
	automationMu.Unlock()
	auFailJobs(t)
	if item := startScheduledTask("run3"); item != nil {
		t.Fatal("expected job creation error to return nil")
	}
	automationMu.Lock()
	if automationRunning["run3"] {
		t.Fatal("automationRunning not cleaned after job error")
	}
	automationMu.Unlock()
	auExec(t, `DROP TRIGGER au_fail_jobs_insert`)

	item := startScheduledTask("run1")
	if item == nil {
		t.Fatal("startScheduledTask returned nil")
	}
	auWaitFor(t, 5*time.Second, func() bool {
		job, ok := getJob(item.ID)
		if !ok || job.Status != "succeeded" {
			return false
		}
		for _, task := range automationSnapshot().Tasks {
			if task.ID == "run1" {
				return task.LastAttempt != nil && task.LastRun != nil
			}
		}
		return false
	})

	t.Setenv("AU_RESTART_FAIL", "1")
	automationMu.Lock()
	automation.Tasks = append(automation.Tasks, scheduledTask{ID: "run2", Name: "failing job", Type: "container-restart", Enabled: true, IntervalMinutes: 60, Targets: []string{"c1"}})
	automationMu.Unlock()
	failedItem := startScheduledTask("run2")
	if failedItem == nil {
		t.Fatal("startScheduledTask failing returned nil")
	}
	auWaitFor(t, 5*time.Second, func() bool {
		job, ok := getJob(failedItem.ID)
		if !ok || job.Status != "failed" {
			return false
		}
		for _, task := range automationSnapshot().Tasks {
			if task.ID == "run2" {
				return task.LastAttempt != nil && task.LastRun == nil
			}
		}
		return false
	})
	t.Setenv("AU_RESTART_FAIL", "")

	now := time.Now()
	old := now.Add(-2 * time.Hour)
	if automationTaskDue(automationTask{enabled: false, interval: time.Hour}, now) {
		t.Fatal("disabled task should not be due")
	}
	if !automationTaskDue(automationTask{enabled: true, interval: time.Hour}, now) {
		t.Fatal("task with no last run should be due")
	}
	if automationTaskDue(automationTask{enabled: true, interval: time.Hour, lastRun: &now}, now) {
		t.Fatal("recent task should not be due")
	}
	if !automationTaskDue(automationTask{enabled: true, interval: time.Hour, lastRun: &old}, now) {
		t.Fatal("old task should be due")
	}

	images := projectImages("services:\n  a:\n    image: repo/a:1\n  b:\n    image: 'repo/a:1'\n  c:\n    image: \"repo/b:2\"\n  d:\n    image: ${IMAGE}\n  e:\n    image: repo/a:1 # comment\n")
	if len(images) != 2 || images[0] != "repo/a:1" || images[1] != "repo/b:2" {
		t.Fatalf("projectImages = %+v", images)
	}
}

func TestAUUpdaterChecks(t *testing.T) {
	auResetState(t)
	auUseDataDir(t)
	auInstallMainFakeDocker(t)
	t.Setenv("AU_TAR_PATH", auWriteTarGz(t))
	yaml := "services:\n  web:\n    image: repo/image:latest\n"
	if err := saveProject("proj", yaml); err != nil {
		t.Fatal(err)
	}
	if err := checkProjectUpdate("proj", "services: {}\n", false, 0, ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AU_IMAGE_FAIL", "1")
	if err := checkProjectUpdate("proj", yaml, false, 0, ""); err == nil {
		t.Fatal("expected image inspect failure")
	}
	t.Setenv("AU_IMAGE_FAIL", "")
	history := updaterSnapshot()["history"].([]updateItem)
	if len(history) == 0 || history[0].Status != "failed" {
		t.Fatalf("history after inspect failure = %+v", history)
	}
	t.Setenv("AU_MANIFEST_SAME", "1")
	if err := checkProjectUpdate("proj", yaml, false, 0, ""); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AU_MANIFEST_SAME", "")
	t.Setenv("AU_MANIFEST_FAIL", "1")
	if err := checkProjectUpdate("proj", yaml, false, 0, ""); err == nil {
		t.Fatal("expected manifest failure")
	}
	t.Setenv("AU_MANIFEST_FAIL", "")
	if err := checkProjectUpdate("proj", yaml, false, 0, ""); err != nil {
		t.Fatal(err)
	}
	updaterMu.Lock()
	_, seen := updater.FirstSeen["repo/image:latest@sha256:new"]
	updater.FirstSeen = map[string]time.Time{}
	updaterMu.Unlock()
	if !seen {
		t.Fatal("first seen not recorded")
	}
	if err := checkProjectUpdate("proj", yaml, true, 5, ""); err == nil {
		t.Fatal("expected delayed update error")
	}
	key := "repo/image:latest@sha256:new"
	updaterMu.Lock()
	updater.FirstSeen[key] = time.Now().Add(-time.Hour)
	updaterMu.Unlock()
	if err := checkProjectUpdate("proj", yaml, true, 5, ""); err != nil {
		t.Fatal(err)
	}
	updaterMu.Lock()
	_, stillSeen := updater.FirstSeen[key]
	updaterMu.Unlock()
	if stillSeen {
		t.Fatal("first seen not cleared after update")
	}
	history = updaterSnapshot()["history"].([]updateItem)
	if history[0].Status != "updated" {
		t.Fatalf("history after update = %+v", history[0])
	}
	t.Setenv("AU_COMPOSE_FAIL", "1")
	if err := checkProjectUpdate("proj", yaml, true, 0, ""); err == nil {
		t.Fatal("expected compose failure")
	}
	t.Setenv("AU_COMPOSE_FAIL", "")

	if err := saveProject("noimg", "services: {}\n"); err != nil {
		t.Fatal(err)
	}
	if err := saveProject("imp", "services: {}\n"); err != nil {
		t.Fatal(err)
	}
	auExec(t, `UPDATE projects SET imported_only=1 WHERE name='imp'`)
	if err := updateSettings(updaterSettings{IntervalMinutes: 60, ExcludedProjects: []string{"proj"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AU_IMAGE_FAIL", "1")
	if err := checkProjectUpdates(false, false, ""); err == nil {
		t.Fatal("expected aggregate failure")
	}
	t.Setenv("AU_IMAGE_FAIL", "")
	if err := checkProjectUpdates(false, true, ""); err != nil {
		t.Fatal(err)
	}
	snapshot := updaterSnapshot()
	if snapshot["lastCheck"] == nil || snapshot["lastRun"].(*time.Time) != nil {
		t.Fatalf("snapshot after check = %+v", snapshot)
	}
	if err := checkProjectUpdates(true, true, ""); err != nil {
		t.Fatal(err)
	}
	snapshot = updaterSnapshot()
	if snapshot["lastRun"].(*time.Time) == nil {
		t.Fatal("lastRun not set after apply")
	}

	updaterMu.Lock()
	updaterRunning = true
	updaterMu.Unlock()
	if item := startUpdaterJob(false, false); item != nil {
		t.Fatal("expected running updater to return nil")
	}
	updaterMu.Lock()
	updaterRunning = false
	updaterMu.Unlock()
	auFailJobs(t)
	if item := startUpdaterJob(false, false); item != nil {
		t.Fatal("expected job creation failure")
	}
	updaterMu.Lock()
	if updaterRunning {
		t.Fatal("updaterRunning not reset after job failure")
	}
	updaterMu.Unlock()
	auExec(t, `DROP TRIGGER au_fail_jobs_insert`)

	checkJob := func(item *job, status, step string) {
		t.Helper()
		if item == nil {
			t.Fatal("startUpdaterJob returned nil")
		}
		auWaitFor(t, 5*time.Second, func() bool {
			job, ok := getJob(item.ID)
			updaterMu.Lock()
			running := updaterRunning
			updaterMu.Unlock()
			return ok && job.Status == status && job.Step == step && !running
		})
	}
	checkJob(startUpdaterJob(false, false), "succeeded", "检查与更新完成")
	checkJob(startUpdaterJob(false, true), "succeeded", "自动更新检查完成")
	checkJob(startUpdaterJob(true, false), "succeeded", "检查与更新完成")
	if err := saveProject("bad", yaml); err != nil {
		t.Fatal(err)
	}
	if err := updateSettings(updaterSettings{IntervalMinutes: 60, ExcludedProjects: []string{"proj"}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AU_IMAGE_FAIL", "1")
	checkJob(startUpdaterJob(false, false), "failed", "更新任务部分失败")
	t.Setenv("AU_IMAGE_FAIL", "")
}

func TestAUUpdaterChecksBlocked(t *testing.T) {
	auResetState(t)
	auUseBlockedDataDir(t)
	if err := checkProjectUpdates(false, false, ""); err == nil {
		t.Fatal("expected list projects error")
	}
	if item := startUpdaterJob(false, false); item != nil {
		t.Fatal("expected job failure on blocked store")
	}
	auWaitFor(t, 2*time.Second, func() bool {
		updaterMu.Lock()
		defer updaterMu.Unlock()
		return !updaterRunning
	})
	if err := loadAutomation(); err == nil {
		t.Fatal("expected load automation error")
	}
	if err := persistAutomationLocked(); err == nil {
		t.Fatal("expected persist automation error")
	}
}

func TestAURunAutomationSchedulerStarts(t *testing.T) {
	auResetState(t)
	runAutomationScheduler()
	time.Sleep(10 * time.Millisecond)
}
