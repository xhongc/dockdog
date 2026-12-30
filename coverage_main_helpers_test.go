package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gorilla/websocket"
)

func mhSetupDocker(t *testing.T, body string) string {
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

func mhSetupNoDocker(t *testing.T) string {
	t.Helper()
	dataDir := t.TempDir()
	t.Setenv("DOCKDOG_DATA_DIR", dataDir)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	return dataDir
}

func mhBrokenDataDir(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_DATA_DIR", file)
	return file
}

// --- terminal ---

func TestMHTerminalSlotsFull(t *testing.T) {
	t.Setenv("DOCKDOG_PASSWORD", "")
	for i := 0; i < cap(terminalSlots); i++ {
		terminalSlots <- struct{}{}
	}
	defer func() {
		for i := 0; i < cap(terminalSlots); i++ {
			<-terminalSlots
		}
	}()
	rec := httptest.NewRecorder()
	serveContainerTerminal(rec, httptest.NewRequest(http.MethodGet, "/api/containers/abc/terminal", nil), "abc")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("full terminal slots returned %d", rec.Code)
	}
}

func TestMHTerminalUpgradeFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	serveContainerTerminal(rec, httptest.NewRequest(http.MethodGet, "/api/containers/abc/terminal", nil), "abc")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("non-websocket terminal request returned %d", rec.Code)
	}
}

func TestMHTerminalStartFailure(t *testing.T) {
	mhSetupNoDocker(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveContainerTerminal(w, r, "abc")
	}))
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, message, err := conn.ReadMessage()
	if err != nil || !strings.Contains(string(message), "启动容器终端失败") {
		t.Fatalf("message = %q, err = %v", message, err)
	}
}

func TestMHTerminalInteractiveSession(t *testing.T) {
	mhSetupDocker(t, "printf 'ready\\n'\nIFS= read -r line || true\nprintf 'got:%s\\n' \"$line\"\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveContainerTerminal(w, r, "abc")
	}))
	defer server.Close()
	url := "ws" + strings.TrimPrefix(server.URL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var collected strings.Builder
	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			break
		}
		collected.Write(message)
		if strings.Contains(collected.String(), "ready") && !strings.Contains(collected.String(), "hi") {
			if err := conn.WriteMessage(websocket.TextMessage, []byte("hi\n")); err != nil {
				t.Fatal(err)
			}
			collected.WriteString("hi")
		}
		if strings.Contains(collected.String(), "got:hi") {
			// keep reading until connection closes
		}
	}
	if !strings.Contains(collected.String(), "ready") || !strings.Contains(collected.String(), "got:hi") {
		t.Fatalf("terminal output = %q", collected.String())
	}
}

// --- docker wrappers ---

func TestMHDockerWrapperSuccessAndFailures(t *testing.T) {
	mhSetupDocker(t, "case \" $* \" in\n  *' fail-stdout '*) printf 'out\\n'; printf 'err\\n' >&2; exit 1 ;;\n  *' fail-combined '*) printf 'out\\n'; printf 'err\\n' >&2; exit 1 ;;\n  *) printf 'ok\\n' ;;\nesac\n")
	if out, err := docker("ok"); err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("docker = %q, %v", out, err)
	}
	if out, err := dockerWithTimeout(time.Second, "ok"); err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("dockerWithTimeout = %q, %v", out, err)
	}
	if out, err := dockerWithContext(context.Background(), time.Second, "ok"); err != nil || strings.TrimSpace(string(out)) != "ok" {
		t.Fatalf("dockerWithContext = %q, %v", out, err)
	}
	if _, err := runDocker(context.Background(), time.Second, true, "fail-stdout"); err == nil || !strings.Contains(err.Error(), "err") {
		t.Fatalf("stdoutOnly error = %v", err)
	}
	if _, err := runDocker(context.Background(), time.Second, false, "fail-combined"); err == nil || !strings.Contains(err.Error(), "out") || !strings.Contains(err.Error(), "err") {
		t.Fatalf("combined error = %v", err)
	}
}

func TestMHDockerWrapperConfigError(t *testing.T) {
	mhBrokenDataDir(t)
	if _, err := docker("version"); err == nil {
		t.Fatal("expected docker config error")
	}
	if _, err := dockerWithProgressContext(context.Background(), "step", func(string, string) {}, "version"); err == nil {
		t.Fatal("expected docker progress config error")
	}
}

func TestMHDockerProgressWriterAndContext(t *testing.T) {
	var seen []string
	writer := &dockerProgressWriter{report: func(chunk string) { seen = append(seen, chunk) }}
	n, err := writer.Write([]byte("chunk"))
	if err != nil || n != 5 || len(seen) != 1 || seen[0] != "chunk" || writer.buffer.String() != "chunk" {
		t.Fatalf("progress writer n=%d err=%v seen=%v buffer=%q", n, err, seen, writer.buffer.String())
	}

	mhSetupDocker(t, "case \" $* \" in\n  *' sleep '*) sleep 10 ;;\n  *' fail '*) exit 1 ;;\n  *) printf ' done ' ;;\nesac\n")
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := dockerWithProgressContext(canceled, "step", func(string, string) {}, "sleep"); err == nil || err != context.Canceled {
		t.Fatalf("canceled progress error = %v", err)
	}
	if _, err := dockerWithProgressContext(context.Background(), "step", func(string, string) {}, "fail"); err == nil || !strings.Contains(err.Error(), "执行失败") {
		t.Fatalf("failed progress error = %v", err)
	}
	var steps []string
	out, err := dockerWithProgressContext(context.Background(), "step", func(step, chunk string) {
		steps = append(steps, step+":"+chunk)
	}, "ok")
	if err != nil || string(out) != "done" || len(steps) == 0 {
		t.Fatalf("progress success out=%q err=%v steps=%v", out, err, steps)
	}
}

// --- port manager ---

func TestMHLoadPortManagerStateBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := putAppState("port-manager", "{bad json"); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPortManagerState(); err == nil {
		t.Fatal("invalid port manager JSON should fail")
	}
	if err := putAppState("port-manager", `{"start":0,"end":10,"notes":null,"reservations":null,"reservationExpires":null,"x":1}`); err != nil {
		t.Fatal(err)
	}
	state, err := loadPortManagerState()
	if err != nil {
		t.Fatal(err)
	}
	if state.Start != 1 || state.End != 10 || state.Notes == nil || state.Reservations == nil || state.ReservationExpires == nil {
		t.Fatalf("normalized state = %#v", state)
	}
	if err := putAppState("port-manager", `{"start":100,"end":50,"reservationExpires":{"tcp:1":"2020-01-01T00:00:00Z"},"reservations":{"tcp:1":"old"}}`); err != nil {
		t.Fatal(err)
	}
	state, err = loadPortManagerState()
	if err != nil {
		t.Fatal(err)
	}
	if state.Start != 100 || state.End != 65535 {
		t.Fatalf("range normalization = %#v", state)
	}
	if _, ok := state.Reservations["tcp:1"]; ok {
		t.Fatalf("expired reservation retained: %#v", state.Reservations)
	}

	mhBrokenDataDir(t)
	if _, err := loadPortManagerState(); err == nil {
		t.Fatal("database error should propagate from loadPortManagerState")
	}
	if err := cleanupExpiredPortReservations(); err == nil {
		t.Fatal("database error should propagate from cleanupExpiredPortReservations")
	}
	if err := savePortManagerState(portManagerState{}); err == nil {
		t.Fatal("database error should propagate from savePortManagerState")
	}
}

func TestMHCleanupExpiredPortReservationsBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := cleanupExpiredPortReservations(); err != nil {
		t.Fatalf("missing state should be a no-op: %v", err)
	}
	if err := putAppState("port-manager", "not-json"); err != nil {
		t.Fatal(err)
	}
	if err := cleanupExpiredPortReservations(); err == nil {
		t.Fatal("invalid state should fail cleanup")
	}
	if err := putAppState("port-manager", `{"reservations":{"tcp:80":"owner"},"reservationExpires":{"tcp:80":"2999-01-01T00:00:00Z"}}`); err != nil {
		t.Fatal(err)
	}
	if err := cleanupExpiredPortReservations(); err != nil {
		t.Fatalf("active reservations should be a no-op: %v", err)
	}
}

func TestMHReservedPortConflictsMalformed(t *testing.T) {
	conflicts := reservedPortConflicts([]requestedPort{{"8080", "tcp"}}, map[string]string{
		"bad":       "x",
		"tcp:abc":   "x",
		"tcp:8080":  "other",
		"tcp:notan": "x",
	}, "project")
	if !conflicts["8080"] || len(conflicts) != 1 {
		t.Fatalf("conflicts = %#v", conflicts)
	}
}

func TestMHScanProcPortsFromBranches(t *testing.T) {
	dir := t.TempDir()
	if err := scanProcPortsFrom(filepath.Join(dir, "missing"), "tcp", "主机", map[string]managedPort{}); err == nil {
		t.Fatal("missing proc file should error")
	}
	file := filepath.Join(dir, "tcp")
	data := "header\n" +
		"short\n" +
		"0: 0100007F:0050 00000000:0000 01 0 0 0\n" +
		"1: 0100007F:0051 00000000:0000 0A 0 0 0\n" +
		"2: nocolon 00000000:0000 0A 0 0 0\n" +
		"3: 0100007F:ZZZZ 00000000:0000 0A 0 0 0\n" +
		"4: 0100007F:0000 00000000:0000 0A 0 0 0\n" +
		"5: 0100007F:0052 00000000:0000 0A 0 0 0\n"
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	ports := map[string]managedPort{"tcp:81": {Port: 81, Protocol: "tcp", Source: "existing"}}
	if err := scanProcPortsFrom(file, "tcp", "主机", ports); err != nil {
		t.Fatal(err)
	}
	if len(ports) != 2 || ports["tcp:81"].Source != "existing" || ports["tcp:81"].Port != 81 {
		t.Fatalf("ports = %#v", ports)
	}
	udp := filepath.Join(dir, "udp")
	udpData := "header\n" +
		"0: 00000000:0035 00000000:0000 07 0 0 0\n" +
		"1: 00000000:0036 0100007F:0035 07 0 0 0\n"
	if err := os.WriteFile(udp, []byte(udpData), 0600); err != nil {
		t.Fatal(err)
	}
	udpPorts := map[string]managedPort{}
	if err := scanProcPortsFrom(udp, "udp", "容器网络空间", udpPorts); err != nil {
		t.Fatal(err)
	}
	if len(udpPorts) != 1 || udpPorts["udp:53"].Port != 53 {
		t.Fatalf("udp ports = %#v", udpPorts)
	}
}

func TestMHSystemPortListeners(t *testing.T) {
	listeners, host, err := systemPortListeners()
	if err != nil {
		t.Fatal(err)
	}
	if listeners == nil || host && len(listeners) == 0 {
		t.Fatalf("listeners = %#v host=%v", listeners, host)
	}
}

func TestMHAddContainerPortsEdges(t *testing.T) {
	ports := map[string]managedPort{}
	addContainerPorts(container{State: "exited", Ports: "0.0.0.0:80->80/tcp"}, ports)
	addContainerPorts(container{State: "paused", Ports: "nobinding,0.0.0.0:90->90/tcp,invalidleft->80/tcp,0.0.0.0:abc->80/tcp"}, ports)
	addContainerPorts(container{State: "restarting", Name: "redis", Ports: "127.0.0.1:6379->6379/udp"}, ports)
	if len(ports) != 2 || ports["tcp:90"].Service != "" || ports["udp:6379"].Service != "redis" {
		t.Fatalf("ports = %#v", ports)
	}
}

func TestMHListManagedPortsBranches(t *testing.T) {
	mhSetupDocker(t, "printf '%s\\n' '{\"ID\":\"c1\",\"Names\":\"web\",\"State\":\"running\",\"Ports\":\"0.0.0.0:9001->80/tcp\"}'\n")
	now := time.Now()
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)
	state := portManagerState{
		Start: 8000, End: 9200,
		Notes: map[string]string{"tcp:9001": "note", "udp:9100": "reserved note"},
		Reservations: map[string]string{
			"tcp:9001": "owner", "udp:9100": "owner2", "tcp:7000": "outside",
			"tcp:7001": "expired", "bad:1": "invalid", "tcp:0": "zero",
		},
		ReservationExpires: map[string]time.Time{
			"tcp:9001": future, "udp:9100": future, "tcp:7001": past,
		},
	}
	items, err := listManagedPorts(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("items = %#v", items)
	}
	if items[0].Port != 9001 || items[0].ReservedBy != "owner" || items[0].Note != "note" || items[0].ExpiresAt == nil {
		t.Fatalf("first item = %#v", items[0])
	}
	if items[1].Port != 9100 || items[1].Protocol != "udp" || items[1].Source != "预留" || items[1].ReservedBy != "owner2" || items[1].Note != "reserved note" {
		t.Fatalf("second item = %#v", items[1])
	}

	mhSetupDocker(t, "exit 1\n")
	if _, err := listManagedPorts(portManagerState{Start: 1, End: 65535, Notes: map[string]string{}, Reservations: map[string]string{}, ReservationExpires: map[string]time.Time{}}); err == nil {
		t.Fatal("listContainers error should propagate")
	}
}

func TestMHApplyPortReservationsBranches(t *testing.T) {
	base := func() portManagerState {
		return portManagerState{Start: 1, End: 65535, Notes: map[string]string{}, Reservations: map[string]string{}, ReservationExpires: map[string]time.Time{}}
	}
	state := base()
	if err := applyPortReservations(&state, nil); err == nil {
		t.Fatal("empty batch should fail")
	}
	tooMany := make([]portReservationRequest, 501)
	if err := applyPortReservations(&state, tooMany); err == nil {
		t.Fatal("too many reservations should fail")
	}
	invalid := []portReservationRequest{
		{Port: 0, Protocol: "tcp", Owner: "x"},
		{Port: 65536, Protocol: "tcp", Owner: "x"},
		{Port: 80, Protocol: "icmp", Owner: "x"},
		{Port: 80, Protocol: "tcp", Owner: "  "},
		{Port: 80, Protocol: "tcp", Owner: strings.Repeat("a", 81)},
		{Port: 80, Protocol: "tcp", Owner: "x", ExpiresInMinutes: -1},
		{Port: 80, Protocol: "tcp", Owner: "x", ExpiresInMinutes: 525601},
	}
	for _, req := range invalid {
		if err := applyPortReservations(&state, []portReservationRequest{req}); err == nil {
			t.Fatalf("invalid request accepted: %#v", req)
		}
	}
	state.Reservations["tcp:80"] = "existing"
	if err := applyPortReservations(&state, []portReservationRequest{{Port: 80, Protocol: "tcp", Owner: "x"}}); err == nil {
		t.Fatal("existing reservation should fail")
	}
	state = base()
	if err := applyPortReservations(&state, []portReservationRequest{{Port: 80, Protocol: "tcp", Owner: "a"}, {Port: 80, Protocol: "tcp", Owner: "b"}}); err == nil {
		t.Fatal("duplicate request should fail")
	}

	mhSetupNoDocker(t)
	state = base()
	if err := applyPortReservations(&state, []portReservationRequest{{Port: 8080, Protocol: "tcp", Owner: "x"}}); err == nil || !strings.Contains(err.Error(), "检查端口占用失败") {
		t.Fatalf("occupancy lookup error = %v", err)
	}

	mhSetupDocker(t, "printf '%s\\n' '{\"ID\":\"c1\",\"Names\":\"busy\",\"State\":\"running\",\"Ports\":\"0.0.0.0:8080->80/tcp\"}'\n")
	state = base()
	if err := applyPortReservations(&state, []portReservationRequest{{Port: 8080, Protocol: "tcp", Owner: "x"}}); err == nil || !strings.Contains(err.Error(), "已被占用") {
		t.Fatalf("busy conflict error = %v", err)
	}
	state = base()
	if err := applyPortReservations(&state, []portReservationRequest{
		{Port: 9000, Protocol: "tcp", Owner: " a "},
		{Port: 9001, Protocol: "udp", Owner: "b", ExpiresInMinutes: 30},
	}); err != nil {
		t.Fatal(err)
	}
	if state.Reservations["tcp:9000"] != "a" {
		t.Fatalf("owner not trimmed: %#v", state.Reservations)
	}
	if _, ok := state.ReservationExpires["tcp:9000"]; ok {
		t.Fatal("non-expiring reservation stored expiry")
	}
	if expiry, ok := state.ReservationExpires["udp:9001"]; !ok || time.Until(expiry) <= 0 {
		t.Fatalf("expiry missing: %#v", state.ReservationExpires)
	}
}

// --- docker inventory helpers ---

func TestMHListContainersAndStats(t *testing.T) {
	mhSetupDocker(t, "case \" $* \" in\n  *' ps '*) printf '%s\\n' '{\"ID\":\"1\",\"Names\":\"a\",\"Status\":\"Up (healthy)\"}' '{\"ID\":\"2\",\"Status\":\"Up (unhealthy)\"}' '{\"ID\":\"3\",\"Status\":\"(health: starting)\"}' '{\"ID\":\"4\",\"Status\":\"Up\",\"Health\":\"custom\"}' 'not-json' '' ;;\n  *' stats '*) printf '%s\\n' '{\"Name\":\"a\",\"CPUPerc\":\"1%\",\"MemUsage\":\"1MiB / 2MiB\",\"MemPerc\":\"50%\"}' 'bad' '' ;;\n  *) exit 1 ;;\nesac\n")
	items, err := listContainers()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 4 || items[0].Health != "healthy" || items[1].Health != "unhealthy" || items[2].Health != "starting" || items[3].Health != "custom" {
		t.Fatalf("containers = %#v", items)
	}
	stats, err := containerStats("a")
	if err != nil {
		t.Fatal(err)
	}
	if stats["a"].CPU != "1%" || stats["a"].MemoryPercent != "50%" || len(stats) != 1 {
		t.Fatalf("stats = %#v", stats)
	}
	mhSetupDocker(t, "exit 1\n")
	if _, err := listContainers(); err == nil {
		t.Fatal("listContainers failure expected")
	}
	if _, err := containerStats(); err == nil {
		t.Fatal("containerStats failure expected")
	}
}

func TestMHImageUpdate(t *testing.T) {
	if _, err := imageUpdate("  "); err == nil {
		t.Fatal("empty image should fail")
	}
	mhSetupDocker(t, "case \" $* \" in\n  *'image inspect'*) printf '%s' '[{\"Id\":\"sha256:local\",\"RepoDigests\":[\"repo@sha256:remote\"],\"Os\":\"linux\",\"Architecture\":\"amd64\"}]' ;;\n  *'manifest inspect'*) printf '%s' '[{\"Descriptor\":{\"digest\":\"sha256:remote\",\"platform\":{\"os\":\"linux\",\"architecture\":\"amd64\"}}}]' ;;\n  *) exit 1 ;;\nesac\n")
	result, err := imageUpdate("nginx:latest")
	if err != nil || result["updateAvailable"] != false || result["remote"] != "sha256:remote" {
		t.Fatalf("imageUpdate = %#v, %v", result, err)
	}
	if _, err := imageUpdate("-bad"); err == nil {
		t.Fatal("invalid image reference should fail")
	}

	mhSetupDocker(t, "case \" $* \" in\n  *'image inspect'*) printf '%s' '[{\"Id\":\"sha256:local\"}]' ;;\n  *'manifest inspect'*) exit 1 ;;\nesac\n")
	if _, err := imageUpdate("nginx:latest"); err == nil {
		t.Fatal("manifest failure should propagate")
	}

	mhSetupDocker(t, "case \" $* \" in\n  *'image inspect'*) printf '%s' '[{\"Id\":\"sha256:local\",\"RepoDigests\":[\"repo@sha256:old\"],\"Os\":\"linux\",\"Architecture\":\"amd64\"}]' ;;\n  *'manifest inspect'*) printf '%s' '[{\"Descriptor\":{\"digest\":\"sha256:new\",\"platform\":{\"os\":\"linux\",\"architecture\":\"amd64\"}}}]' ;;\nesac\n")
	result, err = imageUpdate("nginx:latest")
	if err != nil || result["updateAvailable"] != true || result["remote"] != "sha256:new" {
		t.Fatalf("updated image = %#v, %v", result, err)
	}

	mhSetupDocker(t, "case \" $* \" in\n  *'image inspect'*) printf '%s' '[{\"Id\":\"sha256:local\"}]' ;;\n  *'manifest inspect'*) printf '%s' '[{\"Descriptor\":{\"digest\":\"sha256:x\",\"platform\":{\"os\":\"linux\",\"architecture\":\"amd64\"}}}]' ;;\nesac\n")
	if _, err := imageUpdate("nginx:latest"); err == nil {
		t.Fatal("missing local repo digest should fail")
	}
}

func TestMHCompareImageManifestsEdges(t *testing.T) {
	if _, _, err := compareImageManifests(imageDetails{}, []byte("not json")); err == nil {
		t.Fatal("invalid manifest should fail")
	}
	if _, _, err := compareImageManifests(imageDetails{RepoDigests: []string{"x@sha256:a"}}, []byte(`{"Descriptor":{"digest":""}}`)); err == nil {
		t.Fatal("empty digest should produce no platform match")
	}
	local := imageDetails{ID: "id", RepoDigests: []string{"repo@sha256:one"}, OS: "linux", Architecture: "arm64"}
	raw := []byte(`[{"Descriptor":{"digest":"sha256:one"}},{"Descriptor":{"digest":"sha256:two","platform":{"os":"windows","architecture":"arm64"}}},{"Descriptor":{"digest":"sha256:three","platform":{"os":"linux","architecture":"amd64"}}}]`)
	if digest, updated, err := compareImageManifests(local, raw); err != nil || updated || digest != "sha256:one" {
		t.Fatalf("digest=%q updated=%v err=%v", digest, updated, err)
	}
}

func TestMHJSONResponse(t *testing.T) {
	rec := httptest.NewRecorder()
	jsonResponse(rec, map[string]string{"ok": "yes"}, http.StatusCreated)
	if rec.Code != http.StatusCreated || rec.Header().Get("Content-Type") != "application/json" || !strings.Contains(rec.Body.String(), "yes") {
		t.Fatalf("response = %d %q %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

// --- project helpers ---

func TestMHPathAndPasswordHelpers(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", "  ")
	if dataDir() != ".dockdog" {
		t.Fatalf("default dataDir = %q", dataDir())
	}
	t.Setenv("DOCKDOG_DATA_DIR", "/tmp/custom")
	if dataDir() != "/tmp/custom" || projectDir() != filepath.Join("/tmp/custom", "projects") ||
		projectPath("demo") != filepath.Join("/tmp/custom", "projects", "demo.yml") ||
		projectBackupPath("demo") != filepath.Join("/tmp/custom", "projects", "demo.bak") ||
		jobsPath() != filepath.Join("/tmp/custom", "jobs.json") {
		t.Fatal("unexpected data paths")
	}
	t.Setenv("DOCKDOG_PASSWORD", "  secret  ")
	if configuredPassword() != "secret" {
		t.Fatalf("configuredPassword = %q", configuredPassword())
	}
}

func TestMHProjectHelperErrors(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := saveProject("../bad", "y"); err == nil {
		t.Fatal("invalid saveProject name should fail")
	}
	if err := saveProject("demo", "y", strings.Repeat("x", (1<<20)+1)); err == nil {
		t.Fatal("oversized environment should fail")
	}
	if err := saveProject("demo", "y", "a", "b\x00c"); err == nil {
		t.Fatal("NUL override should fail")
	}
	if err := saveProject("demo", "y", "ENV=1"); err != nil {
		t.Fatal(err)
	}
	if err := saveProject("demo", "y", "ENV=2", "override"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := projectComposeConfig("../bad"); err == nil {
		t.Fatal("invalid projectComposeConfig name should fail")
	}
	env, override, err := projectComposeConfig("demo")
	if err != nil || env != "ENV=2" || override != "override" {
		t.Fatalf("config = %q, %q, %v", env, override, err)
	}
	env, override, err = projectComposeConfig("missing")
	if err != nil || env != "" || override != "" {
		t.Fatalf("missing config = %q, %q, %v", env, override, err)
	}
	if _, err := projectYAML("../bad"); err == nil {
		t.Fatal("invalid projectYAML name should fail")
	}
	if _, err := projectYAML("missing"); err == nil {
		t.Fatal("missing project should fail")
	}
	if err := rollbackProject("../bad"); err == nil {
		t.Fatal("invalid rollback name should fail")
	}
	exists, err := managedProjectExists("demo")
	if err != nil || !exists {
		t.Fatalf("exists = %v, %v", exists, err)
	}
	exists, err = managedProjectExists("missing")
	if err != nil || exists {
		t.Fatalf("missing exists = %v, %v", exists, err)
	}

	mhBrokenDataDir(t)
	if err := saveProject("demo", "y"); err == nil {
		t.Fatal("saveProject database error expected")
	}
	if _, _, err := projectComposeConfig("demo"); err == nil {
		t.Fatal("projectComposeConfig database error expected")
	}
	if _, err := projectYAML("demo"); err == nil {
		t.Fatal("projectYAML database error expected")
	}
	if err := rollbackProject("demo"); err == nil {
		t.Fatal("rollbackProject database error expected")
	}
	if _, err := managedProjectExists("demo"); err == nil {
		t.Fatal("managedProjectExists database error expected")
	}
	if _, err := listProjects(); err == nil {
		t.Fatal("listProjects database error expected")
	}
}

func TestMHListProjectsFiltersAndRedaction(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	updaterMu.Lock()
	previous := updater
	updater.Settings.ExcludedProjects = []string{"excluded"}
	updaterMu.Unlock()
	defer func() {
		updaterMu.Lock()
		updater = previous
		updaterMu.Unlock()
	}()
	if err := saveProject("included", "services:\n  app:\n    environment:\n      API_TOKEN: abc\n"); err != nil {
		t.Fatal(err)
	}
	if err := saveProject("excluded", "services: {}"); err != nil {
		t.Fatal(err)
	}
	projects, err := listProjects()
	if err != nil || len(projects) != 2 {
		t.Fatalf("projects = %#v, %v", projects, err)
	}
	byName := map[string]project{}
	for _, item := range projects {
		byName[item.Name] = item
	}
	if !byName["included"].AutoUpdate || byName["excluded"].AutoUpdate {
		t.Fatalf("autoUpdate flags = %#v", byName)
	}
	if strings.Contains(byName["included"].YAML, "abc") {
		t.Fatalf("secret not redacted: %q", byName["included"].YAML)
	}
}

func TestMHRedactYAMLEdges(t *testing.T) {
	input := "# PASSWORD: comment\nno colon line\n  my_token: value\n\tSECRET_KEY: value2\nplain: value"
	out := redactYAML(input)
	if !strings.Contains(out, "# PASSWORD: comment") || !strings.Contains(out, "no colon line") || !strings.Contains(out, "plain: value") {
		t.Fatalf("non-secret lines changed: %q", out)
	}
	if strings.Contains(out, "value2") || strings.Contains(out, "my_token: value") {
		t.Fatalf("secret leaked: %q", out)
	}
	if !strings.Contains(out, "  my_token: \"[已隐藏]\"") || !strings.Contains(out, "\tSECRET_KEY: \"[已隐藏]\"") {
		t.Fatalf("indentation not preserved: %q", out)
	}
}

// --- compose helpers ---

func TestMHLockAndEnsureComposeDir(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	unlock := lockComposeProject("demo")
	unlock()
	if _, err := ensureComposeProjectDir("../bad"); err == nil {
		t.Fatal("invalid name should fail")
	}
	dir, err := ensureComposeProjectDir("demo")
	if err != nil || !strings.HasSuffix(dir, filepath.Join("projects", "demo")) {
		t.Fatalf("dir = %q, %v", dir, err)
	}
	root := projectDir()
	if err := os.WriteFile(filepath.Join(root, "plain"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ensureComposeProjectDir("plain"); err == nil {
		t.Fatal("file at project path should be rejected")
	}
	mhBrokenDataDir(t)
	if _, err := ensureComposeProjectDir("demo"); err == nil {
		t.Fatal("broken data dir should fail")
	}
}

func TestMHWriteOptionalProjectFileAndAtomic(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "file.txt")
	if err := writeOptionalProjectFile(target, ""); err != nil {
		t.Fatal(err)
	}
	if err := writeOptionalProjectFile(target, "content"); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != "content" {
		t.Fatalf("content = %q, %v", content, err)
	}
	if err := writeOptionalProjectFile(target, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("file should be removed: %v", err)
	}
	nonEmptyDir := filepath.Join(dir, "nonempty")
	if err := os.Mkdir(nonEmptyDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyDir, "child"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeOptionalProjectFile(nonEmptyDir, ""); err == nil {
		t.Fatal("removing non-empty directory should fail")
	}

	if err := writeFileAtomic(filepath.Join(dir, "missing", "f"), []byte("x"), 0600); err == nil {
		t.Fatal("CreateTemp should fail for missing dir")
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	targetDir := filepath.Join(sub, "targetdir")
	if err := os.Mkdir(targetDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(targetDir, []byte("x"), 0600); err == nil {
		t.Fatal("rename onto directory should fail")
	}
	if err := writeFileAtomic(filepath.Join(sub, "ok.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(sub, "ok.txt"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode = %v, %v", info, err)
	}
}

func TestMHComposePreflightAnalyzers(t *testing.T) {
	issues, err := normalizedSafetyIssues([]byte(`{
		"services": {
			"z": {
				"privileged": true,
				"network_mode": "host",
				"pid": "host",
				"ipc": "host",
				"uts": "host",
				"userns_mode": "host",
				"cgroup": "host",
				"cap_add": ["CAP_SYS_ADMIN", "CAP_NET_ADMIN"],
				"security_opt": ["apparmor:unconfined", "label:disable"],
				"devices": ["/dev/sda"],
				"volumes": [
					{"type": "bind", "source": " /var/run/docker.sock "},
					{"type": "bind", "source": "/run/podman.sock"},
					{"type": "volume", "source": "containerd.sock"},
					{"type": "bind", "source": "  "},
					{"type": "bind", "source": "/data"}
				]
			},
			"a": {"security_opt": ["label=disable"]}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) < 10 {
		t.Fatalf("issues = %#v", issues)
	}
	joined := strings.Join(issues, "\n")
	for _, want := range []string{"privileged", "network_mode 使用 host", "pid 使用 host", "ipc 使用 host", "uts 使用 host", "userns_mode 使用 host", "cgroup 使用 host", "SYS_ADMIN", "apparmor:unconfined", "label:disable", "devices", "docker.sock", "podman.sock", "a: security_opt"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing issue %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "NET_ADMIN") || strings.Contains(joined, "containerd.sock") {
		t.Fatalf("safe items were flagged: %q", joined)
	}
	if _, err := normalizedSafetyIssues([]byte("{")); err == nil {
		t.Fatal("invalid safety JSON should fail")
	}

	mounts, err := normalizedBindMounts([]byte(`{"services":{"a":{"volumes":[{"type":"bind","source":"/srv/other/../data"},{"type":"bind","source":"/srv/data"},{"type":"bind","source":"relative"},{"type":"volume","source":"/abs"}]}}}`))
	if err != nil || len(mounts) != 1 || mounts[0] != "/srv/data" {
		t.Fatalf("mounts = %#v, %v", mounts, err)
	}
	if _, err := normalizedBindMounts([]byte("{")); err == nil {
		t.Fatal("invalid bind JSON should fail")
	}
}

func TestMHNormalizedPortConflictsBranches(t *testing.T) {
	mhSetupDocker(t, "printf '%s\\n' '{\"ID\":\"own1\"}'\n")
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := os.MkdirAll(dataDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := putAppState("port-manager", `{"start":1,"end":65535,"notes":{},"reservations":{"udp:9000":"other"}}`); err != nil {
		t.Fatal(err)
	}
	compose := []byte(`{"services":{"web":{"ports":[{"published":null},{"published":9000,"protocol":"UDP"}]}}}`)
	conflicts, err := normalizedPortConflicts("web", compose)
	if err != nil || len(conflicts) != 1 || conflicts[0] != "9000" {
		t.Fatalf("reserved conflict = %#v, %v", conflicts, err)
	}
	if conflicts, err := normalizedPortConflicts("web", []byte(`{"services":{"web":{"ports":[{"published":null}]}}}`)); err != nil || conflicts != nil {
		t.Fatalf("no published ports = %#v, %v", conflicts, err)
	}
	if _, err := normalizedPortConflicts("web", []byte("{")); err == nil {
		t.Fatal("invalid compose JSON should fail")
	}

	mhSetupDocker(t, "case \" $* \" in\n  *' ps '*) exit 1 ;;\nesac\n")
	if _, err := normalizedPortConflicts("web", []byte(`{"services":{"web":{"ports":[{"published":8080}]}}}`)); err == nil {
		t.Fatal("project container lookup failure should propagate")
	}

	mhSetupDocker(t, "case \" $* \" in\n  *' ps --filter '*) printf '' ;;\n  *' ps -a '*) exit 1 ;;\nesac\n")
	if _, err := normalizedPortConflicts("web", []byte(`{"services":{"web":{"ports":[{"published":8080}]}}}`)); err == nil {
		t.Fatal("listContainers failure should propagate")
	}

	mhSetupDocker(t, "case \" $* \" in\n  *' ps --filter '*) printf 'own1\\n' ;;\n  *' ps -a '*) printf '%s\\n' '{\"ID\":\"other\",\"State\":\"running\",\"Ports\":\"0.0.0.0:8080->80/tcp\"}' ;;\nesac\n")
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := os.MkdirAll(dataDir(), 0700); err != nil {
		t.Fatal(err)
	}
	conflicts, err = normalizedPortConflicts("web", []byte(`{"services":{"web":{"ports":[{"published":8080,"protocol":"tcp"},{"published":8080}]}}}`))
	if err != nil || len(conflicts) != 1 || conflicts[0] != "8080" {
		t.Fatalf("container conflict = %#v, %v", conflicts, err)
	}

	mhSetupDocker(t, "printf ''\n")
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := os.MkdirAll(dataDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := putAppState("port-manager", "invalid"); err != nil {
		t.Fatal(err)
	}
	if _, err := normalizedPortConflicts("web", []byte(`{"services":{"web":{"ports":[{"published":8080}]}}}`)); err == nil {
		t.Fatal("port state load error should propagate")
	}
}

func TestMHHostListenerAndPortHelpers(t *testing.T) {
	if hostListenerConflicts(requestedPort{"bad", "tcp"}, []managedPort{{Port: 80, Protocol: "tcp", Source: "主机"}}, nil, nil) {
		t.Fatal("invalid range should not conflict")
	}
	if hostListenerConflicts(requestedPort{"80", "tcp"}, []managedPort{{Port: 80, Protocol: "tcp", Source: "容器"}}, nil, nil) {
		t.Fatal("non-host listener should not conflict")
	}
	if portBindingOverlaps("bad", "0.0.0.0:80->80/tcp") {
		t.Fatal("invalid requested range should not overlap")
	}
	if portBindingProtocolOverlaps("80", "", "nobinding,0.0.0.0:bad->80/tcp") {
		t.Fatal("invalid binding should not overlap")
	}
	if !portBindingProtocolOverlaps("80", "", "80->80") {
		t.Fatal("binding without colon/host should overlap")
	}
	if portBindingProtocolOverlaps("80", "tcp", "0.0.0.0:80->80/udp") {
		t.Fatal("protocol mismatch should not overlap")
	}
	cases := []struct {
		value     string
		low, high int
		ok        bool
	}{
		{"80", 80, 80, true},
		{"80-90", 80, 90, true},
		{"1-2-3", 0, 0, false},
		{"abc", 0, 0, false},
		{"0", 0, 0, false},
		{"65536", 0, 0, false},
		{"80-abc", 0, 0, false},
		{"90-80", 0, 0, false},
		{"80-65536", 0, 0, false},
	}
	for _, c := range cases {
		low, high, ok := parsePortRange(c.value)
		if low != c.low || high != c.high || ok != c.ok {
			t.Errorf("parsePortRange(%q) = %d,%d,%v want %d,%d,%v", c.value, low, high, ok, c.low, c.high, c.ok)
		}
	}
}

func TestMHNormalizeComposeYAMLBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if _, err := normalizeComposeYAML("../bad", "services: {}"); err == nil {
		t.Fatal("invalid name should fail")
	}
	if _, err := normalizeComposeYAML("demo", "  "); err == nil {
		t.Fatal("empty yaml should fail")
	}
	if _, err := normalizeComposeYAML("demo", strings.Repeat("x", (1<<20)+1)); err == nil {
		t.Fatal("oversized yaml should fail")
	}
	if _, err := normalizeComposeYAML("demo", "services: {}", strings.Repeat("x", (1<<20)+1)); err == nil {
		t.Fatal("oversized env should fail")
	}
	if _, err := normalizeComposeYAML("demo", "services: {}", "a", "b\x00"); err == nil {
		t.Fatal("NUL override should fail")
	}
	mhSetupDocker(t, "printf '%s' '{\"services\":{}}'\n")
	normalized, err := normalizeComposeYAML("demo", "services: {}", "KEY=value", "services: {}")
	if err != nil || !json.Valid(normalized) {
		t.Fatalf("normalized = %s, %v", normalized, err)
	}
	normalized, err = normalizeComposeYAML("demo", "services: {}", "KEY=value")
	if err != nil || !json.Valid(normalized) {
		t.Fatalf("env normalized = %s, %v", normalized, err)
	}
	normalized, err = normalizeComposeYAML("demo", "services: {}", "KEY=value", "")
	if err != nil || !json.Valid(normalized) {
		t.Fatalf("empty override normalized = %s, %v", normalized, err)
	}
	mhSetupDocker(t, "exit 1\n")
	if _, err := normalizeComposeYAML("demo", "services: {}"); err == nil {
		t.Fatal("docker config failure should propagate")
	}
	mhSetupDocker(t, "printf 'not json'\n")
	if _, err := normalizeComposeYAML("demo", "services: {}"); err == nil {
		t.Fatal("invalid JSON output should fail")
	}
	mhBrokenDataDir(t)
	if _, err := normalizeComposeYAML("demo", "services: {}"); err == nil {
		t.Fatal("directory creation failure should propagate")
	}
}

func TestMHBuildComposePreflightBranches(t *testing.T) {
	mhSetupDocker(t, "printf '%s' '{\"services\":{}}'\n")
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	result, err := buildComposePreflight("demo", "services: {}", "ENV=1")
	if err != nil || !result.Valid || result.RequiresConfirmation {
		t.Fatalf("preflight = %#v, %v", result, err)
	}
	if _, err := buildComposePreflight("../bad", "services: {}"); err == nil {
		t.Fatal("normalize error should propagate")
	}
	// Port conflicts error
	mhSetupDocker(t, "case \" $* \" in\n  *' config --format json '*) printf '%s' '{\"services\":[]}' ;;\nesac\n")
	if _, err := buildComposePreflight("demo", "services: {}"); err == nil {
		t.Fatal("port conflict analysis error should propagate")
	}
	// Bind mount analysis error (port analysis succeeds)
	mhSetupDocker(t, "case \" $* \" in\n  *' config --format json '*) printf '%s' '{\"services\":{\"web\":{\"volumes\":\"bad\"}}}' ;;\n  *' ps '*) printf '' ;;\nesac\n")
	if _, err := buildComposePreflight("demo", "services: {}"); err == nil {
		t.Fatal("bind mount analysis error should propagate")
	}
	// Safety analysis error (bind analysis succeeds)
	mhSetupDocker(t, "case \" $* \" in\n  *' config --format json '*) printf '%s' '{\"services\":{\"web\":{\"devices\":\"bad\"}}}' ;;\n  *' ps '*) printf '' ;;\nesac\n")
	if _, err := buildComposePreflight("demo", "services: {}"); err == nil {
		t.Fatal("safety analysis error should propagate")
	}
}

func TestMHParseStatusesAndReadinessBranches(t *testing.T) {
	if statuses, err := parseComposeStatuses(nil); err != nil || statuses != nil {
		t.Fatalf("empty statuses = %#v, %v", statuses, err)
	}
	if _, err := parseComposeStatuses([]byte("[bad")); err == nil {
		t.Fatal("invalid JSON array should fail")
	}
	if _, err := parseComposeStatuses([]byte("bad-line")); err == nil {
		t.Fatal("invalid line status should fail")
	}
	ready, err := evaluateComposeReadiness(map[string]composeServiceDefinition{"web": {}}, nil)
	if err != nil || ready {
		t.Fatalf("no statuses ready=%v err=%v", ready, err)
	}
	ready, err = evaluateComposeReadiness(map[string]composeServiceDefinition{"web": {}, "db": {}}, []composeStatus{{Service: "web", State: "running"}})
	if err != nil || ready {
		t.Fatalf("missing service ready=%v err=%v", ready, err)
	}
	ready, err = evaluateComposeReadiness(map[string]composeServiceDefinition{"web": {}}, []composeStatus{{Service: "web", State: "created"}})
	if err != nil || ready {
		t.Fatalf("created state ready=%v err=%v", ready, err)
	}
	ready, err = evaluateComposeReadiness(map[string]composeServiceDefinition{"migrate": {}}, []composeStatus{{Service: "migrate", State: "exited", ExitCode: 1}})
	if err == nil || ready {
		t.Fatal("nonzero exited service should fail")
	}
	services := map[string]composeServiceDefinition{
		"web": {DependsOn: map[string]struct {
			Condition string `json:"condition"`
		}{"migrate": {Condition: "service_completed_successfully"}}},
		"migrate": {},
	}
	ready, err = evaluateComposeReadiness(services, []composeStatus{{Service: "web", State: "running"}, {Service: "migrate", State: "exited", ExitCode: 1}})
	if err == nil || ready {
		t.Fatal("failed dependency should fail readiness")
	}
	ready, err = evaluateComposeReadiness(map[string]composeServiceDefinition{"web": {}}, []composeStatus{{Service: "web", State: "running"}, {Service: "web", State: "paused"}})
	if err != nil || ready {
		t.Fatalf("multiple instances ready=%v err=%v", ready, err)
	}
}

func TestMHVerifyComposeProjectContextBranches(t *testing.T) {
	if err := verifyComposeProject("demo", "compose.yml", []byte("{")); err == nil {
		t.Fatal("invalid normalized JSON should fail")
	}
	t.Setenv("COMPOSE_PROFILES", " extra , ")
	if err := verifyComposeProject("demo", "compose.yml", []byte(`{"services":{"web":{"profiles":["disabled"]}}}`)); err == nil {
		t.Fatal("no active services should fail")
	}
	mhSetupDocker(t, "case \" $* \" in\n  *' ps '*) printf '%s\\n' '{\"Service\":\"web\",\"State\":\"running\"}' ;;\nesac\n")
	t.Setenv("COMPOSE_PROFILES", "enabled,other")
	if err := verifyComposeProject("demo", "compose.yml", []byte(`{"services":{"web":{"profiles":["enabled"]}}}`)); err != nil {
		t.Fatalf("profiled service should be enabled: %v", err)
	}
	// Disabled profile is removed while active service remains.
	if err := verifyComposeProject("demo", "compose.yml", []byte(`{"services":{"web":{"profiles":["enabled"]},"hidden":{"profiles":["disabled"]}}}`)); err != nil {
		t.Fatalf("mixed profiles failed: %v", err)
	}
	// docker ps fails with canceled context, returning context error.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := verifyComposeProjectContext(ctx, "demo", "compose.yml", []byte(`{"services":{"web":{}}}`))
	if err == nil {
		t.Fatal("canceled context should fail verification")
	}
	// docker ps fails and context deadline expires during wait.
	ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	mhSetupDocker(t, "exit 1\n")
	err = verifyComposeProjectContext(ctx, "demo", "compose.yml", []byte(`{"services":{"web":{}}}`))
	if err == nil {
		t.Fatal("docker failure should fail verification")
	}
	// Invalid ps status output.
	mhSetupDocker(t, "printf 'bad-line\\n'\n")
	if err := verifyComposeProject("demo", "compose.yml", []byte(`{"services":{"web":{}}}`)); err == nil {
		t.Fatal("invalid status output should fail")
	}
	// Readiness error (unhealthy).
	mhSetupDocker(t, "printf '%s\\n' '{\"Service\":\"web\",\"State\":\"running\",\"Health\":\"unhealthy\"}'\n")
	if err := verifyComposeProject("demo", "compose.yml", []byte(`{"services":{"web":{}}}`)); err == nil {
		t.Fatal("unhealthy service should fail verification")
	}
}

func TestMHComposeRunProgressAndActions(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("COMPOSE_PROFILES", "")
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n  *' config --format json '*) printf '%s' '{\"services\":{\"web\":{}}}' ;;\n  *' ps --all --format json '*) printf '%s' '[{\"Service\":\"web\",\"State\":\"running\"}]' ;;\n  *' pull '*) printf 'pulled\\n' ;;\n  *' up '*) printf 'started\\n' ;;\n  *' restart '*) exit 0 ;;\n  *' down '*) printf 'stopped\\n' ;;\n  *) exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var progress []string
	if err := runComposeProjectWithProgress("demo", "services: {}", "deploy", func(step, detail string) {
		progress = append(progress, step)
	}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(progress, "|")
	for _, want := range []string{"Compose 配置校验完成", "正在启动 Compose", "Compose 已启动", "等待服务就绪"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing progress %q in %q", want, joined)
		}
	}
	if _, err := os.Stat(filepath.Join(projectDir(), "demo", "compose.yml")); err != nil {
		t.Fatalf("compose file missing: %v", err)
	}

	// update runs pull then up; verify progress includes pull.
	progress = nil
	if err := runComposeProjectUnlockedContext(context.Background(), "demo", "services: {}", "update", func(step, detail string) {
		progress = append(progress, step)
	}, "ENV=1", "services: {}"); err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(progress, "|")
	if !strings.Contains(joined, "正在拉取镜像") || !strings.Contains(joined, "镜像拉取完成") {
		t.Fatalf("update progress = %q", joined)
	}
	if _, err := os.Stat(filepath.Join(projectDir(), "demo", "compose.override.yml")); err != nil {
		t.Fatalf("override file missing: %v", err)
	}

	// rollback runs up too; down runs down and skips verify.
	for _, action := range []string{"rollback", "down"} {
		if err := runComposeProject("demo", "services: {}", action); err != nil {
			t.Fatalf("%s failed: %v", action, err)
		}
	}
	// action with no progress and database-stored config
	if err := saveProject("stored", "services: {}", "A=1", "services: {}"); err != nil {
		t.Fatal(err)
	}
	if err := runComposeProject("stored", "services: {}", "restart"); err != nil {
		t.Fatal(err)
	}
	if err := runComposeProjectUnlocked("stored", "services: {}", "deploy", nil); err != nil {
		t.Fatal(err)
	}
}

func TestMHComposeRunFailureBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	// Missing docker binary -> config validation fails.
	mhSetupNoDocker(t)
	var progress []string
	err := runComposeProjectWithProgress("demo", "services: {}", "deploy", func(step, detail string) {
		progress = append(progress, step+":"+detail)
	})
	if err == nil || !strings.Contains(err.Error(), "Compose 配置校验失败") {
		t.Fatalf("validation failure = %v", err)
	}
	if len(progress) == 0 || !strings.Contains(progress[0], "Compose 配置校验失败") {
		t.Fatalf("failure progress = %#v", progress)
	}

	// Canceled context is rejected immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runComposeProjectUnlockedContext(ctx, "demo", "services: {}", "deploy", nil); err != context.Canceled {
		t.Fatalf("canceled context error = %v", err)
	}

	// Invalid config arguments fail before docker.
	if err := runComposeProjectUnlockedContext(context.Background(), "demo", "services: {}", "deploy", nil, strings.Repeat("x", (1<<20)+1)); err == nil {
		t.Fatal("oversized env should fail")
	}
	if err := runComposeProjectUnlockedContext(context.Background(), "demo", "services: {}", "deploy", nil, "a", "b\x00"); err == nil {
		t.Fatal("NUL override should fail")
	}

	// Invalid project name fails ensureComposeProjectDir.
	if err := runComposeProjectUnlockedContext(context.Background(), "../bad", "services: {}", "deploy", nil, ""); err == nil {
		t.Fatal("invalid project name should fail")
	}

	// projectComposeConfig database error.
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	if err := os.MkdirAll(projectDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(projectDir(), "envdir"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(projectDir(), "envdir", ".env"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir(), "envdir", ".env", "child"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runComposeProjectUnlockedContext(context.Background(), "envdir", "services: {}", "deploy", nil, "A=1"); err == nil {
		t.Fatal("writeOptionalProjectFile failure should propagate")
	}
}

func TestMHComposeRunPullAndStartFailures(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n  *' config --format json '*) printf '%s' '{\"services\":{\"web\":{}}}' ;;\n  *' pull '*) exit 1 ;;\n  *' up '*) exit 1 ;;\n  *' ps --all --format json '*) printf '%s' '[{\"Service\":\"web\",\"State\":\"running\"}]' ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var progress []string
	err := runComposeProjectUnlockedContext(context.Background(), "demo", "services: {}", "update", func(step, detail string) {
		progress = append(progress, step)
	}, "", "")
	if err == nil {
		t.Fatal("pull failure expected")
	}
	if !strings.Contains(strings.Join(progress, "|"), "拉取镜像失败") {
		t.Fatalf("pull failure progress = %#v", progress)
	}
	progress = nil
	err = runComposeProjectUnlockedContext(context.Background(), "demo", "services: {}", "deploy", func(step, detail string) {
		progress = append(progress, step)
	}, "", "")
	if err == nil {
		t.Fatal("up failure expected")
	}
	if !strings.Contains(strings.Join(progress, "|"), "Compose 启动失败") {
		t.Fatalf("start failure progress = %#v", progress)
	}
}

func TestMHRestoreComposeRuntime(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	bin := t.TempDir()
	script := "#!/bin/sh\ncase \" $* \" in\n  *' config --format json '*) printf '%s' '{\"services\":{\"web\":{}}}' ;;\n  *' ps --all --format json '*) printf '%s' '[{\"Service\":\"web\",\"State\":\"running\"}]' ;;\n  *' up '*) exit 0 ;;\n  *' down '*) exit 0 ;;\n  *) exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := saveProject("demo", "services: {}", "", ""); err != nil {
		t.Fatal(err)
	}
	cause := fmt.Errorf("boom")
	if err := restoreComposeRuntime("demo", "candidate", "previous", true, cause); err != cause {
		t.Fatalf("existed restore error = %v", err)
	}
	if err := restoreComposeRuntime("fresh", "candidate", "previous", false, cause, "", ""); err != cause {
		t.Fatalf("fresh restore error = %v", err)
	}

	mhSetupNoDocker(t)
	if err := restoreComposeRuntime("demo", "candidate", "previous", true, cause); err == nil || !strings.Contains(err.Error(), "恢复运行状态失败") {
		t.Fatalf("restore failure = %v", err)
	}
	if err := restoreComposeRuntime("fresh", "candidate", "previous", false, cause, "", ""); err == nil || !strings.Contains(err.Error(), "恢复运行状态失败") {
		t.Fatalf("fresh restore failure = %v", err)
	}
}

// --- storage, auth, jobs, info, routes ---

func TestMHStorageInfoBranches(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKDOG_STORAGE_PATH", dir)
	info := storageInfo()
	if info["path"] != dir || info["writable"] != true || info["error"] != nil {
		t.Fatalf("storage info = %#v", info)
	}
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("DOCKDOG_STORAGE_PATH", missing)
	info = storageInfo()
	if info["path"] != missing || info["error"] == nil {
		t.Fatalf("missing path info = %#v", info)
	}
	blocked := t.TempDir()
	if err := os.Mkdir(filepath.Join(blocked, ".dockdog-write-test"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKDOG_STORAGE_PATH", blocked)
	info = storageInfo()
	if info["writable"] != false || info["error"] != nil {
		t.Fatalf("blocked storage info = %#v", info)
	}
	t.Setenv("DOCKDOG_STORAGE_PATH", "")
	t.Setenv("DOCKDOG_DATA_DIR", dir)
	if info := storageInfo(); info["path"] != dir {
		t.Fatalf("default storage path = %#v", info)
	}
}

func TestMHAuthenticatedBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "")
	if !authenticated(httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Fatal("auth disabled should allow")
	}
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	if authenticated(httptest.NewRequest(http.MethodGet, "/", nil)) {
		t.Fatal("missing cookie should fail")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: ""})
	if authenticated(req) {
		t.Fatal("empty cookie should fail")
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: "unknown"})
	if authenticated(req) {
		t.Fatal("unknown session should fail")
	}
	expired := "expired-token"
	sessionMu.Lock()
	sessions[expired] = adminSession{ExpiresAt: time.Now().Add(-time.Minute)}
	sessionMu.Unlock()
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: "dockdog_session", Value: expired})
	if authenticated(req) {
		t.Fatal("expired session should fail")
	}
	sessionMu.RLock()
	_, stillThere := sessions[expired]
	sessionMu.RUnlock()
	if stillThere {
		t.Fatal("expired session not deleted")
	}
}

func TestMHSessionHelpers(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "secret")
	if token := newSession(); len(token) != 48 {
		t.Fatalf("session token = %q", token)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/session", nil)
	req.RemoteAddr = "1.2.3.4:5678"
	req.Header.Set("User-Agent", "mh-agent")
	token := createSession(req)
	sessionMu.RLock()
	item, ok := sessions[token]
	sessionMu.RUnlock()
	if !ok || item.RemoteAddr != "1.2.3.4:5678" || item.UserAgent != "mh-agent" || item.ExpiresAt.Before(time.Now()) {
		t.Fatalf("session = %#v, %v", item, ok)
	}
	if token2 := createSession(nil); token2 == "" {
		t.Fatal("nil request session failed")
	}
	revokeSession(token)
	sessionMu.RLock()
	_, ok = sessions[token]
	sessionMu.RUnlock()
	if ok {
		t.Fatal("revoked token still present")
	}
}

func TestMHJobHelperBranches(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	item, err := newJob("compose-deploy", "demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := getJob("missing"); ok {
		t.Fatal("missing job found")
	}
	if err := updateJob("missing", "running", "x", nil); err == nil {
		t.Fatal("updating missing job should fail")
	}
	if err := updateJob(item.ID, "running", "working", nil); err != nil {
		t.Fatal(err)
	}
	if err := updateJob(item.ID, "succeeded", "done", nil); err != nil {
		t.Fatal(err)
	}
	if err := updateJob(item.ID, "failed", "already done", fmt.Errorf("x")); err != nil {
		t.Fatal(err)
	}
	if err := appendJobLog(item.ID, "step", "line"); err != nil {
		t.Fatal(err)
	}
	got, ok := getJob(item.ID)
	if !ok || got.Logs == "" || got.Step != "step" {
		t.Fatalf("job = %#v", got)
	}
	if err := loadJobs(); err != nil {
		t.Fatal(err)
	}

	mhBrokenDataDir(t)
	if _, err := newJob("k", "p"); err == nil {
		t.Fatal("newJob database error expected")
	}
	if err := updateJob("id", "running", "s", nil); err == nil {
		t.Fatal("updateJob database error expected")
	}
	if err := appendJobLog("id", "s", "o"); err == nil {
		t.Fatal("appendJobLog database error expected")
	}
	if _, ok := getJob("id"); ok {
		t.Fatal("getJob database error should return false")
	}
	if err := loadJobs(); err == nil {
		t.Fatal("loadJobs database error expected")
	}
}

func TestMHSystemInfo(t *testing.T) {
	mhSetupDocker(t, "printf '24.0.1\\n'\n")
	info := systemInfo()
	if info["docker"] != true || info["version"] != "24.0.1" {
		t.Fatalf("system info = %#v", info)
	}
	mhSetupDocker(t, "exit 1\n")
	info = systemInfo()
	if info["docker"] != false || info["error"] == nil {
		t.Fatalf("failed system info = %#v", info)
	}
}

func TestMHAppRoutesAndProductionMiddleware(t *testing.T) {
	t.Setenv("DOCKDOG_DATA_DIR", t.TempDir())
	t.Setenv("DOCKDOG_PASSWORD", "")
	handler := appRoutes(fstest.MapFS{
		"index.html": {Data: []byte("entry")},
		"sub.txt":    {Data: []byte("sub")},
	})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodHead, "/overview", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HEAD overview = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/overview", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST overview = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sub.txt", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "sub" {
		t.Fatalf("static file = %d %q", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/unknown", nil))
	if rec.Code == 0 {
		t.Fatal("api route did not respond")
	}

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/limited" {
			_, _ = io.ReadAll(r.Body)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	middleware := productionMiddleware(next)
	rec = httptest.NewRecorder()
	middleware.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/limited", strings.NewReader("body")))
	if rec.Code != http.StatusNoContent || rec.Header().Get("X-Content-Type-Options") != "nosniff" ||
		rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("middleware response = %d %#v", rec.Code, rec.Header())
	}
	rec = httptest.NewRecorder()
	middleware.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("root middleware response = %d", rec.Code)
	}
	panicking := productionMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	rec = httptest.NewRecorder()
	panicking.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/p", nil))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "服务器内部错误") {
		t.Fatalf("panic response = %d %q", rec.Code, rec.Body.String())
	}
}

func TestMHRunDockerProgressAndWriterExtra(t *testing.T) {
	mhSetupDocker(t, "printf 'abc'\n")
	out, err := dockerWithProgress("step", func(step, chunk string) {}, "ok")
	if err != nil || string(out) != "abc" {
		t.Fatalf("dockerWithProgress = %q, %v", out, err)
	}
	var buf bytes.Buffer
	writer := &dockerProgressWriter{report: func(chunk string) { buf.WriteString(chunk) }}
	_, _ = writer.Write([]byte("hello"))
	if buf.String() != "hello" {
		t.Fatalf("reported = %q", buf.String())
	}
}
