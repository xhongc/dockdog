package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

type updaterSettings struct {
	Enabled          bool     `json:"enabled"`
	IntervalMinutes  int      `json:"intervalMinutes"`
	DelayMinutes     int      `json:"delayMinutes"`
	ExcludedProjects []string `json:"excludedProjects"`
}

type updateItem struct {
	Project         string    `json:"project"`
	Image           string    `json:"image"`
	Status          string    `json:"status"`
	UpdateAvailable bool      `json:"updateAvailable"`
	Message         string    `json:"message,omitempty"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

type updaterState struct {
	Settings  updaterSettings      `json:"settings"`
	LastCheck *time.Time           `json:"lastCheck,omitempty"`
	LastRun   *time.Time           `json:"lastRun,omitempty"`
	History   []updateItem         `json:"history"`
	FirstSeen map[string]time.Time `json:"firstSeen"`
}

type scheduledTask struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Type            string     `json:"type"`
	Enabled         bool       `json:"enabled"`
	IntervalMinutes int        `json:"intervalMinutes"`
	Targets         []string   `json:"targets"`
	DelayMinutes    int        `json:"delayMinutes,omitempty"`
	RetentionCount  *int       `json:"retentionCount,omitempty"`
	LastAttempt     *time.Time `json:"lastAttempt,omitempty"`
	LastRun         *time.Time `json:"lastRun,omitempty"`
}

type automationState struct {
	Tasks []scheduledTask `json:"tasks"`
}

var (
	updaterMu           sync.Mutex
	updaterRunMu        sync.Mutex
	updaterRunning      bool
	updater             = updaterState{Settings: updaterSettings{IntervalMinutes: 360, DelayMinutes: 0, ExcludedProjects: []string{}}, History: []updateItem{}, FirstSeen: map[string]time.Time{}}
	automationMu        sync.Mutex
	automation          = automationState{Tasks: []scheduledTask{}}
	automationRunning   = map[string]bool{}
	composeImagePattern = regexp.MustCompile(`(?m)^\s+image:\s*["']?([^"'\s#]+)`)
)

func loadUpdater() error {
	stored, ok, err := getAppState("updater")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	var state updaterState
	if err := json.Unmarshal([]byte(stored), &state); err != nil {
		return fmt.Errorf("读取更新器配置失败: %w", err)
	}
	if state.Settings.IntervalMinutes == 0 {
		state.Settings.IntervalMinutes = 360
	}
	if state.History == nil {
		state.History = []updateItem{}
	}
	if state.Settings.ExcludedProjects == nil {
		state.Settings.ExcludedProjects = []string{}
	}
	if state.FirstSeen == nil {
		state.FirstSeen = map[string]time.Time{}
	}
	updaterMu.Lock()
	updater = state
	updaterMu.Unlock()
	return nil
}

func persistUpdaterLocked() error {
	data, err := json.Marshal(updater)
	if err != nil {
		return err
	}
	return putAppState("updater", string(data))
}

func validUpdaterSettings(settings updaterSettings) bool {
	if settings.IntervalMinutes < 15 || settings.IntervalMinutes > 10080 || settings.DelayMinutes < 0 || settings.DelayMinutes > 10080 {
		return false
	}
	for _, name := range settings.ExcludedProjects {
		if !validProjectName(name) {
			return false
		}
	}
	return true
}

func loadAutomation() error {
	stored, ok, err := getAppState("automation")
	if err != nil {
		return err
	}
	if ok {
		var state automationState
		if err := json.Unmarshal([]byte(stored), &state); err != nil {
			return fmt.Errorf("读取自动化任务失败: %w", err)
		}
		if state.Tasks == nil {
			state.Tasks = []scheduledTask{}
		}
		automationMu.Lock()
		automation = state
		automationMu.Unlock()
		return nil
	}
	updaterMu.Lock()
	legacy := updater.Settings
	updaterMu.Unlock()
	tasks := []scheduledTask{}
	if legacy.Enabled {
		projects, _ := listProjects()
		targets := make([]string, 0, len(projects))
		for _, project := range projects {
			targets = append(targets, project.Name)
		}
		if len(targets) > 0 {
			tasks = append(tasks, scheduledTask{ID: newSession(), Name: "镜像自动更新", Type: "image-update", Enabled: true, IntervalMinutes: legacy.IntervalMinutes, Targets: targets, DelayMinutes: legacy.DelayMinutes})
		}
	}
	automationMu.Lock()
	automation.Tasks = tasks
	err = persistAutomationLocked()
	automationMu.Unlock()
	return err
}

func persistAutomationLocked() error {
	data, err := json.Marshal(automation)
	if err != nil {
		return err
	}
	return putAppState("automation", string(data))
}

func validScheduledTask(task scheduledTask) bool {
	if strings.TrimSpace(task.Name) == "" || len(task.Name) > 80 || task.IntervalMinutes < 15 || task.IntervalMinutes > 10080 {
		return false
	}
	if task.Type != "image-update" && task.Type != "container-restart" && task.Type != "volume-backup" && task.Type != "directory-backup" {
		return false
	}
	if task.DelayMinutes < 0 || task.DelayMinutes > 10080 {
		return false
	}
	if task.RetentionCount != nil && (task.Type != "volume-backup" && task.Type != "directory-backup" || *task.RetentionCount < 1 || *task.RetentionCount > 100) {
		return false
	}
	if len(task.Targets) == 0 {
		return false
	}
	for _, target := range task.Targets {
		if target == "" || strings.ContainsAny(target, "\x00\r\n") {
			return false
		}
		if task.Type == "image-update" && !validProjectName(target) {
			return false
		}
		if task.Type == "container-restart" && !validResourceID(target) {
			return false
		}
		if task.Type == "volume-backup" && !volumeNamePattern.MatchString(target) {
			return false
		}
		if task.Type == "directory-backup" && (!filepath.IsAbs(target) || filepath.Clean(target) != target) {
			return false
		}
	}
	return true
}

func validateScheduledTargets(task scheduledTask) error {
	if task.Type == "image-update" {
		for _, name := range task.Targets {
			if _, err := projectYAML(name); err != nil {
				return err
			}
		}
		return nil
	}
	if task.Type == "volume-backup" {
		for _, name := range task.Targets {
			if _, err := docker("volume", "inspect", name); err != nil {
				return fmt.Errorf("数据卷不存在: %s: %w", name, err)
			}
		}
		return nil
	}
	if task.Type == "directory-backup" {
		for _, path := range task.Targets {
			if err := validateBackupDirectory(path); err != nil {
				return fmt.Errorf("目录 %s: %w", path, err)
			}
		}
		return nil
	}
	items, err := listContainers()
	if err != nil {
		return err
	}
	known := map[string]bool{}
	projects, _ := listProjects()
	knownProjects := map[string]bool{}
	for _, project := range projects {
		knownProjects[project.Name] = true
	}
	for _, item := range items {
		known[item.ID], known[item.Name] = true, true
		if task.Type == "image-update" && item.Project != "" && knownProjects[item.Project] {
			known[item.Project] = true
		}
	}
	for _, name := range task.Targets {
		if !known[name] {
			return fmt.Errorf("容器不存在或已重建: %s", name)
		}
	}
	return nil
}

func changeAutomationFromArgs(raw json.RawMessage, preview, remove bool) (any, error) {
	args, _ := argMap(raw)
	id := argString(args, "id")
	tasks := automationSnapshot().Tasks
	index := slices.IndexFunc(tasks, func(task scheduledTask) bool { return task.ID == id })
	if index < 0 {
		return nil, fmt.Errorf("自动化任务不存在")
	}
	current := tasks[index]
	if remove {
		if preview {
			return current, nil
		}
		return current, deleteScheduledTask(id)
	}
	if len(args) < 2 {
		return nil, fmt.Errorf("请选择要修改的字段")
	}
	next := current
	next.Targets = slices.Clone(current.Targets)
	if current.RetentionCount != nil {
		retention := *current.RetentionCount
		next.RetentionCount = &retention
	}
	if err := json.Unmarshal(raw, &next); err != nil {
		return nil, err
	}
	if next.RetentionCount != nil && *next.RetentionCount == 0 {
		next.RetentionCount = nil
	}
	if !validScheduledTask(next) {
		return nil, fmt.Errorf("任务设置无效：请检查名称、间隔和目标")
	}
	if preview {
		return map[string]any{"before": current, "after": next}, validateScheduledTargets(next)
	}
	return saveScheduledTask(next)
}

func saveScheduledTask(task scheduledTask) (scheduledTask, error) {
	if !validScheduledTask(task) {
		return task, fmt.Errorf("任务设置无效：请检查名称、间隔和目标")
	}
	slices.Sort(task.Targets)
	task.Targets = slices.Compact(task.Targets)
	if len(task.Targets) == 0 {
		return task, fmt.Errorf("至少选择一个目标")
	}
	if err := validateScheduledTargets(task); err != nil {
		return task, err
	}
	automationMu.Lock()
	defer automationMu.Unlock()
	if automationRunning[task.ID] && task.ID != "" {
		return task, fmt.Errorf("任务正在运行，暂不能修改")
	}
	previous := append([]scheduledTask{}, automation.Tasks...)
	if task.ID == "" {
		task.ID = newSession()
		automation.Tasks = append(automation.Tasks, task)
	} else {
		found := false
		for i := range automation.Tasks {
			if automation.Tasks[i].ID == task.ID {
				task.LastRun = automation.Tasks[i].LastRun
				task.LastAttempt = automation.Tasks[i].LastAttempt
				automation.Tasks[i], found = task, true
				break
			}
		}
		if !found {
			return task, fmt.Errorf("自动化任务不存在")
		}
	}
	if err := persistAutomationLocked(); err != nil {
		automation.Tasks = previous
		return task, err
	}
	return task, nil
}

func deleteScheduledTask(id string) error {
	automationMu.Lock()
	defer automationMu.Unlock()
	if automationRunning[id] {
		return fmt.Errorf("任务正在运行，暂不能删除")
	}
	previous := slices.Clone(automation.Tasks)
	automation.Tasks = slices.DeleteFunc(automation.Tasks, func(task scheduledTask) bool { return task.ID == id })
	if len(previous) == len(automation.Tasks) {
		return fmt.Errorf("自动化任务不存在")
	}
	if err := persistAutomationLocked(); err != nil {
		automation.Tasks = previous
		return err
	}
	return nil
}

func automationSnapshot() automationState {
	automationMu.Lock()
	defer automationMu.Unlock()
	return automationState{Tasks: append([]scheduledTask{}, automation.Tasks...)}
}

func runScheduledTask(task scheduledTask) error {
	switch task.Type {
	case "image-update":
		for _, name := range task.Targets {
			yaml, err := projectYAML(name)
			if err != nil {
				return err
			}
			if err := checkProjectUpdate(name, yaml, true, task.DelayMinutes, ""); err != nil {
				return err
			}
		}
	case "container-restart":
		for _, name := range task.Targets {
			if !validResourceID(name) {
				return fmt.Errorf("容器标识无效")
			}
			if _, err := docker("restart", name); err != nil {
				return err
			}
		}
	case "volume-backup":
		for _, name := range task.Targets {
			unlock := lockBackupTarget(task.Type, name)
			_, err := backupVolume(name)
			if err == nil && task.RetentionCount != nil {
				err = pruneBackups("volume", name, *task.RetentionCount)
			}
			unlock()
			if err != nil {
				return err
			}
		}
	case "directory-backup":
		for _, path := range task.Targets {
			unlock := lockBackupTarget(task.Type, path)
			_, err := backupDirectory(path)
			if err == nil && task.RetentionCount != nil {
				err = pruneBackups("directory", path, *task.RetentionCount)
			}
			unlock()
			if err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("不支持的任务类型")
	}
	return nil
}

func startScheduledTask(id string) *job {
	automationMu.Lock()
	if automationRunning[id] {
		automationMu.Unlock()
		return nil
	}
	var task *scheduledTask
	for i := range automation.Tasks {
		if automation.Tasks[i].ID == id {
			copy := automation.Tasks[i]
			task = &copy
			break
		}
	}
	if task != nil {
		automationRunning[id] = true
	}
	automationMu.Unlock()
	if task == nil {
		return nil
	}
	item, err := newJob("automation-"+task.Type, strings.Join(task.Targets, ","))
	if err != nil {
		automationMu.Lock()
		delete(automationRunning, id)
		automationMu.Unlock()
		return nil
	}
	go func() {
		updateJob(item.ID, "running", task.Name+" 正在执行", nil)
		err := runScheduledTask(*task)
		if err != nil {
			updateJob(item.ID, "failed", task.Name+" 执行失败", err)
		} else {
			updateJob(item.ID, "succeeded", task.Name+" 执行完成", nil)
		}
		automationMu.Lock()
		delete(automationRunning, id)
		for i := range automation.Tasks {
			if automation.Tasks[i].ID == task.ID {
				now := time.Now().UTC()
				automation.Tasks[i].LastAttempt = &now
				if err == nil {
					automation.Tasks[i].LastRun = &now
				}
				break
			}
		}
		_ = persistAutomationLocked()
		automationMu.Unlock()
	}()
	return item
}

func projectImages(yaml string) []string {
	// shortcut: dynamic Compose image refs are skipped; support interpolation when project env files are stored.
	var images []string
	for _, match := range composeImagePattern.FindAllStringSubmatch(yaml, -1) {
		image := strings.TrimSpace(match[1])
		if image != "" && !strings.Contains(image, "${") && !slices.Contains(images, image) {
			images = append(images, image)
		}
	}
	return images
}

func updaterSnapshot() map[string]any {
	updaterMu.Lock()
	defer updaterMu.Unlock()
	return map[string]any{
		"settings":  updater.Settings,
		"lastCheck": updater.LastCheck,
		"lastRun":   updater.LastRun,
		"history":   append([]updateItem{}, updater.History...),
	}
}

func updateSettings(settings updaterSettings) error {
	if !validUpdaterSettings(settings) {
		return fmt.Errorf("设置无效：间隔需为 15 至 10080 分钟，延迟需为 0 至 10080 分钟，排除项目名必须有效")
	}
	slices.Sort(settings.ExcludedProjects)
	settings.ExcludedProjects = slices.Compact(settings.ExcludedProjects)
	updaterMu.Lock()
	defer updaterMu.Unlock()
	updater.Settings = settings
	return persistUpdaterLocked()
}

func setProjectAutoUpdate(name string, enabled bool) error {
	if _, err := projectYAML(name); err != nil {
		return err
	}
	updaterMu.Lock()
	defer updaterMu.Unlock()
	previous := updater.Settings.ExcludedProjects
	excluded := append([]string{}, previous...)
	if enabled {
		excluded = slices.DeleteFunc(excluded, func(project string) bool { return project == name })
	} else if !slices.Contains(excluded, name) {
		excluded = append(excluded, name)
		slices.Sort(excluded)
	}
	updater.Settings.ExcludedProjects = excluded
	if err := persistUpdaterLocked(); err != nil {
		updater.Settings.ExcludedProjects = previous
		return err
	}
	return nil
}

func recordUpdate(item updateItem) {
	updaterMu.Lock()
	defer updaterMu.Unlock()
	updater.History = append([]updateItem{item}, updater.History...)
	if len(updater.History) > 100 {
		updater.History = updater.History[:100]
	}
	_ = persistUpdaterLocked()
}

func checkProjectUpdate(name, yaml string, apply bool, delayMinutes int, jobID string) error {
	images := projectImages(yaml)
	now := time.Now().UTC()
	var candidates []struct {
		image, key string
		ready      bool
	}
	var failures []string
	for _, image := range images {
		result, err := imageUpdate(image)
		if err != nil {
			recordUpdate(updateItem{Project: name, Image: image, Status: "failed", Message: err.Error(), UpdatedAt: now})
			failures = append(failures, image+": "+err.Error())
			continue
		}
		available, _ := result["updateAvailable"].(bool)
		if !available {
			recordUpdate(updateItem{Project: name, Image: image, Status: "up-to-date", UpdatedAt: now})
			continue
		}
		remote, _ := result["remote"].(string)
		key := image + "@" + remote
		updaterMu.Lock()
		first, seen := updater.FirstSeen[key]
		if !seen {
			updater.FirstSeen[key] = now
			first = now
			_ = persistUpdaterLocked()
		}
		updaterMu.Unlock()
		ready := time.Since(first) >= time.Duration(delayMinutes)*time.Minute
		candidates = append(candidates, struct {
			image, key string
			ready      bool
		}{image, key, ready})
		if !apply {
			recordUpdate(updateItem{Project: name, Image: image, Status: "update-available", UpdateAvailable: true, UpdatedAt: now})
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("镜像检查失败: %s", strings.Join(failures, "; "))
	}
	if !apply || len(candidates) == 0 {
		return nil
	}
	for _, candidate := range candidates {
		if !candidate.ready {
			recordUpdate(updateItem{Project: name, Image: candidate.image, Status: "delayed", UpdateAvailable: true, Message: "新镜像仍在稳定等待期", UpdatedAt: now})
			return fmt.Errorf("镜像 %s 仍在稳定等待期", candidate.image)
		}
	}
	if err := runComposeProjectWithProgress(name, yaml, "update", func(step, output string) { appendJobLog(jobID, step, output) }); err != nil {
		return err
	}
	for _, candidate := range candidates {
		updaterMu.Lock()
		delete(updater.FirstSeen, candidate.key)
		_ = persistUpdaterLocked()
		updaterMu.Unlock()
		recordUpdate(updateItem{Project: name, Image: candidate.image, Status: "updated", UpdateAvailable: true, UpdatedAt: time.Now().UTC()})
	}
	return nil
}

func checkProjectUpdates(apply, automatic bool, jobID string) error {
	updaterRunMu.Lock()
	defer updaterRunMu.Unlock()
	projects, err := listProjects()
	if err != nil {
		return err
	}
	updaterMu.Lock()
	settings := updater.Settings
	updaterMu.Unlock()
	var failures []string
	for _, project := range projects {
		if project.ImportedOnly || (automatic && slices.Contains(settings.ExcludedProjects, project.Name)) {
			continue
		}
		if err := checkProjectUpdate(project.Name, project.YAML, apply, settings.DelayMinutes, jobID); err != nil {
			failures = append(failures, project.Name+": "+err.Error())
		}
	}
	updaterMu.Lock()
	now := time.Now().UTC()
	updater.LastCheck = &now
	if apply {
		updater.LastRun = &now
	}
	_ = persistUpdaterLocked()
	updaterMu.Unlock()
	if len(failures) > 0 {
		return fmt.Errorf("部分镜像检查或更新失败: %s", strings.Join(failures, "; "))
	}
	return nil
}

func startUpdaterJob(apply, automatic bool) *job {
	updaterMu.Lock()
	if updaterRunning {
		updaterMu.Unlock()
		return nil
	}
	updaterRunning = true
	updaterMu.Unlock()
	kind := "updater-check"
	if apply {
		kind = "updater-run"
	}
	item, err := newJob(kind, "")
	if err != nil {
		updaterMu.Lock()
		updaterRunning = false
		updaterMu.Unlock()
		return nil
	}
	go func() {
		defer func() { updaterMu.Lock(); updaterRunning = false; updaterMu.Unlock() }()
		updateJob(item.ID, "running", "正在检查已保存的 Compose 项目", nil)
		if err := checkProjectUpdates(apply, automatic, item.ID); err != nil {
			updateJob(item.ID, "failed", "更新任务部分失败", err)
			return
		}
		if automatic {
			updateJob(item.ID, "succeeded", "自动更新检查完成", nil)
		} else {
			updateJob(item.ID, "succeeded", "检查与更新完成", nil)
		}
	}()
	return item
}

type automationTask struct {
	enabled  bool
	interval time.Duration
	lastRun  *time.Time
	run      func()
}

func automationTaskDue(task automationTask, now time.Time) bool {
	return task.enabled && (task.lastRun == nil || now.Sub(*task.lastRun) >= task.interval)
}

func runAutomationScheduler() {
	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			now := time.Now()
			automationMu.Lock()
			due := make([]string, 0)
			for _, task := range automation.Tasks {
				lastRun := task.LastAttempt
				if lastRun == nil {
					lastRun = task.LastRun
				}
				plan := automationTask{enabled: task.Enabled, interval: time.Duration(task.IntervalMinutes) * time.Minute, lastRun: lastRun}
				if automationTaskDue(plan, now) {
					due = append(due, task.ID)
				}
			}
			automationMu.Unlock()
			for _, id := range due {
				startScheduledTask(id)
			}
		}
	}()
}
