package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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

func TestTerminalJobSendsOneNotification(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	requests := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	if err := saveNotificationSettings(notificationSettings{WebhookURL: server.URL, Success: true, Failure: true}); err != nil {
		t.Fatal(err)
	}
	item, err := newJob("test", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := updateJob(item.ID, "running", "running", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-requests:
		t.Fatal("running job sent a notification")
	case <-time.After(30 * time.Millisecond):
	}
	if err := updateJob(item.ID, "succeeded", "complete", nil); err != nil {
		t.Fatal(err)
	}
	if err := updateJob(item.ID, "succeeded", "complete", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-requests:
	case <-time.After(time.Second):
		t.Fatal("terminal job notification was not sent")
	}
	select {
	case <-requests:
		t.Fatal("terminal transition sent duplicate notifications")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAuthenticationFailsClosedWhenStoreIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "blocked")
	if err := os.WriteFile(storePath, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", storePath)
	t.Setenv("DOCKDOG_PASSWORD", "")
	if !authenticationEnabled() {
		t.Fatal("authentication was disabled while the credential store was unavailable")
	}
}

func TestStartupRequiresConfiguredAdministratorPassword(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "")
	if err := validateStartupAuthentication(); err == nil {
		t.Fatal("startup accepted an installation without an administrator password")
	}
	if err := saveAdminPassword("stored-admin-password"); err != nil {
		t.Fatal(err)
	}
	if err := validateStartupAuthentication(); err != nil {
		t.Fatalf("startup rejected the stored administrator password: %v", err)
	}
	t.Setenv("DOCKDOG_PASSWORD", "environment-password")
	if err := validateStartupAuthentication(); err != nil {
		t.Fatalf("startup rejected the configured environment password: %v", err)
	}
}

func TestAdminPasswordRotationRetainsCurrentSession(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "old-password")
	current := createSession()
	other := createSession()
	defer revokeSession(current)
	defer revokeSession(other)
	req := httptest.NewRequest(http.MethodPut, "/api/security/password", strings.NewReader(`{"current":"old-password","new":"new-password-123"}`))
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: current})
	response := httptest.NewRecorder()
	api(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("password rotation returned %d: %s", response.Code, response.Body.String())
	}
	if !verifyAdminPassword("new-password-123") || verifyAdminPassword("old-password") {
		t.Fatal("password rotation did not replace the stored credential")
	}
	currentRequest := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	currentRequest.AddCookie(&http.Cookie{Name: "dockdog_session", Value: current})
	if !authenticated(currentRequest) {
		t.Fatal("password rotation revoked the current session")
	}
	otherRequest := httptest.NewRequest(http.MethodGet, "/api/session", nil)
	otherRequest.AddCookie(&http.Cookie{Name: "dockdog_session", Value: other})
	if authenticated(otherRequest) {
		t.Fatal("password rotation kept another session active")
	}
}

func TestWebhookSettingsDoNotExposeConfiguredAddress(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	if err := saveNotificationSettings(notificationSettings{WebhookURL: "https://notify.example.test/hook", Failure: true}); err != nil {
		t.Fatal(err)
	}
	token := createSession()
	defer revokeSession(token)
	req := httptest.NewRequest(http.MethodGet, "/api/notifications", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: token})
	response := httptest.NewRecorder()
	api(response, req)
	if response.Code != http.StatusOK || !json.Valid(response.Body.Bytes()) {
		t.Fatalf("notification settings returned %d: %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "notify.example.test") || !strings.Contains(response.Body.String(), `"configured":true`) {
		t.Fatalf("notification address leaked or configured state was missing: %s", response.Body.String())
	}
}

func TestMonitoringHistoryBucketsPerContainerAcrossRequestedRange(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	db, err := database()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute)
	for container := 0; container < 10; container++ {
		for sample := 0; sample < 360; sample++ {
			at := now.Add(-time.Duration(359-sample) * time.Minute).UnixNano()
			if _, err := db.Exec(`INSERT INTO metric_samples(container,cpu_percent,memory_percent,sampled_at) VALUES(?,?,?,?)`, fmt.Sprintf("container-%d", container), sample%100, sample%100, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	history, err := monitoringHistory(6)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 10 {
		t.Fatalf("got history for %d containers, want all 10", len(history))
	}
	for name, points := range history {
		if len(points) < 100 || len(points) > 120 {
			t.Fatalf("%s has %d points, want a bounded series covering the range", name, len(points))
		}
		if points[0].At.After(now.Add(-5*time.Hour)) || points[len(points)-1].At.Before(now.Add(-time.Minute)) {
			t.Fatalf("%s history does not span the requested range", name)
		}
	}
}

func TestRestoreDirectoryArchiveWritesOnlyInsideEmptyTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "restore")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	payload := []byte("restored")
	if err := tw.WriteHeader(&tar.Header{Name: "nested/data.txt", Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(payload))}); err != nil {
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
	archivePath := filepath.Join(dir, "backup.tar.gz")
	if err := os.WriteFile(archivePath, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateBackupArchiveForRestore(archivePath); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectoryArchive(archivePath, target); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(target, "nested", "data.txt"))
	if err != nil || string(got) != string(payload) {
		t.Fatalf("restored file = %q, err = %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".dockdog-restore-") {
			t.Fatalf("temporary restore directory leaked: %s", entry.Name())
		}
	}
}
