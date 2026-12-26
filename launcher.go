package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sync"
	"unicode/utf8"
)

type publishedApp struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Group    string `json:"group"`
	IconName string `json:"iconName,omitempty"`
}

var launcherMu sync.Mutex
var launcherIconNamePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func changeLauncherFromArgs(raw json.RawMessage, preview, remove bool) (map[string]any, error) {
	args, _ := argMap(raw)
	id := argString(args, "id")
	delete(args, "id")
	if remove {
		args = nil
	}
	return changePublishedApp(id, args, preview)
}

func publishedApps() ([]publishedApp, error) {
	data, found, err := getAppState("launcher-publications")
	apps := []publishedApp{}
	if err != nil || !found {
		return apps, err
	}
	err = json.Unmarshal([]byte(data), &apps)
	return apps, err
}

func publishLauncherApp(app publishedApp) (publishedApp, error) {
	launcherMu.Lock()
	defer launcherMu.Unlock()
	apps, err := publishedApps()
	if err != nil {
		return app, err
	}
	for _, existing := range apps {
		if existing.URL == app.URL && existing.Group == app.Group && existing.Name == app.Name {
			return existing, nil
		}
	}
	app.ID = "published-" + newSession()
	return app, savePublishedApps(append(apps, app))
}

func savePublishedApps(apps []publishedApp) error {
	data, err := json.Marshal(apps)
	if err != nil {
		return err
	}
	return putAppState("launcher-publications", string(data))
}

func changePublishedApp(id string, changes map[string]any, preview bool) (map[string]any, error) {
	launcherMu.Lock()
	defer launcherMu.Unlock()
	apps, err := publishedApps()
	if err != nil {
		return nil, err
	}
	index := slices.IndexFunc(apps, func(app publishedApp) bool { return app.ID == id })
	if index < 0 {
		return nil, fmt.Errorf("已发布应用不存在")
	}
	current := apps[index]
	if changes == nil {
		if !preview {
			err = savePublishedApps(slices.Delete(apps, index, index+1))
		}
		return map[string]any{"app": current}, err
	}
	if len(changes) == 0 {
		return nil, fmt.Errorf("请选择要修改的字段")
	}
	fields := map[string]any{"name": current.Name, "url": current.URL, "group": current.Group, "iconName": current.IconName}
	for field, value := range changes {
		if _, ok := fields[field]; !ok {
			return nil, fmt.Errorf("应用字段无效")
		}
		if _, ok := value.(string); !ok {
			return nil, fmt.Errorf("应用字段必须为文本")
		}
		fields[field] = value
	}
	next, err := launcherAppFromArgs(fields)
	if err != nil {
		return nil, err
	}
	next.ID = current.ID
	if !preview {
		apps[index] = next
		err = savePublishedApps(apps)
	}
	return map[string]any{"before": current, "after": next}, err
}

func launcherAppFromArgs(args map[string]any) (publishedApp, error) {
	address, err := url.Parse(argString(args, "url"))
	if err != nil || (address.Scheme != "http" && address.Scheme != "https") || address.Hostname() == "" || address.User != nil {
		return publishedApp{}, fmt.Errorf("应用地址必须是 HTTP(S) 地址")
	}
	if address.Path == "" {
		address.Path = "/"
	}
	group := argString(args, "group")
	if group == "" {
		group = "常用应用"
	}
	iconName := argString(args, "iconName")
	if iconName != "" && (len(iconName) > 80 || !launcherIconNamePattern.MatchString(iconName)) {
		return publishedApp{}, fmt.Errorf("应用图标无效")
	}
	app := publishedApp{Name: argString(args, "name"), URL: address.String(), Group: group, IconName: iconName}
	if app.Name == "" {
		return app, fmt.Errorf("应用名称不能为空")
	}
	if utf8.RuneCountInString(app.Name) > 60 || utf8.RuneCountInString(app.Group) > 40 || len(address.String()) > 4096 {
		return app, fmt.Errorf("应用名称、分组或地址过长")
	}
	return app, nil
}
