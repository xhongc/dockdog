package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

func importComposeProject(req composeRequest) (project, int, error) {
	if !validProjectName(req.Name) {
		return project{}, http.StatusBadRequest, fmt.Errorf("项目名称无效")
	}
	unlock := lockComposeProject(req.Name)
	defer unlock()
	exists, err := managedProjectExists(req.Name)
	if err != nil {
		return project{}, http.StatusInternalServerError, err
	}
	if exists {
		return project{}, http.StatusConflict, fmt.Errorf("项目 %s 已存在", req.Name)
	}
	if _, err := normalizeComposeYAML(req.Name, req.YAML, req.Environment, req.Override); err != nil {
		return project{}, http.StatusBadRequest, err
	}
	db, err := database()
	if err != nil {
		return project{}, http.StatusInternalServerError, err
	}
	now := time.Now().UTC()
	result, err := db.Exec(`INSERT INTO projects(name,yaml,environment,override_yaml,updated_at,imported_only)
		VALUES(?,?,?,?,?,1) ON CONFLICT(name) DO NOTHING`, req.Name, req.YAML, req.Environment, req.Override, now.UnixNano())
	if err != nil {
		return project{}, http.StatusInternalServerError, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return project{}, http.StatusInternalServerError, err
	}
	if count == 0 {
		return project{}, http.StatusConflict, fmt.Errorf("项目 %s 已存在", req.Name)
	}
	return project{Name: req.Name, YAML: redactYAML(req.YAML), UpdatedAt: now, ImportedOnly: true}, http.StatusCreated, nil
}

func deleteImportedComposeProject(name string) (int, error) {
	if !validProjectName(name) {
		return http.StatusBadRequest, fmt.Errorf("项目名称无效")
	}
	unlock := lockComposeProject(name)
	defer unlock()
	db, err := database()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	result, err := db.Exec(`DELETE FROM projects WHERE name=? AND imported_only=1`, name)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	if count == 0 {
		exists, err := managedProjectExists(name)
		if err != nil {
			return http.StatusInternalServerError, err
		}
		if exists {
			return http.StatusConflict, fmt.Errorf("只能通过此操作删除尚未部署的项目")
		}
		return http.StatusNotFound, fmt.Errorf("项目不存在: %s", name)
	}
	return http.StatusOK, nil
}

func previousDeployedYAML(name string) (string, error) {
	db, err := database()
	if err != nil {
		return "", err
	}
	var yaml string
	err = db.QueryRow(`SELECT CASE WHEN imported_only=0 THEN yaml ELSE '' END FROM projects WHERE name=?`, name).Scan(&yaml)
	return yaml, err
}

// beginComposeDeployment validates a Compose request, creates a deployment job
// and starts it in the background. Both the HTTP API and the deploy_project
// agent tool use this single entry point so their safety checks cannot drift.
func beginComposeDeployment(req composeRequest) (int, map[string]any) {
	result, err := buildComposePreflight(req.Name, req.YAML, req.Environment, req.Override)
	if err != nil {
		return http.StatusBadRequest, map[string]any{"error": err.Error()}
	}
	if req.EnforceSafety && len(result.SafetyIssues) > 0 {
		return http.StatusUnprocessableEntity, map[string]any{
			"error":        "配置包含高风险设置，服务端拒绝通过 Agent 部署；请让用户在 Compose 编辑器中手动检查并部署: " + strings.Join(result.SafetyIssues, "; "),
			"safetyIssues": result.SafetyIssues,
		}
	}
	if len(result.PortConflicts) > 0 {
		return http.StatusConflict, map[string]any{"error": "端口已被占用: " + strings.Join(result.PortConflicts, ", ")}
	}
	name := req.Name
	if result.RequiresConfirmation && !req.Confirm {
		return http.StatusConflict, map[string]any{"error": "部署需要确认挂载路径或替换现有项目", "requiresConfirmation": true}
	}
	if result.ProjectExists && !req.Replace {
		return http.StatusConflict, map[string]any{"error": "替换现有项目需要明确确认", "requiresConfirmation": true}
	}
	item, err := newJob("compose-deploy", name)
	if err != nil {
		return http.StatusInternalServerError, map[string]any{"error": "创建部署任务失败: " + err.Error()}
	}
	ctx, cancel := context.WithCancel(context.Background())
	deployCancels.Store(item.ID, cancel)
	go func() {
		defer cancel()
		defer deployCancels.Delete(item.ID)
		unlock := lockComposeProject(name)
		defer unlock()
		if ctx.Err() != nil {
			_ = updateJob(item.ID, "failed", "部署已取消", context.Canceled)
			return
		}
		projectExists, err := managedProjectExists(name)
		if err != nil {
			_ = updateJob(item.ID, "failed", "读取项目状态失败", err)
			return
		}
		if projectExists && !req.Replace {
			_ = updateJob(item.ID, "failed", "项目已存在，需要确认替换", fmt.Errorf("替换现有项目需要明确确认"))
			return
		}
		if result.ProjectExists && !projectExists {
			_ = updateJob(item.ID, "failed", "项目已删除", fmt.Errorf("部署前项目已被删除"))
			return
		}
		previousYAML := ""
		if projectExists {
			previousYAML, err = previousDeployedYAML(name)
			if err != nil {
				_ = updateJob(item.ID, "failed", "读取原项目配置失败", err)
				return
			}
		}
		if err := updateJob(item.ID, "running", "校验并启动 Compose", nil); err != nil {
			log.Printf("deployment %s: could not persist running state: %v", item.ID, err)
			return
		}
		var logErr error
		var progressMu sync.Mutex
		progress := func(step, output string) {
			progressMu.Lock()
			defer progressMu.Unlock()
			if logErr == nil {
				logErr = appendJobLog(item.ID, step, output)
				if logErr != nil {
					cancel()
				}
			}
		}
		runErr := runComposeProjectUnlockedContext(ctx, name, req.YAML, "deploy", progress, req.Environment, req.Override)
		progressMu.Lock()
		if logErr != nil {
			runErr = fmt.Errorf("保存部署日志失败: %w", logErr)
		}
		progressMu.Unlock()
		if runErr != nil {
			err = restoreComposeRuntime(name, req.YAML, previousYAML, previousYAML != "", runErr, req.Environment, req.Override)
			if persistErr := updateJob(item.ID, "failed", "部署失败", err); persistErr != nil {
				log.Printf("deployment %s: could not persist failure: %v", item.ID, persistErr)
			}
			return
		}
		if err := ctx.Err(); err != nil {
			_ = updateJob(item.ID, "failed", "部署已取消", restoreComposeRuntime(name, req.YAML, previousYAML, previousYAML != "", err, req.Environment, req.Override))
			return
		}
		if err := updateJob(item.ID, "running", "保存项目配置", nil); err != nil {
			failure := restoreComposeRuntime(name, req.YAML, previousYAML, previousYAML != "", err, req.Environment, req.Override)
			if persistErr := updateJob(item.ID, "failed", "保存任务状态失败", failure); persistErr != nil {
				log.Printf("deployment %s: could not persist failure: %v", item.ID, persistErr)
			}
			return
		}
		if err := ctx.Err(); err != nil {
			_ = updateJob(item.ID, "failed", "部署已取消", restoreComposeRuntime(name, req.YAML, previousYAML, previousYAML != "", err, req.Environment, req.Override))
			return
		}
		if err := finishDeployment(item.ID, name, req.YAML, req.Environment, req.Override); err != nil {
			failure := restoreComposeRuntime(name, req.YAML, previousYAML, previousYAML != "", err, req.Environment, req.Override)
			if persistErr := updateJob(item.ID, "failed", "项目保存失败", failure); persistErr != nil {
				log.Printf("deployment %s: could not persist failure: %v", item.ID, persistErr)
			}
			return
		}
	}()
	return http.StatusAccepted, map[string]any{"id": item.ID, "jobId": item.ID, "project": name, "status": item.Status}
}

// removeComposeProject stops and removes every container of a managed Compose
// project (docker compose down --remove-orphans), then deletes the project's
// saved configuration and the files Dockdog wrote for it. Host bind-mount
// directories are never touched; named and anonymous volumes declared in the
// Compose file are only removed when removeVolumes is true.
func removeComposeProject(name string, removeVolumes bool) error {
	if !validProjectName(name) {
		return fmt.Errorf("项目名称无效")
	}
	yaml, err := projectYAML(name)
	if err != nil {
		return err
	}
	environment, override, err := projectComposeConfig(name)
	if err != nil {
		return err
	}
	unlock := lockComposeProject(name)
	defer unlock()
	dir, err := ensureComposeProjectDir(name)
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "compose.yml")
	overrideFile := filepath.Join(dir, "compose.override.yml")
	if err := writeOptionalProjectFile(filepath.Join(dir, ".env"), environment); err != nil {
		return err
	}
	if err := writeOptionalProjectFile(overrideFile, override); err != nil {
		return err
	}
	if err := writeFileAtomic(file, []byte(yaml), 0600); err != nil {
		return err
	}
	args := []string{"compose", "-p", name, "--project-directory", dir, "-f", file}
	if override != "" {
		args = append(args, "-f", overrideFile)
	}
	args = append(args, "down", "--remove-orphans")
	if removeVolumes {
		args = append(args, "-v")
	}
	if _, err := dockerWithTimeout(180*time.Second, args...); err != nil {
		return fmt.Errorf("停止并移除项目 %s 的容器失败: %w", name, err)
	}
	projectMu.Lock()
	db, dbErr := database()
	if dbErr == nil {
		_, dbErr = db.Exec(`DELETE FROM projects WHERE name=?`, name)
	}
	projectMu.Unlock()
	if dbErr != nil {
		return fmt.Errorf("容器已移除，但删除项目记录失败: %w", dbErr)
	}
	// Remove only the files Dockdog wrote: the project directory may also hold
	// data from relative bind mounts, which must stay untouched.
	for _, path := range []string{file, overrideFile, filepath.Join(dir, ".env")} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("项目已卸载，但清理配置文件失败: %w", err)
		}
	}
	_ = os.Remove(dir) // only removes the directory when nothing else is in it
	return nil
}
