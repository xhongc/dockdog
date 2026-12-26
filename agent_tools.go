package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	agentlib "dockdog/internal/agent"
)

var containerRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func argMap(raw json.RawMessage) (map[string]any, error) {
	var args map[string]any
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, fmt.Errorf("工具参数不是有效对象")
	}
	if args == nil {
		args = map[string]any{}
	}
	return args, nil
}

func argString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

func argRawString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

func argInt(args map[string]any, key string, fallback int) int {
	switch value := args[key].(type) {
	case float64:
		return int(value)
	case json.Number:
		if parsed, err := value.Int64(); err == nil {
			return int(parsed)
		}
	}
	return fallback
}

func argBool(args map[string]any, key string) bool {
	value, _ := args[key].(bool)
	return value
}

func agentScheduledTask(raw json.RawMessage) (scheduledTask, error) {
	var task scheduledTask
	if err := json.Unmarshal(raw, &task); err != nil || !validScheduledTask(task) {
		return task, fmt.Errorf("任务设置无效：请检查名称、间隔和目标")
	}
	return task, nil
}

func resolveContainerRef(reference string) (string, error) {
	reference = strings.TrimSpace(reference)
	if !containerRefPattern.MatchString(reference) {
		return "", fmt.Errorf("容器 ID 或名称无效")
	}
	items, err := listContainers()
	if err != nil {
		return "", err
	}
	for _, item := range items {
		if item.ID == reference || item.Name == reference || (len(reference) >= 6 && strings.HasPrefix(item.ID, reference)) {
			return item.ID, nil
		}
	}
	return "", fmt.Errorf("未找到容器 %q", reference)
}

func tailText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	start := len(text) - limit
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	return "…[仅显示末尾]\n" + text[start:]
}

func agentTools() []agentlib.Tool {
	return []agentlib.Tool{
		{
			Name: "lookup_deployment_docs", Title: "联网查询部署资料",
			Description: "在 GitHub 搜索公开项目，或读取仓库的 README、部署文档及 Compose 示例。请核对仓库归属和版本，并引用来源链接。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"project": agentlib.BoundedStringProp("项目名称或 GitHub owner/repo", 1, 160),
				"ref":     agentlib.BoundedStringProp("仓库分支、标签或提交", 1, 200),
				"path":    agentlib.BoundedStringProp("仓库内文件路径，默认读取 README", 1, 240),
				"offset":  agentlib.IntProp("使用上次返回的 nextOffset 继续读取", 0, 262144),
			}, "project"),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				return lookupDeploymentDocs(ctx, deploymentDocsClient, argString(args, "project"), argString(args, "ref"), argString(args, "path"), argInt(args, "offset", 0))
			},
		},
		{
			Name: "system_status", Title: "系统状态",
			Description: "读取 Docker 引擎、容器数量、存储空间和已管理项目数量。开始排查或操作前先调用。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				info := systemInfo()
				containers, containerErr := listContainers()
				status := map[string]any{"containerCount": len(containers), "running": 0}
				if containerErr != nil {
					status["error"] = containerErr.Error()
				} else {
					for _, item := range containers {
						if item.State == "running" {
							status["running"] = status["running"].(int) + 1
						}
					}
				}
				count := 0
				if projects, err := listProjects(); err == nil {
					count = len(projects)
				}
				return map[string]any{"docker": info, "containers": status, "projects": map[string]any{"managed": count}, "storage": storageInfo()}, nil
			},
		},
		{
			Name: "list_containers", Title: "列出容器",
			Description: "列出容器及状态、镜像、端口和所属 Compose 项目。可按状态或关键字筛选。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"status": agentlib.StringProp("按状态筛选", "all", "running", "stopped"),
				"query":  agentlib.BoundedStringProp("在容器名称、镜像、状态中搜索的关键字", 1, 100),
			}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				filter := argString(args, "status")
				if filter == "" || filter == "all" {
					filter = "all"
				}
				query := strings.ToLower(argString(args, "query"))
				items, err := listContainers()
				if err != nil {
					return nil, err
				}
				result := make([]container, 0, len(items))
				for _, item := range items {
					if filter == "running" && item.State != "running" || filter == "stopped" && item.State == "running" {
						continue
					}
					if query != "" && !strings.Contains(strings.ToLower(item.Name+" "+item.Image+" "+item.Status+" "+item.Project), query) {
						continue
					}
					result = append(result, item)
				}
				total := len(result)
				if len(result) > 100 {
					result = result[:100]
				}
				return map[string]any{"total": total, "containers": result}, nil
			},
		},
		{
			Name: "get_container_details", Title: "查看容器详情",
			Description: "读取指定容器的状态、重启策略、挂载、网络和已脱敏的环境变量。容器可用 ID、名称或 ID 前缀指定。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"container": agentlib.BoundedStringProp("容器 ID、名称或 ID 前缀", 1, 128),
			}, "container"),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				id, err := resolveContainerRef(argString(args, "container"))
				if err != nil {
					return nil, err
				}
				return inspectContainer(id)
			},
		},
		{
			Name: "get_container_stats", Title: "查看容器资源用量",
			Description: "读取运行中容器的 CPU、内存用量和内存上限。省略容器时返回全部运行中容器的指标。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"container": agentlib.BoundedStringProp("容器 ID、名称或 ID 前缀", 1, 128),
			}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				if reference := argString(args, "container"); reference != "" {
					id, err := resolveContainerRef(reference)
					if err != nil {
						return nil, err
					}
					return containerStats(id)
				}
				return containerStats()
			},
		},
		{
			Name: "get_container_logs", Title: "读取容器日志",
			Description: "读取指定容器最近 N 行日志，用于定位启动失败或运行异常。日志较长时只返回末尾部分。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"container": agentlib.BoundedStringProp("容器 ID、名称或 ID 前缀", 1, 128),
				"tail":      agentlib.IntProp("读取最后多少行日志", 1, 500),
			}, "container"),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				id, err := resolveContainerRef(argString(args, "container"))
				if err != nil {
					return nil, err
				}
				tail := argInt(args, "tail", 200)
				if tail < 1 || tail > 500 {
					tail = 200
				}
				output, err := dockerWithTimeout(20*time.Second, "logs", "--tail", strconv.Itoa(tail), id)
				if err != nil {
					return nil, err
				}
				return map[string]any{"container": id, "tail": tail, "logs": tailText(string(output), 14000)}, nil
			},
		},
		{
			Name: "list_projects", Title: "列出 Compose 项目",
			Description: "列出 Dockdog 管理的 Compose 项目名称、更新时间与自动更新设置（不返回配置正文）。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				items, err := listProjects()
				if err != nil {
					return nil, err
				}
				type summary struct {
					Name       string    `json:"name"`
					UpdatedAt  time.Time `json:"updatedAt"`
					AutoUpdate bool      `json:"autoUpdate"`
				}
				result := make([]summary, 0, len(items))
				for _, item := range items {
					result = append(result, summary{Name: item.Name, UpdatedAt: item.UpdatedAt, AutoUpdate: item.AutoUpdate})
				}
				return map[string]any{"projects": result}, nil
			},
		},
		{
			Name: "get_project", Title: "查看 Compose 项目",
			Description: "读取已管理项目的 Compose、.env 和 override 配置。密码、Token 等敏感值会以 [已隐藏] 返回。修改项目时：不需要改动的变量保留并把值写成「变量名=DOCKDOG_SECRET_<变量名>」占位符（服务端会自动沿用已保存的值，用户无需重填）；需要设置新值的变量使用不同的占位符名（如 DOCKDOG_SECRET_<变量名>_NEW）让用户在审批卡片填写。不要把 [已隐藏] 直接写回部署。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"name": agentlib.BoundedStringProp("项目名称", 1, 63),
			}, "name"),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				name := argString(args, "name")
				yaml, err := projectYAML(name)
				if err != nil {
					return nil, err
				}
				environment, override, err := projectComposeConfig(name)
				if err != nil {
					return nil, err
				}
				autoUpdate := false
				if items, err := listProjects(); err == nil {
					for _, item := range items {
						if item.Name == name {
							autoUpdate = item.AutoUpdate
							break
						}
					}
				}
				return map[string]any{
					"name": name, "yaml": redactYAML(yaml), "environment": agentlib.RedactEnvText(environment),
					"override": redactYAML(override), "autoUpdate": autoUpdate, "redacted": true,
				}, nil
			},
		},
		{
			Name: "list_resources", Title: "列出 Docker 资源",
			Description: "列出镜像、数据卷或网络，用于盘点资源。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"kind": agentlib.StringProp("资源类型", "images", "volumes", "networks"),
			}, "kind"),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				switch argString(args, "kind") {
				case "images":
					out, err := docker("images", "--format", "{{json .}}")
					if err != nil {
						return nil, err
					}
					items, err := parseJSONLines[imageResource](out)
					return map[string]any{"kind": "images", "items": items}, err
				case "volumes":
					out, err := docker("volume", "ls", "--format", "{{json .}}")
					if err != nil {
						return nil, err
					}
					items, err := parseJSONLines[volumeResource](out)
					return map[string]any{"kind": "volumes", "items": items}, err
				case "networks":
					out, err := docker("network", "ls", "--format", "{{json .}}")
					if err != nil {
						return nil, err
					}
					items, err := parseJSONLines[networkResource](out)
					return map[string]any{"kind": "networks", "items": items}, err
				default:
					return nil, fmt.Errorf("kind 必须是 images、volumes 或 networks")
				}
			},
		},
		{
			Name: "get_resource_details", Title: "查看 Docker 资源详情",
			Description: "查看镜像架构和大小、数据卷关联的容器，或网络连接的容器和子网。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"kind":      agentlib.StringProp("资源类型", "images", "volumes", "networks"),
				"reference": agentlib.BoundedStringProp("镜像标识、数据卷名称或网络标识", 1, 256),
			}, "kind", "reference"),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				reference := argString(args, "reference")
				switch argString(args, "kind") {
				case "images":
					details, err := inspectImage(reference)
					details.Labels = nil
					return details, err
				case "volumes":
					details, err := inspectVolume(reference)
					details.Labels = nil
					return details, err
				case "networks":
					details, err := inspectNetwork(reference)
					details.Labels = nil
					return details, err
				default:
					return nil, fmt.Errorf("kind 必须是 images、volumes 或 networks")
				}
			},
		},
		{
			Name: "list_backups", Title: "查询备份记录",
			Description: "按备份目标或 Compose 项目查询备份记录。项目筛选匹配项目现有容器挂载的命名卷和目录。返回最近记录，不验证归档内容。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"target":  agentlib.BoundedStringProp("数据卷名称或备份目录", 1, 4096),
				"project": agentlib.BoundedStringProp("Compose 项目名称", 1, 63),
				"limit":   agentlib.IntProp("最多返回多少条记录，默认 20", 1, 100),
			}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				target := argString(args, "target")
				project := argString(args, "project")
				limit := argInt(args, "limit", 20)
				mounts := map[string]bool{}
				if project != "" {
					if !validProjectName(project) {
						return nil, fmt.Errorf("项目名称无效")
					}
					containers, err := listContainers()
					if err != nil {
						return nil, err
					}
					for _, container := range containers {
						if container.Project != project {
							continue
						}
						details, err := inspectContainer(container.ID)
						if err != nil {
							return nil, err
						}
						for _, mount := range details.Mounts {
							switch mount["Type"] {
							case "volume":
								if name, ok := mount["Name"].(string); ok {
									mounts[name] = true
								}
							case "bind":
								if source, ok := mount["Source"].(string); ok {
									mounts[source] = true
								}
							}
						}
					}
				}
				items, err := listVolumeBackups()
				if err != nil {
					return nil, err
				}
				result := make([]volumeBackup, 0, limit)
				for _, item := range items {
					if (target != "" && item.Volume != target) || (project != "" && !mounts[item.Volume]) {
						continue
					}
					result = append(result, item)
					if len(result) == limit {
						break
					}
				}
				return map[string]any{"backups": result}, nil
			},
		},
		{
			Name: "list_ports", Title: "查看端口占用",
			Description: "读取端口占用、预约和备注，部署前可用于选择可用端口。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				state, err := loadPortManagerState()
				if err != nil {
					return nil, err
				}
				items, err := listManagedPorts(state)
				if err != nil {
					return nil, err
				}
				total := len(items)
				if len(items) > 200 {
					items = items[:200]
				}
				return map[string]any{"start": state.Start, "end": state.End, "total": total, "ports": items}, nil
			},
		},
		{
			Name: "list_launcher_apps", Title: "查询已发布应用",
			Description: "列出服务端已发布的导航应用及其 ID。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				apps, err := publishedApps()
				return map[string]any{"apps": apps}, err
			},
		},
		{
			Name: "update_launcher_app", Title: "修改已发布应用",
			Description: "按 ID 修改名称、地址或分组，只填写需要修改的字段。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{
				"id":    agentlib.BoundedStringProp("发布记录 ID", 1, 128),
				"name":  agentlib.BoundedStringProp("名称", 1, 60),
				"url":   agentlib.BoundedStringProp("HTTP(S) 地址", 1, 2048),
				"group": agentlib.BoundedStringProp("分组", 1, 40),
			}, "id"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return changeLauncherFromArgs(raw, true, false)
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return changeLauncherFromArgs(raw, false, false)
			},
		},
		{
			Name: "delete_launcher_app", Title: "删除已发布应用",
			Description: "按 ID 删除导航入口。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{"id": agentlib.BoundedStringProp("发布记录 ID", 1, 128)}, "id"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return changeLauncherFromArgs(raw, true, true)
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return changeLauncherFromArgs(raw, false, true)
			},
		},
		{
			Name: "publish_launcher_app", Title: "发布到应用导航",
			Description: "将可访问的 Web 应用地址发布到应用导航。部署后可使用部署结果的 accessUrls。发布需用户审批。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{
				"name":  agentlib.BoundedStringProp("应用显示名称", 1, 60),
				"url":   agentlib.BoundedStringProp("应用的 HTTP(S) 地址", 1, 2048),
				"group": agentlib.BoundedStringProp("应用分组，默认常用应用", 1, 40),
			}, "name", "url"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				return launcherAppFromArgs(args)
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				app, err := launcherAppFromArgs(args)
				if err != nil {
					return nil, err
				}
				return publishLauncherApp(app)
			},
		},
		{
			Name: "create_automation_task", Title: "创建自动化任务",
			Description: "创建定时镜像更新、容器重启、卷备份或目录备份任务。启用后由调度器执行，首次可能在下一次调度时运行。需要审批。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{
				"name":            agentlib.BoundedStringProp("任务名称", 1, 80),
				"type":            agentlib.StringProp("任务类型", "image-update", "container-restart", "volume-backup", "directory-backup"),
				"targets":         map[string]any{"type": "array", "minItems": 1, "maxItems": 25, "items": agentlib.BoundedStringProp("项目名、容器名或 ID、卷名或绝对目录", 1, 4096)},
				"enabled":         agentlib.BoolProp("是否立即启用调度"),
				"intervalMinutes": agentlib.IntProp("执行间隔（分钟）", 15, 10080),
				"delayMinutes":    agentlib.IntProp("镜像更新延迟（分钟）", 0, 10080),
				"retentionCount":  agentlib.IntProp("备份保留份数，超出将清理旧备份", 1, 100),
			}, "name", "type", "targets", "enabled", "intervalMinutes"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				task, err := agentScheduledTask(raw)
				if err != nil {
					return nil, err
				}
				return task, validateScheduledTargets(task)
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				task, err := agentScheduledTask(raw)
				if err != nil {
					return nil, err
				}
				return saveScheduledTask(task)
			},
		},
		{
			Name: "update_automation_task", Title: "修改自动化任务",
			Description: "按 ID 修改现有计划任务，只填写需要变更的字段。设置 enabled=false 可暂停任务。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{
				"id":              agentlib.BoundedStringProp("任务 ID", 1, 128),
				"name":            agentlib.BoundedStringProp("任务名称", 1, 80),
				"targets":         map[string]any{"type": "array", "minItems": 1, "maxItems": 25, "items": agentlib.BoundedStringProp("任务目标", 1, 4096)},
				"enabled":         agentlib.BoolProp("是否启用"),
				"intervalMinutes": agentlib.IntProp("执行间隔（分钟）", 15, 10080),
				"delayMinutes":    agentlib.IntProp("更新延迟（分钟）", 0, 10080),
				"retentionCount":  agentlib.IntProp("保留份数，0 表示不自动清理", 0, 100),
			}, "id"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return changeAutomationFromArgs(raw, true, false)
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return changeAutomationFromArgs(raw, false, false)
			},
		},
		{
			Name: "delete_automation_task", Title: "删除自动化任务",
			Description: "按 ID 删除计划任务，保留已创建的备份。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{"id": agentlib.BoundedStringProp("任务 ID", 1, 128)}, "id"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return changeAutomationFromArgs(raw, true, true)
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return changeAutomationFromArgs(raw, false, true)
			},
		},
		{
			Name: "set_project_auto_update", Title: "设置项目自动更新",
			Description: "设置项目是否参与全局自动更新。若用户需要独立执行间隔，可创建镜像更新自动化任务。需要审批。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{
				"name":    agentlib.BoundedStringProp("Compose 项目名称", 1, 63),
				"enabled": agentlib.BoolProp("是否参与全局自动更新"),
			}, "name", "enabled"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				_, err := projectYAML(argString(args, "name"))
				return args, err
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				return args, setProjectAutoUpdate(argString(args, "name"), argBool(args, "enabled"))
			},
		},
		{
			Name: "list_automation", Title: "列出自动化任务",
			Description: "列出定时镜像更新、容器重启、备份等自动化任务及其启用状态。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				return map[string]any{"tasks": automationSnapshot().Tasks}, nil
			},
		},
		{
			Name: "list_jobs", Title: "列出近期任务",
			Description: "按项目或状态查找近期任务，例如 Compose 部署、镜像拉取和自动更新。使用返回的 id 调用 get_job 查看详情和日志。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"project": agentlib.BoundedStringProp("项目名称，精确匹配", 1, 63),
				"status":  agentlib.StringProp("任务状态", "queued", "running", "succeeded", "failed"),
				"limit":   agentlib.IntProp("最多返回多少条记录，默认 20", 1, 100),
			}),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				db, err := database()
				if err != nil {
					return nil, err
				}
				rows, err := db.QueryContext(ctx, `SELECT id,kind,project,status,step,created_at,updated_at FROM jobs
					WHERE (?1 = '' OR project = ?1) AND (?2 = '' OR status = ?2)
					ORDER BY updated_at DESC, id DESC LIMIT ?3`, argString(args, "project"), argString(args, "status"), argInt(args, "limit", 20))
				if err != nil {
					return nil, err
				}
				defer rows.Close()
				items := []job{}
				for rows.Next() {
					var item job
					var createdAt, updatedAt int64
					if err := rows.Scan(&item.ID, &item.Kind, &item.Project, &item.Status, &item.Step, &createdAt, &updatedAt); err != nil {
						return nil, err
					}
					item.CreatedAt, item.UpdatedAt = time.Unix(0, createdAt).UTC(), time.Unix(0, updatedAt).UTC()
					items = append(items, item)
				}
				return map[string]any{"jobs": items}, rows.Err()
			},
		},
		{
			Name: "get_job", Title: "查询任务进度",
			Description: "按任务 ID 查询镜像拉取、Compose 部署等异步任务的状态、步骤和日志；已完成的 Compose 部署任务还会返回访问地址 accessUrls。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"jobId": agentlib.BoundedStringProp("任务 ID", 4, 128),
			}, "jobId"),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				item, ok := getJob(argString(args, "jobId"))
				if !ok {
					return nil, fmt.Errorf("任务不存在或已过期")
				}
				result := map[string]any{
					"id": item.ID, "kind": item.Kind, "project": item.Project, "status": item.Status, "step": item.Step,
					"logs": tailText(item.Logs, 8000), "createdAt": item.CreatedAt, "updatedAt": item.UpdatedAt,
				}
				if item.Error != "" {
					result["error"] = item.Error
				}
				if item.Status == "succeeded" && item.Project != "" {
					if urls := projectAccessURLs(item.Project, ctx); len(urls) > 0 {
						result["accessUrls"] = urls
					}
				}
				return result, nil
			},
		},
		{
			Name: "preflight_compose", Title: "预检 Compose 配置",
			Description: "校验 Compose、.env 与 override，检查端口冲突、宿主机目录挂载，以及会被服务端拒绝的高风险设置（safetyIssues：privileged、host 网络/命名空间、危险 cap_add/security_opt、设备映射、挂载容器运行时套接字）。部署前必须调用，不修改系统。",
			Risk:        agentlib.RiskLow, Scope: agentlib.ScopeRead,
			Parameters: agentlib.Object(map[string]any{
				"name":        agentlib.BoundedStringProp("项目名称，小写字母、数字、连字符或下划线", 1, 63),
				"yaml":        agentlib.BoundedStringProp("完整 Compose YAML", 1, 1000000),
				"environment": agentlib.BoundedStringProp("可选 .env 内容", 0, 1000000),
				"override":    agentlib.BoundedStringProp("可选 compose.override.yml 内容", 0, 500000),
			}, "name", "yaml"),
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				request, err := composeRequestFromArgs(raw)
				if err != nil {
					return nil, err
				}
				result, err := buildComposePreflight(request.Name, request.YAML, request.Environment, request.Override)
				if err != nil {
					return nil, err
				}
				return map[string]any{
					"name": request.Name, "preflight": result,
					"accessUrls": composeAccessURLs(request.Name, request.YAML, request.Environment, request.Override, ctx),
				}, nil
			},
		},
		{
			Name: "deploy_project", Title: "部署 Compose 项目",
			Description: "启动一个新的 Compose 部署任务并等待其完成（默认最多 180 秒）：成功时返回部署状态和访问地址 accessUrls，失败时返回失败原因和日志末尾；若仍在进行会返回 pending:true 与 jobId，可稍后用 get_job 查询。若项目已存在，需要把 replace 设为 true。服务端会直接拒绝 privileged、host 网络/命名空间、危险 cap_add（如 ALL、SYS_ADMIN、SYS_PTRACE）、关闭安全隔离的 security_opt、设备映射和挂载容器运行时套接字等高风险配置（返回 error 和 safetyIssues），遇到这类需求请告知用户改用 Compose 编辑器手动部署。此操作会暂停并等待用户审批。不要提交真实密码，在需要密码或密钥的位置写 DOCKDOG_SECRET_<大写名称> 占位符，用户在审批卡片中填写，你永远看不到真实值。更新已有项目（replace 为 true）时，如果某个已有变量不需要改值，在 .env 中写「变量名=DOCKDOG_SECRET_<变量名>」，服务端会自动沿用该项目当前保存的值，用户无需重新填写；要更换或新增密钥时使用不同的占位符名（例如 DOCKDOG_SECRET_<变量名>_NEW）。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeDeploy,
			Parameters: agentlib.Object(map[string]any{
				"name":        agentlib.BoundedStringProp("项目名称，小写字母、数字、连字符或下划线", 1, 63),
				"yaml":        agentlib.BoundedStringProp("完整 Compose YAML", 1, 1000000),
				"environment": agentlib.BoundedStringProp("可选 .env 内容", 0, 1000000),
				"override":    agentlib.BoundedStringProp("可选 compose.override.yml 内容", 0, 500000),
				"replace":     agentlib.BoolProp("项目已存在时是否替换"),
			}, "name", "yaml"),
			ReuseSecrets: reuseDeploySecrets,
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				request, err := composeRequestFromArgs(raw)
				if err != nil {
					return nil, err
				}
				result, err := buildComposePreflight(request.Name, request.YAML, request.Environment, request.Override)
				if err != nil {
					return nil, err
				}
				if len(result.SafetyIssues) > 0 {
					return nil, fmt.Errorf("配置包含 Agent 不允许部署的高风险设置: %s。请修改 Compose 去掉这些设置后重试；如果用户确实需要，请告知用户在 Compose 编辑器中手动部署", strings.Join(result.SafetyIssues, "; "))
				}
				if len(result.PortConflicts) > 0 {
					return nil, fmt.Errorf("端口已被占用: %s", strings.Join(result.PortConflicts, ", "))
				}
				if result.ProjectExists && !request.Replace {
					return nil, fmt.Errorf("项目 %s 已存在；如确认替换，请把 replace 设为 true 后重试", request.Name)
				}
				return map[string]any{
					"name": request.Name, "projectExists": result.ProjectExists, "replace": request.Replace,
					"valid": result.Valid, "bindMounts": result.BindMounts, "portConflicts": result.PortConflicts,
					"accessUrls": composeAccessURLs(request.Name, request.YAML, request.Environment, request.Override, ctx),
				}, nil
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				request, err := composeRequestFromArgs(raw)
				if err != nil {
					return nil, err
				}
				request.Confirm = true
				status, body := beginComposeDeployment(request)
				if status != 202 {
					message, _ := body["error"].(string)
					if message == "" {
						message = "创建部署任务失败"
					}
					return nil, fmt.Errorf("%s", message)
				}
				jobID, _ := body["jobId"].(string)
				accessURLs := composeAccessURLs(request.Name, request.YAML, request.Environment, request.Override, ctx)
				waitSeconds := deploymentWaitSeconds()
				finished, err := waitForDeployment(ctx, jobID, time.Duration(waitSeconds)*time.Second)
				if err != nil {
					return map[string]any{
						"pending": true, "jobId": jobID, "project": request.Name,
						"message": fmt.Sprintf("部署任务已创建，但等待结果时出错（%v）。稍后可用 get_job 查询任务 %s，或到 Compose 项目页查看。", err, jobID),
					}, nil
				}
				switch finished.Status {
				case "succeeded":
					result := map[string]any{
						"ok": true, "jobId": jobID, "project": request.Name, "status": finished.Status,
						"step": finished.Step, "accessUrls": accessURLs,
					}
					if len(accessURLs) == 0 {
						result["note"] = "该配置没有发布固定的宿主机端口，无法推导访问地址。"
					}
					return result, nil
				case "failed":
					reason := strings.TrimSpace(finished.Error)
					if reason == "" {
						reason = "部署任务失败"
					}
					if logs := strings.TrimSpace(tailText(finished.Logs, 1500)); logs != "" {
						return nil, fmt.Errorf("部署失败（%s）: %s\n日志末尾:\n%s", request.Name, reason, logs)
					}
					return nil, fmt.Errorf("部署失败（%s）: %s", request.Name, reason)
				default:
					return map[string]any{
						"pending": true, "jobId": jobID, "project": request.Name, "status": finished.Status,
						"step": finished.Step, "logs": tailText(finished.Logs, 1500), "accessUrls": accessURLs,
						"message": fmt.Sprintf("部署仍在进行（当前步骤：%s），已等待 %d 秒。稍后可用 get_job 查询任务 %s，或到 Compose 项目页查看；不要把部署描述为已完成。", finished.Step, waitSeconds, jobID),
					}, nil
				}
			},
		},
		{
			Name: "manage_project", Title: "操作 Compose 项目",
			Description: "启动、停止、重启、更新或回滚一个已管理的 Compose 项目。此操作会暂停并等待用户审批。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{
				"name":   agentlib.BoundedStringProp("项目名称", 1, 63),
				"action": agentlib.StringProp("操作", "start", "stop", "restart", "update", "rollback"),
			}, "name", "action"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				name, action := argString(args, "name"), argString(args, "action")
				if _, err := projectYAML(name); err != nil {
					return nil, err
				}
				return map[string]any{"name": name, "action": action, "impact": projectActionImpact(name, action)}, nil
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				name, action := argString(args, "name"), argString(args, "action")
				if _, err := performProjectAction(name, action); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "name": name, "action": action}, nil
			},
		},
		{
			Name: "remove_project", Title: "卸载 Compose 项目",
			Description: "停止并删除一个已管理项目的全部容器（docker compose down --remove-orphans），并删除 Dockdog 中保存的项目配置；宿主机目录挂载永远保留。removeVolumes 为 true 时同时删除 Compose 配置声明的命名卷和容器匿名卷（卷内数据不可恢复）；默认 false，只删除容器和项目配置、保留所有卷。此操作会暂停并等待用户审批；审批前请在预览里向用户说明会影响哪些容器和数据卷。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{
				"name":          agentlib.BoundedStringProp("项目名称", 1, 63),
				"removeVolumes": agentlib.BoolProp("是否同时删除 Compose 声明的命名卷和匿名卷（数据不可恢复）；默认 false，只删除容器和项目配置"),
			}, "name"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				name, removeVolumes := argString(args, "name"), argBool(args, "removeVolumes")
				yaml, err := projectYAML(name)
				if err != nil {
					return nil, err
				}
				preview := map[string]any{"name": name, "removeVolumes": removeVolumes, "impact": projectRemoveImpact(name, removeVolumes)}
				if environment, override, configErr := projectComposeConfig(name); configErr == nil {
					if normalized, normErr := normalizeComposeYAML(name, yaml, environment, override); normErr == nil {
						var config struct {
							Volumes map[string]json.RawMessage `json:"volumes"`
						}
						if json.Unmarshal(normalized, &config) == nil && len(config.Volumes) > 0 {
							volumes := make([]string, 0, len(config.Volumes))
							for volume := range config.Volumes {
								volumes = append(volumes, volume)
							}
							slices.Sort(volumes)
							preview["declaredVolumes"] = volumes
						}
					}
				}
				return preview, nil
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				name, removeVolumes := argString(args, "name"), argBool(args, "removeVolumes")
				if err := removeComposeProject(name, removeVolumes); err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "name": name, "removed": true, "removeVolumes": removeVolumes}, nil
			},
		},
		{
			Name: "manage_container", Title: "操作容器",
			Description: "启动、停止、重启、暂停、继续、强制终止或删除容器。删除容器不会删除挂载目录或数据卷。此操作会暂停并等待用户审批。",
			Risk:        agentlib.RiskHigh, Scope: agentlib.ScopeOperate,
			Parameters: agentlib.Object(map[string]any{
				"container": agentlib.BoundedStringProp("容器 ID、名称或 ID 前缀", 1, 128),
				"action":    agentlib.StringProp("操作", "start", "stop", "restart", "pause", "unpause", "kill", "remove"),
			}, "container", "action"),
			Inspect: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				id, err := resolveContainerRef(argString(args, "container"))
				if err != nil {
					return nil, err
				}
				details, err := inspectContainer(id)
				if err != nil {
					return nil, err
				}
				return map[string]any{"container": id, "name": details.Name, "image": details.Image, "status": details.Status, "action": argString(args, "action")}, nil
			},
			Handler: func(ctx context.Context, raw json.RawMessage) (any, error) {
				args, _ := argMap(raw)
				id, err := resolveContainerRef(argString(args, "container"))
				if err != nil {
					return nil, err
				}
				action := argString(args, "action")
				if action == "remove" {
					_, err = dockerWithTimeout(60*time.Second, "rm", "-f", id)
				} else {
					_, err = dockerWithTimeout(60*time.Second, action, id)
				}
				if err != nil {
					return nil, err
				}
				return map[string]any{"ok": true, "container": id, "action": action}, nil
			},
		},
	}
}

func composeRequestFromArgs(raw json.RawMessage) (composeRequest, error) {
	args, err := argMap(raw)
	if err != nil {
		return composeRequest{}, err
	}
	request := composeRequest{
		Name: argString(args, "name"), YAML: argRawString(args, "yaml"),
		Environment: argRawString(args, "environment"), Override: argRawString(args, "override"),
		Replace: argBool(args, "replace"), Confirm: true, EnforceSafety: true,
	}
	if !validProjectName(request.Name) {
		return composeRequest{}, fmt.Errorf("项目名称无效：只能使用小写字母、数字、连字符和下划线")
	}
	if strings.TrimSpace(request.YAML) == "" {
		return composeRequest{}, fmt.Errorf("Compose YAML 不能为空")
	}
	return request, nil
}

var envKeyPattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// envTextValues parses simple KEY=VALUE lines from dotenv text, accepting an
// optional "export " prefix. Later lines win, like Docker Compose's .env.
func envTextValues(text string) map[string]string {
	values := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, found := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !found || key == "" {
			continue
		}
		values[key] = strings.TrimSpace(value)
	}
	return values
}

func unquoteEnvValue(value string) string {
	value = strings.TrimSpace(value)
	if len(value) >= 2 && (value[0] == '"' && value[len(value)-1] == '"' || value[0] == '\'' && value[len(value)-1] == '\'') {
		return value[1 : len(value)-1]
	}
	return value
}

// reuseDeploySecrets finds DOCKDOG_SECRET_* placeholders whose value is already
// stored for the project being replaced, so updating a project does not ask the
// user to re-enter unchanged credentials. A placeholder is reused only when the
// new .env assigns it to KEY with the placeholder named after that key
// (KEY=DOCKDOG_SECRET_<KEY>) and the saved .env of the same project defines KEY
// with a real value. Any other placeholder (KEY=DOCKDOG_SECRET_<KEY>_NEW, a new
// key, or a project that is not being replaced) still needs a value from the
// user at approval time. Returned values stay in runtime memory only.
func reuseDeploySecrets(_ context.Context, raw json.RawMessage) map[string]string {
	args, err := argMap(raw)
	if err != nil || !argBool(args, "replace") {
		return nil
	}
	name := argString(args, "name")
	if !validProjectName(name) {
		return nil
	}
	exists, err := managedProjectExists(name)
	if err != nil || !exists {
		return nil
	}
	existingEnv, _, err := projectComposeConfig(name)
	if err != nil || strings.TrimSpace(existingEnv) == "" {
		return nil
	}
	placeholders := agentlib.SecretPlaceholders(raw)
	if len(placeholders) == 0 {
		return nil
	}
	saved := envTextValues(existingEnv)
	candidates := map[string]map[string]bool{}
	for key, value := range envTextValues(argRawString(args, "environment")) {
		normalizedKey := strings.ToUpper(strings.TrimSpace(key))
		if !envKeyPattern.MatchString(normalizedKey) {
			continue
		}
		placeholder := "DOCKDOG_SECRET_" + normalizedKey
		if !agentlib.ValidSecretName(placeholder) || unquoteEnvValue(value) != placeholder || !slices.Contains(placeholders, placeholder) {
			continue
		}
		oldRaw, found := saved[key]
		if !found {
			oldRaw = saved[normalizedKey]
		}
		oldValue := unquoteEnvValue(oldRaw)
		if oldValue == "" || oldValue == "[已隐藏]" || strings.Contains(oldValue, "DOCKDOG_SECRET_") || strings.ContainsAny(oldValue, "\x00\r\n") {
			continue
		}
		if candidates[placeholder] == nil {
			candidates[placeholder] = map[string]bool{}
		}
		candidates[placeholder][oldValue] = true
	}
	result := map[string]string{}
	for placeholder, values := range candidates {
		if len(values) != 1 {
			continue
		}
		for value := range values {
			result[placeholder] = value
		}
	}
	return result
}

func projectRemoveImpact(name string, removeVolumes bool) string {
	impact := fmt.Sprintf("停止并删除项目 %s 的全部容器，并删除 Dockdog 中保存的项目配置；宿主机目录挂载不会被删除", name)
	if removeVolumes {
		return impact + "；同时删除 Compose 配置中声明的命名卷和容器匿名卷，卷内数据不可恢复"
	}
	return impact + "；Compose 声明的命名卷和容器匿名卷会保留"
}

func projectActionImpact(name, action string) string {
	switch action {
	case "start", "restart", "stop":
		return fmt.Sprintf("%s 项目 %s 的容器", map[string]string{"start": "启动", "restart": "重启", "stop": "停止"}[action], name)
	case "update":
		return fmt.Sprintf("拉取最新镜像并重建项目 %s 的容器", name)
	case "rollback":
		return fmt.Sprintf("交换项目 %s 的当前配置与上一版本并重新部署", name)
	default:
		return ""
	}
}

// performProjectAction mirrors the existing project action API and is shared by
// the agent tool. It keeps Dockdog's rollback compensation semantics.
func performProjectAction(name, action string) (int, error) {
	if !validProjectName(name) {
		return http.StatusBadRequest, fmt.Errorf("项目名称无效")
	}
	if action == "rollback" {
		if err := rollbackProject(name); err != nil {
			return http.StatusConflict, err
		}
		yaml, err := projectYAML(name)
		if err != nil {
			_ = rollbackProject(name)
			return http.StatusInternalServerError, err
		}
		if err := runComposeProject(name, yaml, "rollback"); err != nil {
			rollbackErr := rollbackProject(name)
			if rollbackErr == nil {
				if currentYAML, readErr := projectYAML(name); readErr == nil {
					rollbackErr = runComposeProject(name, currentYAML, "deploy")
				}
			}
			if rollbackErr != nil {
				return http.StatusInternalServerError, fmt.Errorf("回滚失败: %v；恢复当前版本失败: %v", err, rollbackErr)
			}
			return http.StatusInternalServerError, err
		}
		return http.StatusOK, nil
	}
	yaml, err := projectYAML(name)
	if err != nil {
		return http.StatusNotFound, err
	}
	if !slices.Contains([]string{"start", "stop", "restart", "update"}, action) {
		return http.StatusBadRequest, fmt.Errorf("不支持的项目操作")
	}
	if err := runComposeProject(name, yaml, action); err != nil {
		return http.StatusInternalServerError, err
	}
	return http.StatusOK, nil
}

// deploymentWaitSeconds is how long deploy_project waits for the deployment job
// before returning pending:true. DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS overrides the
// default and is clamped to 10–600 seconds.
func deploymentWaitSeconds() int {
	seconds := 180
	if raw := strings.TrimSpace(os.Getenv("DOCKDOG_AGENT_DEPLOY_WAIT_SECONDS")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil {
			seconds = min(max(parsed, 10), 600)
		}
	}
	return seconds
}

// urlHost resolves the host part used in access URLs: the hostname the caller
// used to reach Dockdog (without port), then the machine hostname, then "nas".
func urlHost(ctx context.Context) string {
	raw := ""
	if execution, ok := agentlib.ExecutionFromContext(ctx); ok {
		raw = strings.TrimSpace(execution.Host)
	}
	return urlHostFrom(raw)
}

// urlHostFrom normalizes a request Host value into the host part of a URL.
func urlHostFrom(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if name, err := os.Hostname(); err == nil {
			raw = strings.TrimSpace(name)
		}
	}
	if raw == "" {
		return "nas"
	}
	if host, _, err := net.SplitHostPort(raw); err == nil && host != "" {
		raw = host
	}
	raw = strings.Trim(raw, "[]")
	if raw == "" {
		return "nas"
	}
	if strings.Contains(raw, ":") {
		if net.ParseIP(raw) == nil {
			return "nas"
		}
		return "[" + raw + "]"
	}
	if strings.ContainsAny(raw, " /\\@?#\"'<>") {
		return "nas"
	}
	for _, char := range raw {
		if char <= ' ' || char == 0x7f {
			return "nas"
		}
	}
	return raw
}

// publishedPort normalizes a published/target port from `docker compose config`
// JSON. Ranges, ephemeral (0) and invalid values return an empty string.
func publishedPort(value any) string {
	switch typed := value.(type) {
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil || parsed < 1 || parsed > 65535 {
			return ""
		}
		return strconv.Itoa(parsed)
	case float64:
		if typed < 1 || typed > 65535 || typed != float64(int(typed)) {
			return ""
		}
		return strconv.Itoa(int(typed))
	case json.Number:
		if parsed, err := typed.Int64(); err == nil && parsed >= 1 && parsed <= 65535 {
			return strconv.FormatInt(parsed, 10)
		}
	}
	return ""
}

// composeAccessURLs derives clickable URLs for the fixed tcp host ports
// published by a Compose configuration. Port 443 (published or target) uses
// https; everything else uses http. The result is sorted and de-duplicated.
func composeAccessURLs(name, yamlContent, environment, override string, ctx context.Context) []string {
	normalized, err := normalizeComposeYAML(name, yamlContent, environment, override)
	if err != nil {
		return nil
	}
	return normalizedAccessURLs(normalized, ctx)
}

func normalizedAccessURLs(normalized []byte, ctx context.Context) []string {
	var config struct {
		Services map[string]struct {
			Ports []struct {
				Published any    `json:"published"`
				Target    any    `json:"target"`
				Protocol  string `json:"protocol"`
			} `json:"ports"`
		} `json:"services"`
	}
	if json.Unmarshal(normalized, &config) != nil {
		return nil
	}
	host := urlHost(ctx)
	seen := map[string]bool{}
	urls := make([]string, 0)
	for _, service := range config.Services {
		for _, port := range service.Ports {
			if protocol := strings.ToLower(strings.TrimSpace(port.Protocol)); protocol != "" && protocol != "tcp" {
				continue
			}
			published := publishedPort(port.Published)
			if published == "" {
				continue
			}
			scheme := "http"
			if published == "443" || publishedPort(port.Target) == "443" {
				scheme = "https"
			}
			link := fmt.Sprintf("%s://%s:%s", scheme, host, published)
			if !seen[link] {
				seen[link] = true
				urls = append(urls, link)
			}
		}
	}
	sort.Strings(urls)
	return urls
}

// projectAccessURLs derives access URLs for an already managed project.
func projectAccessURLs(name string, ctx context.Context) []string {
	yamlContent, err := projectYAML(name)
	if err != nil {
		return nil
	}
	environment, override, err := projectComposeConfig(name)
	if err != nil {
		return nil
	}
	return composeAccessURLs(name, yamlContent, environment, override, ctx)
}

// waitForDeployment polls a job until it succeeds, fails, the timeout elapses
// or ctx is done. Callers inspect the returned snapshot's status.
func waitForDeployment(ctx context.Context, jobID string, timeout time.Duration) (*job, error) {
	deadline := time.Now().Add(timeout)
	for {
		current, ok := getJob(jobID)
		if !ok {
			return nil, fmt.Errorf("部署任务不存在或已过期")
		}
		if current.Status == "succeeded" || current.Status == "failed" || time.Now().After(deadline) {
			return current, nil
		}
		select {
		case <-ctx.Done():
			return current, nil
		case <-time.After(500 * time.Millisecond):
		}
	}
}
