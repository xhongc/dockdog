package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
)

//go:embed web
var web embed.FS

type container struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Status  string `json:"status"`
	Ports   string `json:"ports"`
	Health  string `json:"health"`
	Project string `json:"project,omitempty"`
}

type resourceStat struct {
	Name          string `json:"name"`
	CPU           string `json:"cpu"`
	Memory        string `json:"memory"`
	MemoryPercent string `json:"memoryPercent"`
}

type composeRequest struct {
	Name        string `json:"name"`
	YAML        string `json:"yaml"`
	Environment string `json:"environment"`
	Override    string `json:"override"`
	Replace     bool   `json:"replace"`
	Confirm     bool   `json:"confirm"`
	// EnforceSafety makes beginComposeDeployment refuse Compose files that hand
	// a container control over the host. It is only set for Agent tool calls
	// (never decoded from JSON), so manual deployments in the Compose editor
	// keep their full capabilities; the editor only sees safetyIssues as advice.
	EnforceSafety bool `json:"-"`
}

type composePreflight struct {
	Valid                bool     `json:"valid"`
	ProjectExists        bool     `json:"projectExists"`
	RequiresConfirmation bool     `json:"requiresConfirmation"`
	BindMounts           []string `json:"bindMounts,omitempty"`
	PortConflicts        []string `json:"portConflicts,omitempty"`
	SafetyIssues         []string `json:"safetyIssues,omitempty"`
}

type project struct {
	Name         string    `json:"name"`
	UpdatedAt    time.Time `json:"updatedAt"`
	YAML         string    `json:"yaml"`
	AutoUpdate   bool      `json:"autoUpdate"`
	ImportedOnly bool      `json:"importedOnly,omitempty"`
}

type job struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Project   string    `json:"project,omitempty"`
	Status    string    `json:"status"`
	Step      string    `json:"step"`
	Logs      string    `json:"logs,omitempty"`
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

const sessionTTL = 24 * time.Hour

var (
	sessionMu           sync.RWMutex
	sessions            = map[string]adminSession{}
	projectMu           sync.Mutex
	composeProjectLocks sync.Map
	deployCancels       sync.Map
	terminalUpgrader    = websocket.Upgrader{ReadBufferSize: 4096, WriteBufferSize: 4096}
	terminalSlots       = make(chan struct{}, 4)
)

func serveContainerTerminal(w http.ResponseWriter, r *http.Request, id string) {
	if !validResourceID(id) {
		jsonResponse(w, map[string]string{"error": "容器标识无效"}, http.StatusBadRequest)
		return
	}
	select {
	case terminalSlots <- struct{}{}:
		defer func() { <-terminalSlots }()
	default:
		jsonResponse(w, map[string]string{"error": "终端连接数已满"}, http.StatusServiceUnavailable)
		return
	}
	conn, err := terminalUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", id, "/bin/sh")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = conn.WriteMessage(websocket.TextMessage, []byte("无法打开容器终端"))
		_ = conn.Close()
		return
	}
	output, outputWriter, err := os.Pipe()
	if err != nil {
		_ = conn.WriteMessage(websocket.TextMessage, []byte("无法读取容器终端"))
		_ = conn.Close()
		return
	}
	cmd.Stdout, cmd.Stderr = outputWriter, outputWriter
	if err := cmd.Start(); err != nil {
		_ = output.Close()
		_ = outputWriter.Close()
		_ = stdin.Close()
		_ = conn.WriteMessage(websocket.TextMessage, []byte("启动容器终端失败"))
		_ = conn.Close()
		return
	}
	_ = outputWriter.Close()
	defer func() {
		_ = conn.Close()
		_ = stdin.Close()
		_ = output.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}()
	sessionDone := make(chan struct{})
	defer close(sessionDone)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-sessionDone:
		}
	}()
	conn.SetReadLimit(16 << 10)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
	outputDone := make(chan struct{})
	go func() {
		defer close(outputDone)
		buf := make([]byte, 4096)
		for {
			n, readErr := output.Read(buf)
			if n > 0 {
				if writeErr := conn.WriteMessage(websocket.TextMessage, buf[:n]); writeErr != nil {
					return
				}
			}
			if readErr != nil {
				_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "shell 已退出"), time.Now().Add(time.Second))
				_ = conn.Close()
				return
			}
		}
	}()
	for {
		messageType, message, readErr := conn.ReadMessage()
		if readErr != nil {
			return
		}
		if messageType != websocket.TextMessage && messageType != websocket.BinaryMessage {
			continue
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		if _, err := stdin.Write(message); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-outputDone:
			return
		default:
		}
	}
}

func docker(args ...string) ([]byte, error) {
	return dockerWithTimeout(45*time.Second, args...)
}

func dockerWithTimeout(timeout time.Duration, args ...string) ([]byte, error) {
	return dockerWithContext(context.Background(), timeout, args...)
}

func dockerWithContext(parent context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	return runDocker(parent, timeout, false, args...)
}

func runDocker(parent context.Context, timeout time.Duration, stdoutOnly bool, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	configDir, cleanup, configErr := temporaryDockerConfig()
	if configErr != nil {
		return nil, configErr
	}
	defer cleanup()
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+configDir)
	var diagnostics bytes.Buffer
	if stdoutOnly {
		cmd.Stderr = &diagnostics
	}
	var out []byte
	var err error
	if stdoutOnly {
		out, err = cmd.Output()
	} else {
		out, err = cmd.CombinedOutput()
	}
	if err != nil {
		return nil, fmt.Errorf("docker %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)+"\n"+diagnostics.String()))
	}
	return out, nil
}

func dockerWithProgress(step string, progress func(string, string), args ...string) ([]byte, error) {
	return dockerWithProgressContext(context.Background(), step, progress, args...)
}

func dockerWithProgressContext(parent context.Context, step string, progress func(string, string), args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	configDir, cleanup, configErr := temporaryDockerConfig()
	if configErr != nil {
		return nil, configErr
	}
	defer cleanup()
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+configDir)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	var output bytes.Buffer
	var outputMu sync.Mutex
	copyOutput := func(reader io.Reader) {
		buf := make([]byte, 4096)
		for {
			n, readErr := reader.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				outputMu.Lock()
				output.Write(buf[:n])
				outputMu.Unlock()
				progress(step, chunk)
			}
			if readErr != nil {
				return
			}
		}
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var readers sync.WaitGroup
	readers.Add(2)
	go func() { defer readers.Done(); copyOutput(stdout) }()
	go func() { defer readers.Done(); copyOutput(stderr) }()
	err = cmd.Wait()
	readers.Wait()
	outputMu.Lock()
	result := bytes.TrimSpace(output.Bytes())
	outputMu.Unlock()
	if err != nil {
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("docker %s 超时（15 分钟）", strings.Join(args, " "))
		}
		return nil, fmt.Errorf("docker %s 执行失败", strings.Join(args, " "))
	}
	return result, nil
}

type imageResource struct {
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Size       string `json:"size"`
	CreatedAt  string `json:"createdAt"`
}

type volumeResource struct {
	Name       string `json:"name"`
	Driver     string `json:"driver"`
	Mountpoint string `json:"mountpoint"`
}

type networkResource struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Driver string `json:"driver"`
	Scope  string `json:"scope"`
}

type managedPort struct {
	Port       int        `json:"port"`
	Protocol   string     `json:"protocol"`
	Source     string     `json:"source"`
	Service    string     `json:"service,omitempty"`
	Note       string     `json:"note,omitempty"`
	ReservedBy string     `json:"reservedBy,omitempty"`
	ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
}

type requestedPort struct{ value, protocol string }

type portManagerState struct {
	Start              int                  `json:"start"`
	End                int                  `json:"end"`
	Notes              map[string]string    `json:"notes"`
	Reservations       map[string]string    `json:"reservations"`
	ReservationExpires map[string]time.Time `json:"reservationExpires,omitempty"`
}

var portManagerMu sync.Mutex

func loadPortManagerState() (portManagerState, error) {
	state := portManagerState{Start: 1, End: 65535, Notes: map[string]string{}, Reservations: map[string]string{}, ReservationExpires: map[string]time.Time{}}
	value, ok, err := getAppState("port-manager")
	if err != nil || !ok {
		return state, err
	}
	if err := json.Unmarshal([]byte(value), &state); err != nil {
		return state, err
	}
	if state.Start < 1 || state.Start > 65535 {
		state.Start = 1
	}
	if state.End < state.Start || state.End > 65535 {
		state.End = 65535
	}
	if state.Notes == nil {
		state.Notes = map[string]string{}
	}
	if state.Reservations == nil {
		state.Reservations = map[string]string{}
	}
	if state.ReservationExpires == nil {
		state.ReservationExpires = map[string]time.Time{}
	}
	for key, expiry := range state.ReservationExpires {
		if !time.Now().Before(expiry) {
			delete(state.Reservations, key)
			delete(state.ReservationExpires, key)
		}
	}
	return state, nil
}

func savePortManagerState(state portManagerState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return putAppState("port-manager", string(data))
}

func cleanupExpiredPortReservations() error {
	portManagerMu.Lock()
	defer portManagerMu.Unlock()
	value, ok, err := getAppState("port-manager")
	if err != nil || !ok {
		return err
	}
	var state portManagerState
	if err := json.Unmarshal([]byte(value), &state); err != nil {
		return err
	}
	changed := false
	for key, expiry := range state.ReservationExpires {
		if !time.Now().Before(expiry) {
			delete(state.ReservationExpires, key)
			delete(state.Reservations, key)
			changed = true
		}
	}
	if changed {
		return savePortManagerState(state)
	}
	return nil
}

func runPortReservationCleanup() {
	if err := cleanupExpiredPortReservations(); err != nil {
		log.Printf("port reservation cleanup failed: %v", err)
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		if err := cleanupExpiredPortReservations(); err != nil {
			log.Printf("port reservation cleanup failed: %v", err)
		}
	}
}

func reservedPortConflicts(requests []requestedPort, reservations map[string]string, project string) map[string]bool {
	conflicts := map[string]bool{}
	for key, owner := range reservations {
		protocol, rawPort, ok := strings.Cut(key, ":")
		port, err := strconv.Atoi(rawPort)
		if !ok || err != nil || owner == project {
			continue
		}
		for _, request := range requests {
			low, high, valid := parsePortRange(request.value)
			if valid && request.protocol == protocol && port >= low && port <= high {
				conflicts[request.value] = true
			}
		}
	}
	return conflicts
}

func scanProcPorts(path, protocol string, ports map[string]managedPort) error {
	return scanProcPortsFrom(path, protocol, "主机", ports)
}

func scanProcPortsFrom(path, protocol, source string, ports map[string]managedPort) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(data), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 4 || (protocol == "tcp" && fields[3] != "0A") {
			continue
		}
		if protocol == "udp" && !strings.HasSuffix(strings.ToUpper(fields[2]), ":0000") {
			continue
		}
		_, rawPort, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseUint(rawPort, 16, 16)
		if err != nil || port == 0 {
			continue
		}
		key := fmt.Sprintf("%s:%d", protocol, port)
		if _, exists := ports[key]; !exists {
			ports[key] = managedPort{Port: int(port), Protocol: protocol, Source: source}
		}
	}
	return nil
}

func systemPortListeners() ([]managedPort, bool, error) {
	root, source := "/host-proc-net", "主机"
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		root, source = "/proc/net", "容器网络空间"
	}
	ports := map[string]managedPort{}
	for _, entry := range []struct{ name, protocol string }{{"tcp", "tcp"}, {"tcp6", "tcp"}, {"udp", "udp"}, {"udp6", "udp"}} {
		path := filepath.Join(root, entry.name)
		if err := scanProcPortsFrom(path, entry.protocol, source, ports); err != nil && !os.IsNotExist(err) {
			return nil, source == "主机", err
		}
	}
	items := make([]managedPort, 0, len(ports))
	for _, port := range ports {
		items = append(items, port)
	}
	return items, source == "主机", nil
}

func addContainerPorts(item container, ports map[string]managedPort) {
	if item.State != "running" && item.State != "paused" && item.State != "restarting" {
		return
	}
	for _, binding := range strings.Split(item.Ports, ",") {
		left, right, ok := strings.Cut(strings.TrimSpace(binding), "->")
		if !ok {
			continue
		}
		colon := strings.LastIndex(left, ":")
		if colon < 0 {
			continue
		}
		low, high, ok := parsePortRange(left[colon+1:])
		if !ok {
			continue
		}
		protocol := "tcp"
		if strings.HasSuffix(right, "/udp") {
			protocol = "udp"
		}
		for port := low; port <= high; port++ {
			ports[fmt.Sprintf("%s:%d", protocol, port)] = managedPort{Port: port, Protocol: protocol, Source: "容器", Service: item.Name}
		}
	}
}

func listManagedPorts(state portManagerState) ([]managedPort, error) {
	ports := map[string]managedPort{}
	listeners, _, err := systemPortListeners()
	if err != nil {
		return nil, err
	}
	for _, port := range listeners {
		ports[fmt.Sprintf("%s:%d", port.Protocol, port.Port)] = port
	}
	containers, err := listContainers()
	if err != nil {
		return nil, err
	}
	for _, item := range containers {
		addContainerPorts(item, ports)
	}
	for key, owner := range state.Reservations {
		if expiry, ok := state.ReservationExpires[key]; ok && !time.Now().Before(expiry) {
			continue
		}
		if current, exists := ports[key]; exists {
			current.ReservedBy = owner
			if expiry, ok := state.ReservationExpires[key]; ok {
				current.ExpiresAt = &expiry
			}
			ports[key] = current
		} else {
			protocol, rawPort, ok := strings.Cut(key, ":")
			port, err := strconv.Atoi(rawPort)
			if ok && err == nil && port >= 1 && port <= 65535 {
				item := managedPort{Port: port, Protocol: protocol, Source: "预留", ReservedBy: owner}
				if expiry, ok := state.ReservationExpires[key]; ok {
					item.ExpiresAt = &expiry
				}
				ports[key] = item
			}
		}
	}
	items := make([]managedPort, 0, len(ports))
	for _, item := range ports {
		if item.Port < state.Start || item.Port > state.End {
			continue
		}
		item.Note = state.Notes[fmt.Sprintf("%s:%d", item.Protocol, item.Port)]
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b managedPort) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Protocol, b.Protocol)
	})
	return items, nil
}

type portReservationRequest struct {
	Port             int    `json:"port"`
	Protocol         string `json:"protocol"`
	Owner            string `json:"owner"`
	ExpiresInMinutes int    `json:"expiresInMinutes"`
}

func applyPortReservations(state *portManagerState, requests []portReservationRequest) error {
	if len(requests) == 0 || len(requests) > 500 {
		return fmt.Errorf("预约数量必须为 1 到 500")
	}
	seen := map[string]bool{}
	for _, req := range requests {
		if req.Port < 1 || req.Port > 65535 || req.Protocol != "tcp" && req.Protocol != "udp" || strings.TrimSpace(req.Owner) == "" || len(req.Owner) > 80 || req.ExpiresInMinutes < 0 || req.ExpiresInMinutes > 525600 {
			return fmt.Errorf("端口预约参数无效")
		}
		key := fmt.Sprintf("%s:%d", req.Protocol, req.Port)
		if _, exists := state.Reservations[key]; exists || seen[key] {
			return fmt.Errorf("端口 %s 已经预约", key)
		}
		seen[key] = true
	}
	check := *state
	check.Start, check.End = 1, 65535
	occupied, err := listManagedPorts(check)
	if err != nil {
		return fmt.Errorf("检查端口占用失败: %w", err)
	}
	busy := make(map[string]bool, len(occupied))
	for _, item := range occupied {
		if item.Source != "预留" {
			busy[fmt.Sprintf("%s:%d", item.Protocol, item.Port)] = true
		}
	}
	for _, req := range requests {
		key := fmt.Sprintf("%s:%d", req.Protocol, req.Port)
		if busy[key] {
			return fmt.Errorf("端口 %s 已被占用", key)
		}
	}
	for _, req := range requests {
		key := fmt.Sprintf("%s:%d", req.Protocol, req.Port)
		state.Reservations[key] = strings.TrimSpace(req.Owner)
		if req.ExpiresInMinutes == 0 {
			delete(state.ReservationExpires, key)
		} else {
			state.ReservationExpires[key] = time.Now().UTC().Add(time.Duration(req.ExpiresInMinutes) * time.Minute)
		}
	}
	return nil
}

func parseJSONLines[T any](output []byte) ([]T, error) {
	items := make([]T, 0)
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if line == "" {
			continue
		}
		var item T
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			return nil, fmt.Errorf("解析 Docker 资源清单失败: %w", err)
		}
		items = append(items, item)
	}
	return items, nil
}

func validResourceID(id string) bool {
	return id != "" && !strings.HasPrefix(id, "-") && !strings.ContainsAny(id, "/\\ \t\r\n")
}

func listContainers() ([]container, error) {
	out, err := docker("ps", "-a", "--format", `{"ID":"{{.ID}}","Names":"{{.Names}}","Image":"{{.Image}}","State":"{{.State}}","Status":"{{.Status}}","Ports":"{{.Ports}}","Project":"{{.Label "com.docker.compose.project"}}"}`)
	if err != nil {
		return nil, err
	}
	var items []container
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		var raw struct{ ID, Names, Image, State, Status, Ports, Health, Project string }
		if json.Unmarshal([]byte(line), &raw) == nil {
			if raw.Health == "" {
				switch {
				case strings.Contains(raw.Status, "(healthy)"):
					raw.Health = "healthy"
				case strings.Contains(raw.Status, "(unhealthy)"):
					raw.Health = "unhealthy"
				case strings.Contains(raw.Status, "(health: starting)"):
					raw.Health = "starting"
				}
			}
			items = append(items, container{ID: raw.ID, Name: raw.Names, Image: raw.Image, State: raw.State, Status: raw.Status, Ports: raw.Ports, Health: raw.Health, Project: raw.Project})
		}
	}
	return items, nil
}

func containerStats(ids ...string) (map[string]resourceStat, error) {
	args := append([]string{"stats", "--no-stream", "--format", "{{json .}}"}, ids...)
	out, err := docker(args...)
	if err != nil {
		return nil, err
	}
	stats := map[string]resourceStat{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		var raw struct{ Name, CPUPerc, MemUsage, MemPerc string }
		if json.Unmarshal([]byte(line), &raw) == nil {
			stats[raw.Name] = resourceStat{Name: raw.Name, CPU: raw.CPUPerc, Memory: raw.MemUsage, MemoryPercent: raw.MemPerc}
		}
	}
	return stats, nil
}

func imageUpdate(image string) (map[string]any, error) {
	image = strings.TrimSpace(image)
	if image == "" {
		return nil, fmt.Errorf("镜像名称为空")
	}
	local, err := inspectImage(image)
	if err != nil {
		return nil, err
	}
	remoteRaw, err := docker("manifest", "inspect", "--verbose", image)
	if err != nil {
		return nil, err
	}
	remoteDigest, updated, err := compareImageManifests(local, remoteRaw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"image": image, "local": local.RepoDigests, "remote": remoteDigest, "updateAvailable": updated}, nil
}

func compareImageManifests(local imageDetails, raw []byte) (string, bool, error) {
	type manifestEntry struct {
		Descriptor struct {
			Digest   string `json:"digest"`
			Platform struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"Descriptor"`
		SchemaV2Manifest struct {
			Config struct {
				Digest string `json:"digest"`
			} `json:"config"`
		}
	}
	var entries []manifestEntry
	if json.Unmarshal(raw, &entries) != nil {
		var entry manifestEntry
		if err := json.Unmarshal(raw, &entry); err != nil {
			return "", false, fmt.Errorf("无法读取 Registry digest")
		}
		entries = append(entries, entry)
	}
	remote := ""
	for _, entry := range entries {
		descriptor := entry.Descriptor
		platform := descriptor.Platform
		if descriptor.Digest == "" || (platform.OS != "" && platform.OS != local.OS) ||
			(platform.Architecture != "" && platform.Architecture != local.Architecture) {
			continue
		}
		if entry.SchemaV2Manifest.Config.Digest != "" && entry.SchemaV2Manifest.Config.Digest == local.ID {
			return descriptor.Digest, false, nil
		}
		for _, digest := range local.RepoDigests {
			if strings.HasSuffix(digest, "@"+descriptor.Digest) {
				return descriptor.Digest, false, nil
			}
		}
		if remote == "" {
			remote = descriptor.Digest
		}
	}
	if remote == "" {
		return "", false, fmt.Errorf("Registry 未返回适用于本地平台的镜像摘要")
	}
	if len(local.RepoDigests) == 0 {
		return "", false, fmt.Errorf("本地镜像缺少仓库摘要，无法判断是否有更新")
	}
	return remote, true, nil
}

func jsonResponse(w http.ResponseWriter, value any, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func configuredPassword() string { return strings.TrimSpace(os.Getenv("DOCKDOG_PASSWORD")) }

func dataDir() string {
	if dir := strings.TrimSpace(os.Getenv("DOCKDOG_DATA_DIR")); dir != "" {
		return dir
	}
	return ".dockdog"
}

func projectDir() string { return filepath.Join(dataDir(), "projects") }

func projectPath(name string) string { return filepath.Join(projectDir(), name+".yml") }

func projectBackupPath(name string) string { return filepath.Join(projectDir(), name+".bak") }

func jobsPath() string { return filepath.Join(dataDir(), "jobs.json") }

var projectNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func validProjectName(name string) bool { return projectNamePattern.MatchString(name) }

func saveProject(name, yaml string, config ...string) error {
	if !validProjectName(name) {
		return fmt.Errorf("项目名称无效")
	}
	environment, override := "", ""
	if len(config) > 0 {
		environment = config[0]
	}
	if len(config) > 1 {
		override = config[1]
	}
	if len(environment) > 1<<20 || len(override) > 1<<20 || strings.ContainsRune(environment, '\x00') || strings.ContainsRune(override, '\x00') {
		return fmt.Errorf("环境文件或覆盖配置无效")
	}
	projectMu.Lock()
	defer projectMu.Unlock()
	db, err := database()
	if err != nil {
		return err
	}
	now := time.Now().UTC().UnixNano()
	_, err = db.Exec(`INSERT INTO projects(name,yaml,environment,override_yaml,updated_at) VALUES(?,?,?,?,?) ON CONFLICT(name) DO UPDATE SET previous_yaml=projects.yaml,previous_environment=projects.environment,previous_override_yaml=projects.override_yaml,yaml=excluded.yaml,environment=excluded.environment,override_yaml=excluded.override_yaml,updated_at=excluded.updated_at`, name, yaml, environment, override, now)
	return err
}

func projectComposeConfig(name string) (string, string, error) {
	if !validProjectName(name) {
		return "", "", fmt.Errorf("项目名称无效")
	}
	db, err := database()
	if err != nil {
		return "", "", err
	}
	var environment, override string
	err = db.QueryRow(`SELECT environment,override_yaml FROM projects WHERE name=?`, name).Scan(&environment, &override)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	return environment, override, err
}

func projectYAML(name string) (string, error) {
	if !validProjectName(name) {
		return "", fmt.Errorf("项目名称无效")
	}
	db, err := database()
	if err != nil {
		return "", fmt.Errorf("项目不存在: %s", name)
	}
	var content string
	if err := db.QueryRow(`SELECT yaml FROM projects WHERE name=?`, name).Scan(&content); err != nil {
		return "", fmt.Errorf("项目不存在: %s", name)
	}
	return content, nil
}

func runComposeProject(name, yaml, action string) error {
	return runComposeProjectWithProgress(name, yaml, action, nil)
}

func runComposeProjectWithProgress(name, yaml, action string, progress func(string, string)) error {
	unlock := lockComposeProject(name)
	defer unlock()
	return runComposeProjectUnlocked(name, yaml, action, progress)
}

func runComposeProjectUnlocked(name, yaml, action string, progress func(string, string), config ...string) error {
	return runComposeProjectUnlockedContext(context.Background(), name, yaml, action, progress, config...)
}

func runComposeProjectUnlockedContext(ctx context.Context, name, yaml, action string, progress func(string, string), config ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	environment, override := "", ""
	if len(config) > 0 {
		environment = config[0]
		if len(config) > 1 {
			override = config[1]
		}
	} else {
		var err error
		environment, override, err = projectComposeConfig(name)
		if err != nil {
			return err
		}
	}
	if len(environment) > 1<<20 || len(override) > 1<<20 || strings.ContainsRune(environment, '\x00') || strings.ContainsRune(override, '\x00') {
		return fmt.Errorf("环境文件或覆盖配置无效")
	}
	dir, err := ensureComposeProjectDir(name)
	if err != nil {
		return err
	}
	if err := writeOptionalProjectFile(filepath.Join(dir, ".env"), environment); err != nil {
		return err
	}
	file := filepath.Join(dir, "compose.yml")
	overrideFile := filepath.Join(dir, "compose.override.yml")
	if err := writeOptionalProjectFile(overrideFile, override); err != nil {
		return err
	}
	validationFile, err := os.CreateTemp(dir, ".validate-*.yml")
	if err != nil {
		return err
	}
	validationPath := validationFile.Name()
	_ = validationFile.Close()
	defer os.Remove(validationPath)
	if err := writeFileAtomic(validationPath, []byte(yaml), 0600); err != nil {
		return err
	}
	var runDocker func(string, ...string) ([]byte, error)
	runDocker = func(step string, args ...string) ([]byte, error) {
		if progress != nil {
			return dockerWithProgressContext(ctx, step, progress, args...)
		}
		return dockerWithContext(ctx, 45*time.Second, args...)
	}
	composeArgs := []string{"compose", "-p", name, "--project-directory", dir, "-f", validationPath}
	if override != "" {
		composeArgs = append(composeArgs, "-f", overrideFile)
	}
	composeArgs = append(composeArgs, "config", "--format", "json")
	normalized, err := dockerWithContext(ctx, 45*time.Second, composeArgs...)
	if err != nil {
		if progress != nil {
			progress("Compose 配置校验失败", err.Error())
		}
		return fmt.Errorf("Compose 配置校验失败: %w", err)
	}
	if progress != nil {
		progress("Compose 配置校验完成", "")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := writeFileAtomic(file, []byte(yaml), 0600); err != nil {
		return err
	}
	if action == "update" {
		pullArgs := []string{"compose", "-p", name, "--project-directory", dir, "-f", file}
		if override != "" {
			pullArgs = append(pullArgs, "-f", overrideFile)
		}
		pullArgs = append(pullArgs, "pull")
		if output, err := runDocker("正在拉取镜像", pullArgs...); err != nil {
			if progress != nil {
				progress("拉取镜像失败", err.Error())
			}
			return err
		} else if progress != nil {
			progress("镜像拉取完成", string(output))
		}
	}
	command := action
	if action == "deploy" || action == "update" || action == "rollback" {
		command = "up"
	}
	args := []string{"compose", "-p", name, "--project-directory", dir, "-f", file}
	if override != "" {
		args = append(args, "-f", overrideFile)
	}
	args = append(args, command)
	if command == "up" {
		args = append(args, "-d")
	}
	_, err = runDocker("正在启动 Compose", args...)
	if progress != nil {
		step := "Compose 启动失败"
		if err == nil {
			step = "Compose 已启动"
		}
		progress(step, "")
	}
	if err != nil {
		return err
	}
	if command == "up" {
		if progress != nil {
			progress("等待服务就绪", "")
		}
		return verifyComposeProjectContext(ctx, name, file, normalized)
	}
	return nil
}

func writeOptionalProjectFile(file, content string) error {
	if content == "" {
		if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return writeFileAtomic(file, []byte(content), 0600)
}

func restoreComposeRuntime(name, candidate, previous string, existed bool, cause error, candidateConfig ...string) error {
	var err error
	if existed {
		err = runComposeProjectUnlocked(name, previous, "deploy", nil)
	} else {
		err = runComposeProjectUnlocked(name, candidate, "down", nil, candidateConfig...)
	}
	if err != nil {
		return fmt.Errorf("%w；恢复运行状态失败：%v", cause, err)
	}
	return cause
}

func writeFileAtomic(path string, content []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".dockdog-write-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

type composeServiceDefinition struct {
	Profiles  []string `json:"profiles"`
	DependsOn map[string]struct {
		Condition string `json:"condition"`
	} `json:"depends_on"`
}

type composeStatus struct {
	Service  string `json:"Service"`
	State    string `json:"State"`
	Health   string `json:"Health"`
	ExitCode int    `json:"ExitCode"`
}

func verifyComposeProject(name, file string, normalized []byte) error {
	return verifyComposeProjectContext(context.Background(), name, file, normalized)
}

func verifyComposeProjectContext(ctx context.Context, name, file string, normalized []byte) error {
	var config struct {
		Services map[string]composeServiceDefinition `json:"services"`
	}
	if err := json.Unmarshal(normalized, &config); err != nil {
		return fmt.Errorf("读取 Compose 服务定义失败: %w", err)
	}
	activeProfiles := map[string]bool{}
	for _, profile := range strings.Split(os.Getenv("COMPOSE_PROFILES"), ",") {
		if profile = strings.TrimSpace(profile); profile != "" {
			activeProfiles[profile] = true
		}
	}
	for name, service := range config.Services {
		if len(service.Profiles) == 0 {
			continue
		}
		enabled := false
		for _, profile := range service.Profiles {
			enabled = enabled || activeProfiles[profile]
		}
		if !enabled {
			delete(config.Services, name)
		}
	}
	if len(config.Services) == 0 {
		return fmt.Errorf("Compose 配置没有可启动的服务")
	}
	var lastPending string
	for attempt := 0; attempt < 16; attempt++ {
		output, err := dockerWithContext(ctx, 8*time.Second, "compose", "-p", name, "-f", file, "ps", "--all", "--format", "json")
		if err != nil {
			lastPending = err.Error()
		} else {
			statuses, err := parseComposeStatuses(output)
			if err != nil {
				return fmt.Errorf("读取 Compose 运行状态失败: %w", err)
			}
			ready, err := evaluateComposeReadiness(config.Services, statuses)
			if err != nil {
				return err
			}
			if ready {
				return nil
			}
		}
		if attempt < 15 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}
	return fmt.Errorf("Compose 服务未就绪: %s", lastPending)
}

func evaluateComposeReadiness(services map[string]composeServiceDefinition, statuses []composeStatus) (bool, error) {
	expectedCompletion := make(map[string]bool)
	for _, service := range services {
		for dependency, options := range service.DependsOn {
			if options.Condition == "service_completed_successfully" {
				expectedCompletion[dependency] = true
			}
		}
	}
	byService := make(map[string][]composeStatus, len(services))
	for _, status := range statuses {
		byService[status.Service] = append(byService[status.Service], status)
	}
	ready := len(statuses) > 0
	for serviceName := range services {
		instances := byService[serviceName]
		if len(instances) == 0 {
			ready = false
			continue
		}
		for _, status := range instances {
			state, health := strings.ToLower(status.State), strings.ToLower(status.Health)
			if health == "unhealthy" {
				return false, fmt.Errorf("服务 %s 健康检查失败", serviceName)
			}
			if state == "exited" {
				if expectedCompletion[serviceName] && status.ExitCode == 0 {
					continue
				}
				return false, fmt.Errorf("服务 %s 已退出，退出码 %d", serviceName, status.ExitCode)
			}
			if state != "running" || health == "starting" {
				ready = false
			}
		}
	}
	return ready, nil
}

func parseComposeStatuses(output []byte) ([]composeStatus, error) {
	trimmed := strings.TrimSpace(string(output))
	if trimmed == "" {
		return nil, nil
	}
	if strings.HasPrefix(trimmed, "[") {
		var statuses []composeStatus
		if err := json.Unmarshal([]byte(trimmed), &statuses); err != nil {
			return nil, err
		}
		return statuses, nil
	}
	return parseJSONLines[composeStatus](output)
}

func lockComposeProject(name string) func() {
	value, _ := composeProjectLocks.LoadOrStore(name, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

func ensureComposeProjectDir(name string) (string, error) {
	if !validProjectName(name) {
		return "", fmt.Errorf("项目名称无效")
	}
	root := projectDir()
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(root, 0700); err != nil {
		return "", err
	}
	dir := filepath.Join(root, name)
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		if err := os.Mkdir(dir, 0700); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("项目工作目录不是安全目录")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return "", err
	}
	return dir, nil
}

func normalizeComposeYAML(name, content string, config ...string) ([]byte, error) {
	if !validProjectName(name) {
		return nil, fmt.Errorf("项目名称无效")
	}
	if strings.TrimSpace(content) == "" || len(content) > 1<<20 {
		return nil, fmt.Errorf("Compose 配置为空或超过 1 MiB")
	}
	if len(config) > 0 && (len(config[0]) > 1<<20 || strings.ContainsRune(config[0], '\x00')) || len(config) > 1 && (len(config[1]) > 1<<20 || strings.ContainsRune(config[1], '\x00')) {
		return nil, fmt.Errorf("环境文件或覆盖配置无效")
	}
	dir, err := ensureComposeProjectDir(name)
	if err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dir, ".preflight-*.yml")
	if err != nil {
		return nil, err
	}
	file := tmp.Name()
	defer os.Remove(file)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	args := []string{"compose", "-p", name, "--project-directory", dir}
	if len(config) > 0 {
		envFile, err := os.CreateTemp(dir, ".preflight-env-*")
		if err != nil {
			return nil, err
		}
		envPath := envFile.Name()
		defer os.Remove(envPath)
		if err := envFile.Chmod(0600); err != nil {
			_ = envFile.Close()
			return nil, err
		}
		if _, err := envFile.WriteString(config[0]); err != nil {
			_ = envFile.Close()
			return nil, err
		}
		if err := envFile.Close(); err != nil {
			return nil, err
		}
		args = append(args, "--env-file", envPath)
	}
	args = append(args, "-f", file)
	if len(config) > 1 && config[1] != "" {
		overrideFile, err := os.CreateTemp(dir, ".preflight-override-*.yml")
		if err != nil {
			return nil, err
		}
		overridePath := overrideFile.Name()
		defer os.Remove(overridePath)
		if err := overrideFile.Chmod(0600); err != nil {
			_ = overrideFile.Close()
			return nil, err
		}
		if _, err := overrideFile.WriteString(config[1]); err != nil {
			_ = overrideFile.Close()
			return nil, err
		}
		if err := overrideFile.Close(); err != nil {
			return nil, err
		}
		args = append(args, "-f", overridePath)
	}
	args = append(args, "config", "--format", "json")
	normalized, err := runDocker(context.Background(), 45*time.Second, true, args...)
	if err != nil {
		return nil, fmt.Errorf("Compose 配置校验失败: %w", err)
	}
	if !json.Valid(normalized) {
		return nil, fmt.Errorf("Compose 配置校验失败: Docker 未返回有效的 JSON")
	}
	return normalized, nil
}

func buildComposePreflight(name, content string, config ...string) (composePreflight, error) {
	normalized, err := normalizeComposeYAML(name, content, config...)
	if err != nil {
		return composePreflight{}, err
	}
	projectExists, err := managedProjectExists(name)
	if err != nil {
		return composePreflight{}, fmt.Errorf("读取项目状态失败: %w", err)
	}
	conflicts, err := normalizedPortConflicts(name, normalized)
	if err != nil {
		return composePreflight{}, fmt.Errorf("检查主机端口失败: %w", err)
	}
	bindMounts, err := normalizedBindMounts(normalized)
	if err != nil {
		return composePreflight{}, fmt.Errorf("读取挂载配置失败: %w", err)
	}
	safetyIssues, err := normalizedSafetyIssues(normalized)
	if err != nil {
		return composePreflight{}, fmt.Errorf("检查配置安全项失败: %w", err)
	}
	return composePreflight{
		Valid:                len(conflicts) == 0,
		ProjectExists:        projectExists,
		RequiresConfirmation: projectExists || len(bindMounts) > 0,
		BindMounts:           bindMounts,
		PortConflicts:        conflicts,
		SafetyIssues:         safetyIssues,
	}, nil
}

// normalizedSafetyIssues reports Compose settings that hand a container control
// over the host: privileged mode, host namespaces, dangerous capabilities,
// disabled security profiles, host devices, or a mounted container runtime
// socket. The YAML is normalized by `docker compose config` first, so merged
// overrides, anchors, and short syntax are already expanded.
func normalizedSafetyIssues(composeJSON []byte) ([]string, error) {
	var config struct {
		Services map[string]struct {
			Privileged  bool              `json:"privileged"`
			NetworkMode string            `json:"network_mode"`
			PID         string            `json:"pid"`
			IPC         string            `json:"ipc"`
			UTS         string            `json:"uts"`
			UserNSMode  string            `json:"userns_mode"`
			Cgroup      string            `json:"cgroup"`
			CapAdd      []string          `json:"cap_add"`
			SecurityOpt []string          `json:"security_opt"`
			Devices     []json.RawMessage `json:"devices"`
			Volumes     []struct {
				Type   string `json:"type"`
				Source string `json:"source"`
			} `json:"volumes"`
		} `json:"services"`
	}
	if err := json.Unmarshal(composeJSON, &config); err != nil {
		return nil, err
	}
	dangerousCapabilities := map[string]bool{
		"ALL": true, "SYS_ADMIN": true, "SYS_MODULE": true, "SYS_PTRACE": true, "SYS_RAWIO": true, "DAC_READ_SEARCH": true,
	}
	runtimeSockets := map[string]bool{"docker.sock": true, "podman.sock": true, "containerd.sock": true}
	services := make([]string, 0, len(config.Services))
	for name := range config.Services {
		services = append(services, name)
	}
	slices.Sort(services)
	issues := map[string]bool{}
	for _, name := range services {
		service := config.Services[name]
		if service.Privileged {
			issues[name+": 启用了 privileged 特权模式"] = true
		}
		for _, mode := range []struct{ key, value string }{
			{"network_mode", service.NetworkMode}, {"pid", service.PID}, {"ipc", service.IPC},
			{"uts", service.UTS}, {"userns_mode", service.UserNSMode}, {"cgroup", service.Cgroup},
		} {
			if strings.EqualFold(strings.TrimSpace(mode.value), "host") {
				issues[fmt.Sprintf("%s: %s 使用 host 命名空间", name, mode.key)] = true
			}
		}
		for _, capability := range service.CapAdd {
			normalized := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(capability)), "CAP_")
			if dangerousCapabilities[normalized] {
				issues[fmt.Sprintf("%s: cap_add 添加了危险权限 %s", name, normalized)] = true
			}
		}
		for _, option := range service.SecurityOpt {
			lowered := strings.ToLower(strings.TrimSpace(option))
			if strings.Contains(lowered, "unconfined") || strings.Contains(lowered, "label:disable") || strings.Contains(lowered, "label=disable") {
				issues[fmt.Sprintf("%s: security_opt 关闭了安全隔离 (%s)", name, strings.TrimSpace(option))] = true
			}
		}
		if len(service.Devices) > 0 {
			issues[name+": 映射了宿主机设备 (devices)"] = true
		}
		for _, volume := range service.Volumes {
			if volume.Type == "volume" {
				continue
			}
			source := strings.TrimSpace(volume.Source)
			if source == "" {
				continue
			}
			cleaned := filepath.Clean(source)
			if runtimeSockets[filepath.Base(cleaned)] {
				issues[fmt.Sprintf("%s: 挂载了容器运行时套接字 %s", name, cleaned)] = true
			}
		}
	}
	result := make([]string, 0, len(issues))
	for issue := range issues {
		result = append(result, issue)
	}
	slices.Sort(result)
	return result, nil
}

func normalizedBindMounts(composeJSON []byte) ([]string, error) {
	var config struct {
		Services map[string]struct {
			Volumes []struct {
				Type   string `json:"type"`
				Source string `json:"source"`
			} `json:"volumes"`
		} `json:"services"`
	}
	if err := json.Unmarshal(composeJSON, &config); err != nil {
		return nil, err
	}
	paths := make(map[string]bool)
	for _, service := range config.Services {
		for _, volume := range service.Volumes {
			if volume.Type == "bind" && filepath.IsAbs(volume.Source) {
				paths[filepath.Clean(volume.Source)] = true
			}
		}
	}
	result := make([]string, 0, len(paths))
	for path := range paths {
		result = append(result, path)
	}
	slices.Sort(result)
	return result, nil
}

func normalizedPortConflicts(projectName string, composeJSON []byte) ([]string, error) {
	var config struct {
		Services map[string]struct {
			Ports []struct {
				Published any    `json:"published"`
				Protocol  string `json:"protocol"`
			} `json:"ports"`
		} `json:"services"`
	}
	if err := json.Unmarshal(composeJSON, &config); err != nil {
		return nil, err
	}
	requested := make([]requestedPort, 0)
	for _, service := range config.Services {
		for _, port := range service.Ports {
			if port.Published == nil {
				continue
			}
			protocol := strings.ToLower(port.Protocol)
			if protocol == "" {
				protocol = "tcp"
			}
			requested = append(requested, requestedPort{fmt.Sprint(port.Published), protocol})
		}
	}
	if len(requested) == 0 {
		return nil, nil
	}
	state, err := loadPortManagerState()
	if err != nil {
		return nil, err
	}
	reservedConflicts := reservedPortConflicts(requested, state.Reservations, projectName)
	projectIDs, err := docker("ps", "--filter", "label=com.docker.compose.project="+projectName, "--format", "{{.ID}}")
	if err != nil {
		return nil, err
	}
	ownContainers := make(map[string]bool)
	for _, id := range strings.Fields(string(projectIDs)) {
		ownContainers[id] = true
	}
	items, err := listContainers()
	if err != nil {
		return nil, err
	}
	listeners, hostScan, err := systemPortListeners()
	if err != nil {
		return nil, fmt.Errorf("读取主机监听端口失败: %w", err)
	}
	conflicts := make([]string, 0)
	seen := make(map[string]bool)
	for _, request := range requested {
		requestedPort := request.value
		if reservedConflicts[requestedPort] && !seen[requestedPort] {
			conflicts = append(conflicts, requestedPort)
			seen[requestedPort] = true
		}
		if hostScan && hostListenerConflicts(request, listeners, items, ownContainers) && !seen[requestedPort] {
			conflicts = append(conflicts, requestedPort)
			seen[requestedPort] = true
		}
		for _, item := range items {
			active := item.State == "running" || item.State == "paused" || item.State == "restarting"
			if active && !ownContainers[item.ID] && portBindingProtocolOverlaps(requestedPort, request.protocol, item.Ports) {
				if !seen[requestedPort] {
					conflicts = append(conflicts, requestedPort)
					seen[requestedPort] = true
				}
				break
			}
		}
	}
	return conflicts, nil
}

func hostListenerConflicts(request requestedPort, listeners []managedPort, containers []container, ownContainers map[string]bool) bool {
	low, high, valid := parsePortRange(request.value)
	if !valid {
		return false
	}
	for _, listener := range listeners {
		if listener.Source != "主机" || listener.Protocol != request.protocol || listener.Port < low || listener.Port > high {
			continue
		}
		owned := false
		for _, item := range containers {
			if ownContainers[item.ID] && portBindingProtocolOverlaps(fmt.Sprint(listener.Port), request.protocol, item.Ports) {
				owned = true
				break
			}
		}
		if !owned {
			return true
		}
	}
	return false
}

func portBindingOverlaps(requested string, bindings string) bool {
	return portBindingProtocolOverlaps(requested, "", bindings)
}

func portBindingProtocolOverlaps(requested, protocol string, bindings string) bool {
	requestedLow, requestedHigh, ok := parsePortRange(requested)
	if !ok {
		return false
	}
	for _, binding := range strings.Split(bindings, ",") {
		left, right, found := strings.Cut(strings.TrimSpace(binding), "->")
		if !found {
			continue
		}
		if protocol != "" && !strings.HasSuffix(strings.ToLower(right), "/"+protocol) {
			continue
		}
		if colon := strings.LastIndex(left, ":"); colon >= 0 {
			left = left[colon+1:]
		}
		boundLow, boundHigh, ok := parsePortRange(left)
		if ok && requestedLow <= boundHigh && boundLow <= requestedHigh {
			return true
		}
	}
	return false
}

func parsePortRange(value string) (int, int, bool) {
	parts := strings.Split(value, "-")
	if len(parts) > 2 {
		return 0, 0, false
	}
	low, err := strconv.Atoi(parts[0])
	if err != nil || low < 1 || low > 65535 {
		return 0, 0, false
	}
	high := low
	if len(parts) == 2 {
		high, err = strconv.Atoi(parts[1])
		if err != nil || high < low || high > 65535 {
			return 0, 0, false
		}
	}
	return low, high, true
}

func managedProjectExists(name string) (bool, error) {
	db, err := database()
	if err != nil {
		return false, err
	}
	var exists bool
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM projects WHERE name=?)`, name).Scan(&exists)
	return exists, err
}

func rollbackProject(name string) error {
	if !validProjectName(name) {
		return fmt.Errorf("项目名称无效")
	}
	projectMu.Lock()
	defer projectMu.Unlock()
	db, err := database()
	if err != nil {
		return err
	}
	result, err := db.Exec(`UPDATE projects SET yaml=previous_yaml,previous_yaml=yaml,environment=previous_environment,previous_environment=environment,override_yaml=previous_override_yaml,previous_override_yaml=override_yaml,updated_at=? WHERE name=? AND previous_yaml IS NOT NULL`, time.Now().UTC().UnixNano(), name)
	if err != nil {
		return err
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return fmt.Errorf("项目没有可用的回滚版本")
	}
	return nil
}

func listProjects() ([]project, error) {
	db, err := database()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT name,yaml,updated_at,imported_only FROM projects ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := make([]project, 0)
	for rows.Next() {
		var item project
		var updatedAt int64
		if err := rows.Scan(&item.Name, &item.YAML, &updatedAt, &item.ImportedOnly); err != nil {
			return nil, err
		}
		item.UpdatedAt = time.Unix(0, updatedAt).UTC()
		item.YAML = redactYAML(item.YAML)
		updaterMu.Lock()
		item.AutoUpdate = !item.ImportedOnly && !slices.Contains(updater.Settings.ExcludedProjects, item.Name)
		updaterMu.Unlock()
		projects = append(projects, item)
	}
	return projects, rows.Err()
}

func redactYAML(yaml string) string {
	lines := strings.Split(yaml, "\n")
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.Contains(trimmed, ":") || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(strings.SplitN(trimmed, ":", 2)[0]))
		if strings.Contains(key, "PASSWORD") || strings.Contains(key, "SECRET") || strings.Contains(key, "TOKEN") || strings.Contains(key, "API_KEY") {
			prefix := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			lines[index] = prefix + strings.SplitN(trimmed, ":", 2)[0] + ": \"[已隐藏]\""
		}
	}
	return strings.Join(lines, "\n")
}

func storageInfo() map[string]any {
	path := strings.TrimSpace(os.Getenv("DOCKDOG_STORAGE_PATH"))
	if path == "" {
		path = dataDir()
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return map[string]any{"path": path, "error": err.Error()}
	}
	writable := false
	if file, err := os.OpenFile(filepath.Join(path, ".dockdog-write-test"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600); err == nil {
		writable = true
		_ = file.Close()
		_ = os.Remove(filepath.Join(path, ".dockdog-write-test"))
	}
	blockSize := uint64(stat.Bsize)
	total := stat.Blocks * blockSize
	free := stat.Bavail * blockSize
	used := total - free
	percent := 0.0
	if total > 0 {
		percent = float64(used) / float64(total) * 100
	}
	return map[string]any{"path": path, "total": total, "free": free, "used": used, "usedPercent": percent, "writable": writable}
}

func authenticated(r *http.Request) bool {
	if !authenticationEnabled() {
		return true
	}
	cookie, err := r.Cookie("dockdog_session")
	if err != nil || cookie.Value == "" {
		return false
	}
	sessionMu.RLock()
	session, ok := sessions[cookie.Value]
	sessionMu.RUnlock()
	if !ok || time.Now().After(session.ExpiresAt) {
		sessionMu.Lock()
		delete(sessions, cookie.Value)
		sessionMu.Unlock()
		return false
	}
	return true
}

func newSession() string {
	bytes := make([]byte, 24)
	if _, err := rand.Read(bytes); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(bytes)
}

func createSession(request ...*http.Request) string {
	token := newSession()
	session := adminSession{ID: newSession(), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(sessionTTL).UTC()}
	if len(request) > 0 && request[0] != nil {
		session.RemoteAddr = request[0].RemoteAddr
		session.UserAgent = request[0].UserAgent()
	}
	sessionMu.Lock()
	sessions[token] = session
	sessionMu.Unlock()
	return token
}

func revokeSession(token string) {
	sessionMu.Lock()
	delete(sessions, token)
	sessionMu.Unlock()
}

func newJob(kind, projectName string) (*job, error) {
	jobID := newSession()
	now := time.Now().UTC()
	item := &job{ID: jobID, Kind: kind, Project: projectName, Status: "queued", Step: "等待执行", CreatedAt: now, UpdatedAt: now}
	db, err := database()
	if err != nil {
		return nil, err
	}
	if err := insertJob(db, item); err != nil {
		return nil, err
	}
	_, _ = db.Exec(`DELETE FROM jobs WHERE id IN (SELECT id FROM jobs WHERE status IN ('succeeded','failed') ORDER BY updated_at DESC LIMIT -1 OFFSET 100)`)
	return item, nil
}

func updateJob(id, status, step string, runErr error) error {
	db, err := database()
	if err != nil {
		return err
	}
	var previousStatus, kind, projectName string
	if err := db.QueryRow(`SELECT status,kind,project FROM jobs WHERE id=?`, id).Scan(&previousStatus, &kind, &projectName); err != nil {
		return err
	}
	message := ""
	if runErr != nil {
		message = runErr.Error()
	}
	result, err := db.Exec(`UPDATE jobs SET status=?,step=?,error=?,updated_at=? WHERE id=?`, status, step, message, time.Now().UTC().UnixNano(), id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return fmt.Errorf("任务不存在: %s", id)
	}
	if err == nil && (status == "succeeded" || status == "failed") && previousStatus != "succeeded" && previousStatus != "failed" {
		event := "success"
		if status == "failed" {
			event = "failure"
		}
		detail := strings.TrimSpace(strings.Join([]string{projectName, step}, " "))
		recordAudit(nil, "job."+status, strings.TrimSpace(kind+" "+detail))
		notifyEvent(event, strings.TrimSpace(kind+" "+detail))
	}
	return err
}

func appendJobLog(id, step, output string) error {
	db, err := database()
	if err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE jobs SET step=?,logs=substr(logs || ?,-65536),updated_at=? WHERE id=?`, step, strings.TrimSpace(output)+"\n", time.Now().UTC().UnixNano(), id)
	return err
}

func getJob(id string) (*job, bool) {
	db, err := database()
	if err != nil {
		return nil, false
	}
	item := &job{}
	var createdAt, updatedAt int64
	err = db.QueryRow(`SELECT id,kind,project,status,step,logs,error,created_at,updated_at FROM jobs WHERE id=?`, id).Scan(&item.ID, &item.Kind, &item.Project, &item.Status, &item.Step, &item.Logs, &item.Error, &createdAt, &updatedAt)
	if err != nil {
		return nil, false
	}
	item.CreatedAt, item.UpdatedAt = time.Unix(0, createdAt).UTC(), time.Unix(0, updatedAt).UTC()
	return item, true
}

func loadJobs() error {
	db, err := database()
	if err != nil {
		return err
	}
	_, err = db.Exec(`UPDATE jobs SET status='failed',step='服务重启，中断任务未恢复',error='Dockdog 服务重启，任务未继续执行',updated_at=? WHERE status IN ('queued','running')`, time.Now().UTC().UnixNano())
	return err
}

func systemInfo() map[string]any {
	info := map[string]any{"authRequired": authenticationEnabled(), "docker": false}
	out, err := docker("version", "--format", "{{.Server.Version}}")
	if err != nil {
		info["error"] = err.Error()
		return info
	}
	info["docker"] = true
	info["version"] = strings.TrimSpace(string(out))
	return info
}

func api(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api")
	if handleAgentAPI(w, r, path) {
		return
	}
	if handleLegacyAgentAPI(w, r, path) {
		return
	}
	if path == "/ai/settings" {
		aiSettingsHandler(w, r)
		return
	}
	if path == "/session" && r.Method == http.MethodGet {
		jsonResponse(w, map[string]any{"authenticated": authenticated(r), "required": authenticationEnabled()}, 200)
		return
	}
	if path == "/login" && r.Method == http.MethodPost {
		var req struct {
			Password string `json:"password"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || !authenticationEnabled() || !verifyAdminPassword(req.Password) {
			recordAudit(r, "auth.login_failed", "密码验证失败")
			jsonResponse(w, map[string]string{"error": "密码不正确"}, http.StatusUnauthorized)
			return
		}
		token := createSession(r)
		recordAudit(r, "auth.login", "管理员登录")
		http.SetCookie(w, &http.Cookie{Name: "dockdog_session", Value: token, HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: int(sessionTTL / time.Second)})
		jsonResponse(w, map[string]bool{"authenticated": true}, 200)
		return
	}
	if path == "/logout" && r.Method == http.MethodPost {
		if cookie, err := r.Cookie("dockdog_session"); err == nil {
			revokeSession(cookie.Value)
		}
		recordAudit(r, "auth.logout", "管理员退出登录")
		http.SetCookie(w, &http.Cookie{Name: "dockdog_session", Value: "", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: -1})
		jsonResponse(w, map[string]bool{"authenticated": false}, 200)
		return
	}
	if path == "/system" && r.Method == http.MethodGet {
		if !authenticated(r) {
			jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
			return
		}
		jsonResponse(w, systemInfo(), 200)
		return
	}
	if strings.HasPrefix(path, "/jobs/") && strings.HasSuffix(path, "/cancel") && r.Method == http.MethodPost {
		if !authenticated(r) {
			jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/jobs/"), "/cancel")
		item, ok := getJob(id)
		if !ok || item.Kind != "compose-deploy" {
			jsonResponse(w, map[string]string{"error": "部署任务不存在"}, http.StatusNotFound)
			return
		}
		if item.Status == "succeeded" || item.Status == "failed" {
			jsonResponse(w, map[string]string{"error": "任务已结束"}, http.StatusConflict)
			return
		}
		value, ok := deployCancels.Load(id)
		if !ok {
			jsonResponse(w, map[string]string{"error": "任务正在结束"}, http.StatusConflict)
			return
		}
		value.(context.CancelFunc)()
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusAccepted)
		return
	}
	if strings.HasPrefix(path, "/jobs/") && !strings.HasSuffix(path, "/events") && r.Method == http.MethodGet {
		if !authenticated(r) {
			jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
			return
		}
		id := strings.TrimPrefix(path, "/jobs/")
		if item, ok := getJob(id); ok {
			if r.URL.Query().Get("access") == "1" && item.Kind == "compose-deploy" && item.Status == "succeeded" {
				jsonResponse(w, struct {
					*job
					AccessURLs []string `json:"accessUrls"`
				}{item, projectAccessURLs(item.Project, r.Context())}, http.StatusOK)
				return
			}
			jsonResponse(w, item, http.StatusOK)
		} else {
			jsonResponse(w, map[string]string{"error": "任务不存在或已过期"}, http.StatusNotFound)
		}
		return
	}
	if strings.HasPrefix(path, "/jobs/") && strings.HasSuffix(path, "/events") && r.Method == http.MethodGet {
		if !authenticated(r) {
			jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
			return
		}
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/jobs/"), "/events")
		if _, ok := getJob(id); !ok {
			jsonResponse(w, map[string]string{"error": "任务不存在或已过期"}, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		flusher, ok := w.(http.Flusher)
		if !ok {
			jsonResponse(w, map[string]string{"error": "当前服务器不支持事件流"}, http.StatusInternalServerError)
			return
		}
		for {
			item, exists := getJob(id)
			if !exists {
				return
			}
			payload, _ := json.Marshal(item)
			_, _ = fmt.Fprintf(w, "event: job\ndata: %s\n\n", payload)
			flusher.Flush()
			if item.Status == "succeeded" || item.Status == "failed" {
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	if !authenticated(r) {
		jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
		return
	}
	if handleAdminAPI(w, r, path) {
		return
	}
	if path == "/templates/local" && r.Method == http.MethodGet {
		data, err := os.ReadFile(filepath.Join(dataDir(), "appstore.json"))
		if os.IsNotExist(err) {
			jsonResponse(w, []any{}, http.StatusOK)
			return
		}
		if err != nil || !json.Valid(data) {
			jsonResponse(w, map[string]string{"error": "本地应用目录无效"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, json.RawMessage(data), http.StatusOK)
		return
	}
	if path == "/launcher/publications" && r.Method == http.MethodGet {
		w.Header().Set("Cache-Control", "no-store")
		apps, err := publishedApps()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取已发布应用失败"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, map[string]any{"apps": apps}, http.StatusOK)
		return
	}
	if path == "/launcher/publications" && r.Method == http.MethodPost {
		var fields map[string]any
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&fields) != nil {
			jsonResponse(w, map[string]string{"error": "应用设置无效"}, http.StatusBadRequest)
			return
		}
		app, err := launcherAppFromArgs(fields)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		app, err = publishLauncherApp(app)
		if err != nil {
			jsonResponse(w, map[string]string{"error": "保存已发布应用失败"}, http.StatusInternalServerError)
			return
		}
		recordAudit(r, "launcher.published", app.Name)
		jsonResponse(w, app, http.StatusCreated)
		return
	}
	if id, ok := strings.CutPrefix(path, "/launcher/publications/"); ok && (r.Method == http.MethodPatch || r.Method == http.MethodDelete) {
		var changes map[string]any
		if r.Method == http.MethodPatch {
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&changes) != nil || len(changes) == 0 {
				jsonResponse(w, map[string]string{"error": "应用设置无效"}, http.StatusBadRequest)
				return
			}
		}
		result, err := changePublishedApp(id, changes, false)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		jsonResponse(w, result, http.StatusOK)
		return
	}
	if path == "/ports" && r.Method == http.MethodGet {
		state, err := loadPortManagerState()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取端口设置失败"}, http.StatusInternalServerError)
			return
		}
		items, err := listManagedPorts(state)
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取端口占用失败: " + err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, map[string]any{"ports": items, "start": state.Start, "end": state.End}, http.StatusOK)
		return
	}
	if path == "/ports/range" && r.Method == http.MethodPut {
		portManagerMu.Lock()
		defer portManagerMu.Unlock()
		var req struct {
			Start int `json:"start"`
			End   int `json:"end"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || req.Start < 1 || req.End < req.Start || req.End > 65535 {
			jsonResponse(w, map[string]string{"error": "端口范围必须是 1 到 65535 之间的有效区间"}, http.StatusBadRequest)
			return
		}
		state, err := loadPortManagerState()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取端口设置失败"}, http.StatusInternalServerError)
			return
		}
		state.Start, state.End = req.Start, req.End
		if err := savePortManagerState(state); err != nil {
			jsonResponse(w, map[string]string{"error": "保存端口范围失败"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, state, http.StatusOK)
		return
	}
	if path == "/ports/note" && r.Method == http.MethodPut {
		portManagerMu.Lock()
		defer portManagerMu.Unlock()
		var req struct {
			Port     int    `json:"port"`
			Protocol string `json:"protocol"`
			Note     string `json:"note"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || req.Port < 1 || req.Port > 65535 || (req.Protocol != "tcp" && req.Protocol != "udp") || len(req.Note) > 200 {
			jsonResponse(w, map[string]string{"error": "端口备注参数无效"}, http.StatusBadRequest)
			return
		}
		state, err := loadPortManagerState()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取端口设置失败"}, http.StatusInternalServerError)
			return
		}
		key := fmt.Sprintf("%s:%d", req.Protocol, req.Port)
		if strings.TrimSpace(req.Note) == "" {
			delete(state.Notes, key)
		} else {
			state.Notes[key] = strings.TrimSpace(req.Note)
		}
		if err := savePortManagerState(state); err != nil {
			jsonResponse(w, map[string]string{"error": "保存端口备注失败"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return
	}
	if path == "/ports/reservations" && (r.Method == http.MethodPost || r.Method == http.MethodDelete) {
		portManagerMu.Lock()
		defer portManagerMu.Unlock()
		var req portReservationRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || req.Port < 1 || req.Port > 65535 || (req.Protocol != "tcp" && req.Protocol != "udp") || (r.Method == http.MethodPost && strings.TrimSpace(req.Owner) == "") || len(req.Owner) > 80 || req.ExpiresInMinutes < 0 || req.ExpiresInMinutes > 525600 {
			jsonResponse(w, map[string]string{"error": "端口预约参数无效"}, http.StatusBadRequest)
			return
		}
		state, err := loadPortManagerState()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取端口设置失败"}, http.StatusInternalServerError)
			return
		}
		key := fmt.Sprintf("%s:%d", req.Protocol, req.Port)
		if r.Method == http.MethodPost {
			if err := applyPortReservations(&state, []portReservationRequest{req}); err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusConflict)
				return
			}
		} else {
			delete(state.Reservations, key)
			delete(state.ReservationExpires, key)
		}
		if err := savePortManagerState(state); err != nil {
			jsonResponse(w, map[string]string{"error": "保存端口预约失败"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return
	}
	if path == "/ports/reservations/import" && r.Method == http.MethodPost {
		portManagerMu.Lock()
		defer portManagerMu.Unlock()
		var req struct {
			Reservations []portReservationRequest `json:"reservations"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&req) != nil || len(req.Reservations) == 0 || len(req.Reservations) > 500 {
			jsonResponse(w, map[string]string{"error": "预约清单无效，最多导入 500 条"}, http.StatusBadRequest)
			return
		}
		state, err := loadPortManagerState()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取端口设置失败"}, http.StatusInternalServerError)
			return
		}
		if err := applyPortReservations(&state, req.Reservations); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusConflict)
			return
		}
		if err := savePortManagerState(state); err != nil {
			jsonResponse(w, map[string]string{"error": "保存端口预约失败"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, map[string]int{"imported": len(req.Reservations)}, http.StatusCreated)
		return
	}
	if path == "/compose/preflight" && r.Method == http.MethodPost {
		var req composeRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20+4096)).Decode(&req); err != nil {
			jsonResponse(w, map[string]string{"error": "Compose 请求无效"}, http.StatusBadRequest)
			return
		}
		result, err := buildComposePreflight(req.Name, req.YAML, req.Environment, req.Override)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		jsonResponse(w, result, http.StatusOK)
		return
	}
	if path == "/updater" && r.Method == http.MethodGet {
		jsonResponse(w, updaterSnapshot(), http.StatusOK)
		return
	}
	if path == "/automation" && r.Method == http.MethodGet {
		jsonResponse(w, map[string]any{"tasks": automationSnapshot().Tasks}, http.StatusOK)
		return
	}
	if path == "/containers" && r.Method == http.MethodGet {
		items, err := listContainers()
		if err != nil {
			jsonResponse(w, map[string]any{"error": err.Error(), "containers": []container{}}, http.StatusOK)
			return
		}
		jsonResponse(w, map[string]any{"containers": items}, http.StatusOK)
		return
	}
	if strings.HasPrefix(path, "/containers/") && r.Method == http.MethodGet {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) == 3 && parts[2] == "details" {
			item, err := inspectContainer(parts[1])
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
				return
			}
			jsonResponse(w, item, http.StatusOK)
			return
		}
	}
	if path == "/automation/tasks" && r.Method == http.MethodPost {
		var task scheduledTask
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&task) != nil {
			jsonResponse(w, map[string]string{"error": "任务设置无效"}, http.StatusBadRequest)
			return
		}
		saved, err := saveScheduledTask(task)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		jsonResponse(w, saved, http.StatusOK)
		return
	}
	if strings.HasPrefix(path, "/automation/tasks/") {
		id := strings.TrimPrefix(path, "/automation/tasks/")
		if r.Method == http.MethodPut {
			var task scheduledTask
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&task) != nil || task.ID != id {
				jsonResponse(w, map[string]string{"error": "任务设置无效"}, http.StatusBadRequest)
				return
			}
			saved, err := saveScheduledTask(task)
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
				return
			}
			jsonResponse(w, saved, http.StatusOK)
			return
		}
		if r.Method == http.MethodDelete {
			if err := deleteScheduledTask(id); err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusNotFound)
				return
			}
			jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(id, "/run") {
			id = strings.TrimSuffix(id, "/run")
			item := startScheduledTask(id)
			if item == nil {
				jsonResponse(w, map[string]string{"error": "任务不存在或正在运行"}, http.StatusConflict)
				return
			}
			jsonResponse(w, item, http.StatusAccepted)
			return
		}
	}
	if path == "/updater/settings" && r.Method == http.MethodPut {
		var settings updaterSettings
		if json.NewDecoder(r.Body).Decode(&settings) != nil {
			jsonResponse(w, map[string]string{"error": "更新设置无效"}, http.StatusBadRequest)
			return
		}
		if err := updateSettings(settings); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		jsonResponse(w, updaterSnapshot(), http.StatusOK)
		return
	}
	if (path == "/updater/check" || path == "/updater/run") && r.Method == http.MethodPost {
		item := startUpdaterJob(path == "/updater/run", false)
		if item == nil {
			jsonResponse(w, map[string]string{"error": "已有更新任务正在运行"}, http.StatusConflict)
			return
		}
		jsonResponse(w, item, http.StatusAccepted)
		return
	}
	if path == "/summary" && r.Method == http.MethodGet {
		items, err := listContainers()
		if err != nil {
			jsonResponse(w, map[string]any{"error": err.Error(), "containers": []container{}}, 200)
			return
		}
		running := 0
		for _, item := range items {
			if item.State == "running" {
				running++
			}
		}
		jsonResponse(w, map[string]any{"containers": items, "total": len(items), "running": running}, 200)
		return
	}
	if path == "/storage" && r.Method == http.MethodGet {
		jsonResponse(w, storageInfo(), 200)
		return
	}
	if path == "/registries" && r.Method == http.MethodGet {
		result, err := registrySettingsResponse()
		if err != nil {
			jsonResponse(w, map[string]string{"error": "读取仓库设置失败"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, result, http.StatusOK)
		return
	}
	if path == "/registries/login" && r.Method == http.MethodPost {
		var req struct {
			Registry string `json:"registry"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req) != nil || strings.TrimSpace(req.Username) == "" || req.Password == "" || len(req.Username) > 256 || len(req.Password) > 4096 {
			jsonResponse(w, map[string]string{"error": "登录信息无效"}, http.StatusBadRequest)
			return
		}
		registry, err := normalizeRegistry(req.Registry)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		if err := loginRegistry(registry, req.Username, req.Password); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return
	}
	if strings.HasPrefix(path, "/registries/") && r.Method == http.MethodDelete {
		registry, err := normalizeRegistry(strings.TrimPrefix(path, "/registries/"))
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		if err := removeRegistry(registry); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return
	}
	if path == "/registries/mirrors" && r.Method == http.MethodPut {
		var req registrySettings
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req) != nil || len(req.Mirrors) > 20 {
			jsonResponse(w, map[string]string{"error": "镜像源设置无效"}, http.StatusBadRequest)
			return
		}
		mirrors := make([]string, 0, len(req.Mirrors))
		for _, mirror := range req.Mirrors {
			value, err := normalizeMirror(mirror)
			if err != nil {
				jsonResponse(w, map[string]string{"error": "镜像源地址无效"}, http.StatusBadRequest)
				return
			}
			if !slices.Contains(mirrors, value) {
				mirrors = append(mirrors, value)
			}
		}
		if err := saveRegistrySettings(registrySettings{Mirrors: mirrors}); err != nil {
			jsonResponse(w, map[string]string{"error": "保存镜像源失败"}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, map[string]any{"mirrors": mirrors, "daemonConfig": map[string]any{"registry-mirrors": mirrors}}, http.StatusOK)
		return
	}
	if path == "/stats" && r.Method == http.MethodGet {
		stats, err := containerStats()
		if err != nil {
			jsonResponse(w, map[string]any{"error": err.Error(), "stats": map[string]resourceStat{}}, 200)
			return
		}
		jsonResponse(w, map[string]any{"stats": stats}, 200)
		return
	}
	if path == "/images/check" && r.Method == http.MethodGet {
		result, err := imageUpdate(r.URL.Query().Get("image"))
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, 502)
			return
		}
		jsonResponse(w, result, 200)
		return
	}
	if path == "/images" && r.Method == http.MethodGet {
		out, err := docker("images", "--format", "{{json .}}")
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		items, err := parseJSONLines[imageResource](out)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, map[string]any{"images": items}, http.StatusOK)
		return
	}
	if path == "/images/bulk-delete" && r.Method == http.MethodPost {
		var req struct {
			IDs []string `json:"ids"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil || len(req.IDs) == 0 || len(req.IDs) > 100 {
			jsonResponse(w, map[string]string{"error": "请选择 1 到 100 个镜像"}, http.StatusBadRequest)
			return
		}
		failed := deleteImages(req.IDs)
		recordAudit(r, "image.bulk_delete", fmt.Sprintf("请求删除 %d 个镜像，失败 %d 个", len(req.IDs), len(failed)))
		if len(failed) > 0 {
			jsonResponse(w, map[string]any{"failed": failed}, http.StatusMultiStatus)
			return
		}
		jsonResponse(w, map[string]any{"deleted": len(req.IDs)}, http.StatusOK)
		return
	}
	if path == "/images/prune" && r.Method == http.MethodPost {
		output, err := pruneDanglingImages()
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		recordAudit(r, "image.prune", "已清理悬空镜像")
		jsonResponse(w, map[string]string{"output": output}, http.StatusOK)
		return
	}
	if strings.HasPrefix(path, "/images/") && strings.HasSuffix(path, "/details") && r.Method == http.MethodGet {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/details")
		item, err := inspectImage(id)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, item, http.StatusOK)
		return
	}
	if path == "/images/pull" && r.Method == http.MethodPost {
		var req struct {
			Image string `json:"image"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || strings.TrimSpace(req.Image) != req.Image || req.Image == "" || strings.HasPrefix(req.Image, "-") || strings.ContainsAny(req.Image, " \t\r\n") {
			jsonResponse(w, map[string]string{"error": "镜像名称无效"}, http.StatusBadRequest)
			return
		}
		item, err := newJob("image-pull", req.Image)
		if err != nil {
			jsonResponse(w, map[string]string{"error": "创建任务失败: " + err.Error()}, http.StatusInternalServerError)
			return
		}
		go func(jobID, image string) {
			updateJob(jobID, "running", "正在拉取镜像", nil)
			if _, err := dockerWithTimeout(20*time.Minute, "pull", image); err != nil {
				updateJob(jobID, "failed", "镜像拉取失败", err)
				return
			}
			updateJob(jobID, "succeeded", "镜像拉取完成", nil)
		}(item.ID, req.Image)
		jsonResponse(w, map[string]string{"id": item.ID, "jobId": item.ID, "status": item.Status}, http.StatusAccepted)
		return
	}
	if strings.HasPrefix(path, "/images/") && r.Method == http.MethodDelete {
		id := strings.TrimPrefix(path, "/images/")
		if !validResourceID(id) {
			jsonResponse(w, map[string]string{"error": "镜像 ID 无效"}, http.StatusBadRequest)
			return
		}
		if _, err := docker("image", "rm", id); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusConflict)
			return
		}
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return
	}
	if path == "/volumes" && r.Method == http.MethodGet {
		out, err := docker("volume", "ls", "--format", "{{json .}}")
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		items, err := parseJSONLines[volumeResource](out)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, map[string]any{"volumes": items}, http.StatusOK)
		return
	}
	if path == "/volumes" && r.Method == http.MethodPost {
		var req struct {
			Name string `json:"name"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
			jsonResponse(w, map[string]string{"error": "数据卷名称无效"}, http.StatusBadRequest)
			return
		}
		if err := createVolume(req.Name); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusCreated)
		return
	}
	if strings.HasPrefix(path, "/volumes/") && strings.HasSuffix(path, "/details") && r.Method == http.MethodGet {
		name := strings.TrimSuffix(strings.TrimPrefix(path, "/volumes/"), "/details")
		item, err := inspectVolume(name)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, item, http.StatusOK)
		return
	}
	if path == "/backups" && r.Method == http.MethodGet {
		items, err := listVolumeBackups()
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
			return
		}
		jsonResponse(w, map[string]any{"backups": items}, http.StatusOK)
		return
	}
	if strings.HasPrefix(path, "/backups/") && strings.HasSuffix(path, "/restore") && r.Method == http.MethodPost {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/backups/"), "/restore")
		var req struct {
			Target string `json:"target"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req) != nil {
			jsonResponse(w, map[string]string{"error": "恢复参数无效"}, http.StatusBadRequest)
			return
		}
		if err := restoreBackup(id, req.Target); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusConflict)
			return
		}
		recordAudit(r, "backup.restored", fmt.Sprintf("%s -> %s", id, req.Target))
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return
	}
	if strings.HasPrefix(path, "/backups/") && strings.HasSuffix(path, "/download") && r.Method == http.MethodGet {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/backups/"), "/download")
		if !validResourceID(id) {
			jsonResponse(w, map[string]string{"error": "备份标识无效"}, http.StatusBadRequest)
			return
		}
		item, err := getVolumeBackup(id)
		if err != nil {
			jsonResponse(w, map[string]string{"error": "备份不存在"}, http.StatusNotFound)
			return
		}
		archivePath := backupArchivePath(item)
		file, err := os.Open(archivePath)
		if err != nil {
			jsonResponse(w, map[string]string{"error": "备份文件不存在"}, http.StatusNotFound)
			return
		}
		defer file.Close()
		filename := filepath.Base(archivePath)
		contentType := "application/gzip"
		if item.Encrypted {
			contentType = "application/octet-stream"
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
		w.Header().Set("Content-Type", contentType)
		http.ServeContent(w, r, filename, item.CreatedAt, file)
		return
	}
	if strings.HasPrefix(path, "/volumes/") && r.Method == http.MethodDelete {
		name := strings.TrimPrefix(path, "/volumes/")
		if !validResourceID(name) {
			jsonResponse(w, map[string]string{"error": "卷名称无效"}, http.StatusBadRequest)
			return
		}
		if _, err := docker("volume", "rm", name); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusConflict)
			return
		}
		recordAudit(r, "volume.deleted", name)
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return
	}
	if path == "/networks" && r.Method == http.MethodGet {
		out, err := docker("network", "ls", "--format", "{{json .}}")
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		items, err := parseJSONLines[networkResource](out)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, map[string]any{"networks": items}, http.StatusOK)
		return
	}
	if path == "/networks" && r.Method == http.MethodPost {
		var req struct {
			Name   string `json:"name"`
			Driver string `json:"driver"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
			jsonResponse(w, map[string]string{"error": "网络设置无效"}, http.StatusBadRequest)
			return
		}
		if req.Driver == "" {
			req.Driver = "bridge"
		}
		if err := createNetwork(req.Name, req.Driver); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return
		}
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusCreated)
		return
	}
	if strings.HasPrefix(path, "/networks/") && strings.HasSuffix(path, "/details") && r.Method == http.MethodGet {
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/networks/"), "/details")
		item, err := inspectNetwork(id)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
			return
		}
		jsonResponse(w, item, http.StatusOK)
		return
	}
	if strings.HasPrefix(path, "/networks/") && r.Method == http.MethodDelete {
		id := strings.TrimPrefix(path, "/networks/")
		if !validResourceID(id) {
			jsonResponse(w, map[string]string{"error": "网络 ID 无效"}, http.StatusBadRequest)
			return
		}
		if _, err := docker("network", "rm", id); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusConflict)
			return
		}
		recordAudit(r, "network.deleted", id)
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return
	}
	if path == "/projects/import" && r.Method == http.MethodPost {
		var req composeRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&req); err != nil {
			jsonResponse(w, map[string]string{"error": "Compose 请求无效"}, http.StatusBadRequest)
			return
		}
		item, status, err := importComposeProject(req)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, status)
			return
		}
		recordAudit(r, "project.imported", item.Name)
		jsonResponse(w, item, status)
		return
	}
	if path == "/projects" && r.Method == http.MethodGet {
		projects, err := listProjects()
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, 500)
			return
		}
		jsonResponse(w, map[string]any{"projects": projects}, 200)
		return
	}
	if strings.HasPrefix(path, "/projects/") && strings.HasSuffix(path, "/auto-update") && r.Method == http.MethodPut {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) != 3 || parts[2] != "auto-update" {
			jsonResponse(w, map[string]string{"error": "项目操作无效"}, 400)
			return
		}
		var req struct {
			AutoUpdate *bool `json:"autoUpdate"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.AutoUpdate == nil {
			jsonResponse(w, map[string]string{"error": "自动更新设置无效"}, 400)
			return
		}
		if err := setProjectAutoUpdate(parts[1], *req.AutoUpdate); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, 404)
			return
		}
		jsonResponse(w, map[string]bool{"autoUpdate": *req.AutoUpdate}, 200)
		return
	}
	if name, ok := strings.CutPrefix(path, "/projects/"); ok && r.Method == http.MethodDelete {
		status, err := deleteImportedComposeProject(name)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, status)
			return
		}
		recordAudit(r, "project.import_deleted", name)
		jsonResponse(w, map[string]bool{"ok": true}, status)
		return
	}
	if strings.HasPrefix(path, "/projects/") && r.Method == http.MethodGet {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) == 3 && parts[2] == "export" {
			name := parts[1]
			yaml, err := projectYAML(name)
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusNotFound)
				return
			}
			environment, override, err := projectComposeConfig(name)
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name+".json"))
			jsonResponse(w, map[string]string{"name": name, "yaml": yaml, "environment": environment, "override": override}, http.StatusOK)
			return
		}
		if len(parts) == 3 && parts[2] == "config" {
			yaml, err := projectYAML(parts[1])
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, 404)
				return
			}
			environment, override, err := projectComposeConfig(parts[1])
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
				return
			}
			jsonResponse(w, map[string]string{"name": parts[1], "yaml": yaml, "environment": environment, "override": override}, 200)
			return
		}
	}
	if strings.HasPrefix(path, "/projects/") && r.Method == http.MethodPost {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) != 3 || parts[2] != "action" {
			jsonResponse(w, map[string]string{"error": "项目操作无效"}, 400)
			return
		}
		name := parts[1]
		var req struct {
			Action string `json:"action"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			jsonResponse(w, map[string]string{"error": "操作无效"}, 400)
			return
		}
		if status, err := performProjectAction(name, req.Action); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, status)
			return
		}
		jsonResponse(w, map[string]string{"ok": "true", "action": req.Action}, 200)
		return
	}
	if strings.HasPrefix(path, "/containers/") {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) < 2 {
			jsonResponse(w, map[string]string{"error": "container id required"}, 400)
			return
		}
		id := parts[1]
		if r.Method == http.MethodGet && len(parts) == 3 && parts[2] == "terminal" {
			serveContainerTerminal(w, r, id)
			return
		}
		if r.Method == http.MethodGet && len(parts) == 3 && parts[2] == "logs" {
			out, err := docker("logs", "--tail", "200", id)
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, 500)
				return
			}
			jsonResponse(w, map[string]string{"logs": string(out)}, 200)
			return
		}
		if r.Method == http.MethodPost && len(parts) == 3 {
			action := parts[2]
			switch action {
			case "start", "stop", "restart", "pause", "unpause", "kill":
				if _, err := docker(action, id); err != nil {
					jsonResponse(w, map[string]string{"error": err.Error()}, 500)
					return
				}
				if action == "kill" {
					recordAudit(r, "container.killed", id)
				}
				jsonResponse(w, map[string]string{"ok": "true"}, 200)
				return
			}
		}
		if r.Method == http.MethodDelete && len(parts) == 2 {
			if _, err := docker("rm", "-f", id); err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, 500)
				return
			}
			recordAudit(r, "container.deleted", id)
			jsonResponse(w, map[string]string{"ok": "true"}, 200)
			return
		}
	}
	if path == "/compose" && r.Method == http.MethodPost {
		var req composeRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 3<<20+4096)).Decode(&req) != nil {
			jsonResponse(w, map[string]string{"error": "compose yaml is required"}, 400)
			return
		}
		status, body := beginComposeDeployment(req)
		jsonResponse(w, body, status)
		return
	}
	jsonResponse(w, map[string]string{"error": "not found"}, 404)
}

func appRoutes(static fs.FS) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", api)
	assets := http.FileServer(http.FS(static))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			switch strings.TrimSuffix(r.URL.Path, "/") {
			case "/launcher", "/settings", "/overview", "/templates", "/compose", "/images",
				"/volumes", "/networks", "/ports", "/registries", "/updates", "/deploy":
				request := r.Clone(r.Context())
				request.URL.Path = "/"
				assets.ServeHTTP(w, request)
				return
			}
		}
		assets.ServeHTTP(w, r)
	})
	return mux
}

func main() {
	if err := validateStartupAuthentication(); err != nil {
		log.Fatal(err)
	}
	if err := loadJobs(); err != nil {
		log.Printf("job history unavailable: %v", err)
	}
	if err := loadUpdater(); err != nil {
		log.Printf("updater state unavailable: %v", err)
	}
	if err := loadAutomation(); err != nil {
		log.Printf("automation tasks unavailable: %v", err)
	}
	runAutomationScheduler()
	go runMonitoringSampler()
	go runPortReservationCleanup()
	static, err := fs.Sub(web, "web")
	if err != nil {
		log.Fatal(err)
	}
	addr := ":"
	if port := os.Getenv("PORT"); port != "" {
		addr += port
	} else {
		addr += "8080"
	}
	server := &http.Server{
		Addr:              addr,
		Handler:           productionMiddleware(appRoutes(static)),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		log.Printf("dockdog listening on %s", addr)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("http server error: %v", err)
			stop <- syscall.SIGTERM
		}
	}()
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		log.Printf("graceful shutdown failed: %v", err)
	}
}

func productionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Printf("panic while handling %s %s: %v", r.Method, r.URL.Path, recovered)
				jsonResponse(w, map[string]string{"error": "服务器内部错误"}, http.StatusInternalServerError)
			}
		}()
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' data: blob:")
		if r.URL.Path != "/" && strings.HasPrefix(r.URL.Path, "/api/") {
			r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		}
		next.ServeHTTP(w, r)
	})
}
