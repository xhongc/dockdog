package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web
var web embed.FS

type container struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Image  string `json:"image"`
	State  string `json:"state"`
	Status string `json:"status"`
	Ports  string `json:"ports"`
	Health string `json:"health"`
}

type resourceStat struct {
	Name          string `json:"name"`
	CPU           string `json:"cpu"`
	Memory        string `json:"memory"`
	MemoryPercent string `json:"memoryPercent"`
}

type composeRequest struct {
	Name string `json:"name"`
	YAML string `json:"yaml"`
}

type project struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updatedAt"`
	YAML      string    `json:"yaml"`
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
	sessionMu sync.RWMutex
	sessions  = map[string]time.Time{}
	projectMu sync.Mutex
	jobMu     sync.RWMutex
	jobs      = map[string]*job{}
)

func docker(args ...string) ([]byte, error) {
	return dockerWithTimeout(45*time.Second, args...)
}

func dockerWithTimeout(timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
	}
	return out, nil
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
	out, err := docker("ps", "-a", "--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	var items []container
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		var raw struct{ ID, Names, Image, State, Status, Ports, Health string }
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
			items = append(items, container{raw.ID, raw.Names, raw.Image, raw.State, raw.Status, raw.Ports, raw.Health})
		}
	}
	return items, nil
}

func containerStats() (map[string]resourceStat, error) {
	out, err := docker("stats", "--no-stream", "--format", "{{json .}}")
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
	localRaw, err := docker("image", "inspect", "--format", "{{json .RepoDigests}}", image)
	if err != nil {
		return nil, err
	}
	var localDigests []string
	if err := json.Unmarshal(localRaw, &localDigests); err != nil {
		return nil, err
	}
	remoteRaw, err := docker("manifest", "inspect", "--verbose", image)
	if err != nil {
		return nil, err
	}
	var descriptors []struct {
		Descriptor struct {
			Digest string `json:"digest"`
		} `json:"Descriptor"`
	}
	if json.Unmarshal(remoteRaw, &descriptors) != nil {
		var descriptor struct {
			Descriptor struct {
				Digest string `json:"digest"`
			} `json:"Descriptor"`
		}
		if err := json.Unmarshal(remoteRaw, &descriptor); err != nil {
			return nil, fmt.Errorf("无法读取 Registry digest")
		}
		descriptors = append(descriptors, descriptor)
	}
	remoteDigest := ""
	if len(descriptors) > 0 {
		remoteDigest = descriptors[0].Descriptor.Digest
	}
	updated := remoteDigest != ""
	for _, digest := range localDigests {
		if strings.HasSuffix(digest, "@"+remoteDigest) {
			updated = false
			break
		}
	}
	return map[string]any{"image": image, "local": localDigests, "remote": remoteDigest, "updateAvailable": updated}, nil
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

var projectNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

func validProjectName(name string) bool { return projectNamePattern.MatchString(name) }

func saveProject(name, yaml string) error {
	if !validProjectName(name) {
		return fmt.Errorf("项目名称无效")
	}
	projectMu.Lock()
	defer projectMu.Unlock()
	if err := os.MkdirAll(projectDir(), 0700); err != nil {
		return err
	}
	path := projectPath(name)
	tmp, err := os.CreateTemp(projectDir(), ".project-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(yaml); err != nil {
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
	backup := projectBackupPath(name)
	if _, err := os.Stat(path); err == nil {
		if err := os.Rename(path, backup); err != nil {
			return err
		}
		if err := os.Rename(tmpName, path); err != nil {
			_ = os.Rename(backup, path)
			return err
		}
		return nil
	}
	return os.Rename(tmpName, path)
}

func projectYAML(name string) (string, error) {
	if !validProjectName(name) {
		return "", fmt.Errorf("项目名称无效")
	}
	content, err := os.ReadFile(projectPath(name))
	if err != nil {
		return "", fmt.Errorf("项目不存在: %s", name)
	}
	return string(content), nil
}

func runComposeProject(name, yaml, action string) error {
	return runComposeProjectWithProgress(name, yaml, action, nil)
}

func runComposeProjectWithProgress(name, yaml, action string, progress func(string, string)) error {
	dir, err := os.MkdirTemp("", "dockdog-project-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "compose.yml")
	if err := os.WriteFile(file, []byte(yaml), 0600); err != nil {
		return err
	}
	if output, err := docker("compose", "-f", file, "config"); err != nil {
		if progress != nil { progress("Compose 配置校验失败", err.Error()) }
		return fmt.Errorf("Compose 配置校验失败: %w", err)
	} else if progress != nil { progress("Compose 配置校验完成", string(output))
	}
	if action == "update" {
		if output, err := docker("compose", "-p", name, "-f", file, "pull"); err != nil {
			if progress != nil { progress("拉取镜像失败", err.Error()) }
			return err
		} else if progress != nil { progress("镜像拉取完成", string(output))
		}
	}
	command := action
	if action == "deploy" || action == "update" || action == "rollback" {
		command = "up"
	}
	args := []string{"compose", "-p", name, "-f", file, command}
	if command == "up" {
		args = append(args, "-d")
	}
	output, err := docker(args...)
	if progress != nil {
		step := "Compose 启动失败"
		if err == nil { step = "Compose 已启动" }
		progress(step, string(output))
		if err != nil { progress(step, err.Error()) }
	}
	return err
}

func rollbackProject(name string) error {
	if !validProjectName(name) {
		return fmt.Errorf("项目名称无效")
	}
	projectMu.Lock()
	defer projectMu.Unlock()
	backup := projectBackupPath(name)
	current := projectPath(name)
	if _, err := os.Stat(backup); err != nil {
		return fmt.Errorf("项目没有可用的回滚版本")
	}
	temp := current + ".rollback"
	if err := os.Rename(current, temp); err != nil {
		return err
	}
	if err := os.Rename(backup, current); err != nil {
		_ = os.Rename(temp, current)
		return err
	}
	return os.Rename(temp, backup)
}

func listProjects() ([]project, error) {
	entries, err := os.ReadDir(projectDir())
	if os.IsNotExist(err) {
		return []project{}, nil
	}
	if err != nil {
		return nil, err
	}
	projects := make([]project, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yml") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		yaml, err := os.ReadFile(filepath.Join(projectDir(), entry.Name()))
		if err != nil {
			continue
		}
		projects = append(projects, project{Name: strings.TrimSuffix(entry.Name(), ".yml"), UpdatedAt: info.ModTime(), YAML: redactYAML(string(yaml))})
	}
	return projects, nil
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
	password := configuredPassword()
	if password == "" {
		return true
	}
	cookie, err := r.Cookie("dockdog_session")
	if err != nil || cookie.Value == "" {
		return false
	}
	sessionMu.RLock()
	expires, ok := sessions[cookie.Value]
	sessionMu.RUnlock()
	if !ok || time.Now().After(expires) {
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

func createSession() string {
	token := newSession()
	sessionMu.Lock()
	sessions[token] = time.Now().Add(sessionTTL)
	sessionMu.Unlock()
	return token
}

func revokeSession(token string) {
	sessionMu.Lock()
	delete(sessions, token)
	sessionMu.Unlock()
}

func newJob(kind, projectName string) *job {
	jobID := newSession()
	now := time.Now().UTC()
	item := &job{ID: jobID, Kind: kind, Project: projectName, Status: "queued", Step: "等待执行", CreatedAt: now, UpdatedAt: now}
	jobMu.Lock()
	if len(jobs) >= 100 {
		var oldestID string
		var oldest time.Time
		for id, existing := range jobs {
			if existing.Status != "succeeded" && existing.Status != "failed" {
				continue
			}
			if oldestID == "" || existing.UpdatedAt.Before(oldest) {
				oldestID, oldest = id, existing.UpdatedAt
			}
		}
		if oldestID != "" {
			delete(jobs, oldestID)
		}
	}
	jobs[jobID] = item
	_ = persistJobsLocked()
	jobMu.Unlock()
	return item
}

func updateJob(id, status, step string, runErr error) {
	jobMu.Lock()
	defer jobMu.Unlock()
	item, ok := jobs[id]
	if !ok {
		return
	}
	item.Status, item.Step, item.UpdatedAt = status, step, time.Now().UTC()
	if runErr != nil {
		item.Error = runErr.Error()
	}
	_ = persistJobsLocked()
}

func appendJobLog(id, step, output string) {
	jobMu.Lock()
	defer jobMu.Unlock()
	item, ok := jobs[id]
	if !ok {
		return
	}
	item.Step, item.UpdatedAt = step, time.Now().UTC()
	if output != "" {
		item.Logs += strings.TrimSpace(output) + "\n"
	}
	if len(item.Logs) > 64*1024 {
		item.Logs = item.Logs[len(item.Logs)-64*1024:]
	}
	_ = persistJobsLocked()
}

func getJob(id string) (*job, bool) {
	jobMu.RLock()
	item, ok := jobs[id]
	if ok {
		copy := *item
		item = &copy
	}
	jobMu.RUnlock()
	return item, ok
}

func jobsPath() string { return filepath.Join(dataDir(), "jobs.json") }

func persistJobsLocked() error {
	if err := os.MkdirAll(dataDir(), 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir(), ".jobs-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := json.NewEncoder(tmp).Encode(jobs); err != nil {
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
	return os.Rename(tmpName, jobsPath())
}

func loadJobs() error {
	data, err := os.ReadFile(jobsPath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	loaded := map[string]*job{}
	if err := json.Unmarshal(data, &loaded); err != nil {
		return fmt.Errorf("读取任务记录失败: %w", err)
	}
	jobMu.Lock()
	defer jobMu.Unlock()
	for id, item := range loaded {
		if item.Status == "queued" || item.Status == "running" {
			item.Status = "failed"
			item.Step = "服务重启，中断任务未恢复"
			item.Error = "Dockdog 服务重启，任务未继续执行"
			item.UpdatedAt = time.Now().UTC()
		}
		jobs[id] = item
	}
	return persistJobsLocked()
}

func systemInfo() map[string]any {
	info := map[string]any{"authRequired": configuredPassword() != "", "docker": false}
	out, err := docker("version", "--format", "{{.Server.Version}}")
	if err != nil {
		info["error"] = err.Error()
		return info
	}
	info["docker"] = true
	info["version"] = strings.TrimSpace(string(out))
	return info
}

func conflictingPorts(yaml string) []string {
	ports := requestedPorts(yaml)
	if len(ports) == 0 {
		return nil
	}
	items, err := listContainers()
	if err != nil {
		return nil
	}
	var conflicts []string
	for _, port := range ports {
		for _, item := range items {
			if strings.Contains(item.Ports, ":"+port+"->") {
				conflicts = append(conflicts, port)
				break
			}
		}
	}
	return conflicts
}

func requestedPorts(yaml string) []string {
	matches := regexp.MustCompile(`(?m)^\s*-\s*["']?([0-9]{1,5}):[0-9]+`).FindAllStringSubmatch(yaml, -1)
	ports := make([]string, 0, len(matches))
	for _, match := range matches {
		ports = append(ports, match[1])
	}
	return ports
}

func api(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api")
	if path == "/session" && r.Method == http.MethodGet {
		jsonResponse(w, map[string]any{"authenticated": authenticated(r), "required": configuredPassword() != ""}, 200)
		return
	}
	if path == "/login" && r.Method == http.MethodPost {
		var req struct {
			Password string `json:"password"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || configuredPassword() == "" || req.Password != configuredPassword() {
			jsonResponse(w, map[string]string{"error": "密码不正确"}, http.StatusUnauthorized)
			return
		}
		token := createSession()
		http.SetCookie(w, &http.Cookie{Name: "dockdog_session", Value: token, HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: int(sessionTTL / time.Second)})
		jsonResponse(w, map[string]bool{"authenticated": true}, 200)
		return
	}
	if path == "/logout" && r.Method == http.MethodPost {
		if cookie, err := r.Cookie("dockdog_session"); err == nil {
			revokeSession(cookie.Value)
		}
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
	if strings.HasPrefix(path, "/jobs/") && !strings.HasSuffix(path, "/events") && r.Method == http.MethodGet {
		if !authenticated(r) {
			jsonResponse(w, map[string]string{"error": "需要登录"}, http.StatusUnauthorized)
			return
		}
		id := strings.TrimPrefix(path, "/jobs/")
		if item, ok := getJob(id); ok {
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
	if path == "/images/pull" && r.Method == http.MethodPost {
		var req struct {
			Image string `json:"image"`
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || strings.TrimSpace(req.Image) != req.Image || req.Image == "" || strings.HasPrefix(req.Image, "-") || strings.ContainsAny(req.Image, " \t\r\n") {
			jsonResponse(w, map[string]string{"error": "镜像名称无效"}, http.StatusBadRequest)
			return
		}
		item := newJob("image-pull", req.Image)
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
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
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
	if strings.HasPrefix(path, "/projects/") && r.Method == http.MethodGet {
		parts := strings.Split(strings.Trim(path, "/"), "/")
		if len(parts) == 3 && parts[2] == "config" {
			yaml, err := projectYAML(parts[1])
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, 404)
				return
			}
			jsonResponse(w, map[string]string{"name": parts[1], "yaml": yaml}, 200)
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
		if req.Action == "rollback" {
			if err := rollbackProject(name); err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, 409)
				return
			}
		} else {
			yaml, err := projectYAML(name)
			if err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, 404)
				return
			}
			if req.Action != "start" && req.Action != "stop" && req.Action != "restart" && req.Action != "update" {
				jsonResponse(w, map[string]string{"error": "不支持的项目操作"}, 400)
				return
			}
			if err := runComposeProject(name, yaml, req.Action); err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, 500)
				return
			}
		}
		if req.Action == "rollback" {
			yaml, _ := projectYAML(name)
			if err := runComposeProject(name, yaml, "rollback"); err != nil {
				jsonResponse(w, map[string]string{"error": err.Error()}, 500)
				return
			}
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
			case "start", "stop", "restart":
				if _, err := docker(action, id); err != nil {
					jsonResponse(w, map[string]string{"error": err.Error()}, 500)
					return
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
			jsonResponse(w, map[string]string{"ok": "true"}, 200)
			return
		}
	}
	if path == "/compose" && r.Method == http.MethodPost {
		var req composeRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil || strings.TrimSpace(req.YAML) == "" {
			jsonResponse(w, map[string]string{"error": "compose yaml is required"}, 400)
			return
		}
		if conflicts := conflictingPorts(req.YAML); len(conflicts) > 0 {
			jsonResponse(w, map[string]string{"error": "端口已被占用: " + strings.Join(conflicts, ", ")}, http.StatusConflict)
			return
		}
		name := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				return r
			}
			return -1
		}, strings.ToLower(req.Name))
		if len(name) > 63 {
			name = name[:63]
		}
		if !validProjectName(name) {
			name = "dockdog"
		}
		item := newJob("compose-deploy", name)
		go func(jobID, projectName, yaml string) {
			updateJob(jobID, "running", "校验并启动 Compose", nil)
			if err := runComposeProjectWithProgress(projectName, yaml, "deploy", func(step, output string) { appendJobLog(jobID, step, output) }); err != nil {
				updateJob(jobID, "failed", "部署失败", err)
				return
			}
			updateJob(jobID, "running", "保存项目配置", nil)
			if err := saveProject(projectName, yaml); err != nil {
				updateJob(jobID, "failed", "服务已启动，但项目保存失败", err)
				return
			}
			updateJob(jobID, "succeeded", "部署完成", nil)
		}(item.ID, name, req.YAML)
		jsonResponse(w, map[string]string{"id": item.ID, "jobId": item.ID, "project": name, "status": item.Status}, http.StatusAccepted)
		return
	}
	jsonResponse(w, map[string]string{"error": "not found"}, 404)
}

func main() {
	if err := loadJobs(); err != nil {
		log.Printf("job history unavailable: %v", err)
	}
	static, err := fs.Sub(web, "web")
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/", api)
	mux.Handle("/", http.FileServer(http.FS(static)))
	addr := ":"
	if port := os.Getenv("PORT"); port != "" {
		addr += port
	} else {
		addr += "8080"
	}
	server := &http.Server{
		Addr:              addr,
		Handler:           productionMiddleware(mux),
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
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self'; img-src 'self' data:")
		if r.URL.Path != "/" && strings.HasPrefix(r.URL.Path, "/api/") {
			r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		}
		next.ServeHTTP(w, r)
	})
}
