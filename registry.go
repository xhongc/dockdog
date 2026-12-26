package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

type registryAuth struct {
	Registry string `json:"registry"`
	Username string `json:"username"`
}

type registrySettings struct {
	Mirrors []string `json:"mirrors"`
}

func dockerConfigDir() string { return filepath.Join(dataDir(), "docker-config") }

var registryMu sync.Mutex

func loadDockerConfig() (map[string]any, error) {
	registryMu.Lock()
	defer registryMu.Unlock()
	return loadDockerConfigLocked()
}

func loadDockerConfigLocked() (map[string]any, error) {
	if err := os.MkdirAll(dockerConfigDir(), 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dockerConfigDir(), 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dockerConfigDir(), "config.enc")
	content, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		legacy := filepath.Join(dockerConfigDir(), "config.json")
		content, err = os.ReadFile(legacy)
		if os.IsNotExist(err) {
			return map[string]any{"auths": map[string]any{}}, nil
		}
		if err != nil {
			return nil, err
		}
		var config map[string]any
		if err := json.Unmarshal(content, &config); err != nil {
			return nil, fmt.Errorf("Docker 凭据配置无效")
		}
		if err := saveDockerConfigLocked(config); err != nil {
			return nil, err
		}
		if err := os.Remove(legacy); err != nil {
			return nil, err
		}
		return config, nil
	}
	if err != nil {
		return nil, err
	}
	key, err := registryKey(false)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(content) < aead.NonceSize() {
		return nil, fmt.Errorf("Docker 凭据配置损坏")
	}
	content, err = aead.Open(nil, content[:aead.NonceSize()], content[aead.NonceSize():], nil)
	if err != nil {
		return nil, fmt.Errorf("Docker 凭据解密失败: %w", err)
	}
	var config map[string]any
	if err := json.Unmarshal(content, &config); err != nil {
		return nil, fmt.Errorf("Docker 凭据配置无效")
	}
	return config, nil
}

func saveDockerConfig(config map[string]any) error {
	registryMu.Lock()
	defer registryMu.Unlock()
	return saveDockerConfigLocked(config)
}

func saveDockerConfigLocked(config map[string]any) error {
	content, err := json.Marshal(config)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dockerConfigDir(), 0700); err != nil {
		return err
	}
	if err := os.Chmod(dockerConfigDir(), 0700); err != nil {
		return err
	}
	key, err := registryKey(true)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dockerConfigDir(), "config.enc"), aead.Seal(nonce, nonce, content, nil), 0600)
}

func registryKey(create bool) ([]byte, error) {
	path := filepath.Join(dockerConfigDir(), "registry.key")
	key, err := os.ReadFile(path)
	if os.IsNotExist(err) && create {
		if _, encryptedErr := os.Stat(filepath.Join(dockerConfigDir(), "config.enc")); encryptedErr == nil {
			return nil, fmt.Errorf("仓库密钥丢失")
		}
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := writeFileAtomic(path, key, 0600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("仓库密钥无效")
	}
	return key, nil
}

func temporaryDockerConfig() (string, func(), error) {
	config, err := loadDockerConfig()
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "dockdog-docker-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	hostConfigDir := os.Getenv("DOCKER_CONFIG")
	if hostConfigDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			hostConfigDir = filepath.Join(home, ".docker")
		}
	}
	if hostConfigDir != "" {
		plugins, err := filepath.Abs(filepath.Join(hostConfigDir, "cli-plugins"))
		if err == nil {
			// Preserve plugin discovery when using Dockdog's isolated credentials.
			err = os.Symlink(plugins, filepath.Join(dir, "cli-plugins"))
		}
		if err != nil {
			cleanup()
			return "", nil, err
		}
	}
	content, err := json.Marshal(config)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "config.json"), content, 0600)
	}
	if err != nil {
		cleanup()
		return "", nil, err
	}
	return dir, cleanup, nil
}

func registryAuths(config map[string]any) map[string]any {
	auths, _ := config["auths"].(map[string]any)
	if auths == nil {
		auths = map[string]any{}
		config["auths"] = auths
	}
	return auths
}

func listRegistries() ([]registryAuth, error) {
	config, err := loadDockerConfig()
	if err != nil {
		return nil, err
	}
	items := []registryAuth{}
	for address, raw := range registryAuths(config) {
		entry, _ := raw.(map[string]any)
		username, _ := entry["username"].(string)
		items = append(items, registryAuth{Username: username, Registry: address})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Registry < items[j].Registry })
	return items, nil
}

func normalizeRegistry(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, " \t\r\n") || strings.HasPrefix(value, "-") {
		return "", fmt.Errorf("仓库地址无效")
	}
	if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || parsed.Path != "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", fmt.Errorf("仓库地址无效")
	}
	return parsed.Host, nil
}

func normalizeMirror(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || strings.ContainsAny(value, " \t\r\n") || strings.HasPrefix(value, "-") {
		return "", fmt.Errorf("镜像源地址无效")
	}
	if !strings.Contains(value, "://") {
		value = "https://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return "", fmt.Errorf("镜像源地址无效")
	}
	return strings.TrimSuffix(value, "/"), nil
}

func loginRegistry(registry, username, password string) error {
	dir, cleanup, err := temporaryDockerConfig()
	if err != nil {
		return err
	}
	defer cleanup()
	cmd := exec.Command("docker", "login", registry, "--username", username, "--password-stdin")
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+dir)
	cmd.Stdin = strings.NewReader(password + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("仓库登录失败：%s", strings.ReplaceAll(strings.TrimSpace(string(out)), password, "[已隐藏]"))
	}
	content, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return err
	}
	var config map[string]any
	if err := json.Unmarshal(content, &config); err != nil {
		return err
	}
	return saveDockerConfig(config)
}

func removeRegistry(registry string) error {
	dir, cleanup, err := temporaryDockerConfig()
	if err != nil {
		return err
	}
	defer cleanup()
	content, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return err
	}
	var config map[string]any
	if err := json.Unmarshal(content, &config); err != nil {
		return err
	}
	auths := registryAuths(config)
	delete(auths, registry)
	cmd := exec.Command("docker", "logout", registry)
	cmd.Env = append(os.Environ(), "DOCKER_CONFIG="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("移除仓库凭据失败：%s", strings.TrimSpace(string(out)))
	}
	return saveDockerConfig(config)
}

func loadRegistrySettings() (registrySettings, error) {
	settings := registrySettings{Mirrors: []string{}}
	value, ok, err := getAppState("registry-settings")
	if err != nil || !ok {
		return settings, err
	}
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return registrySettings{}, err
	}
	return settings, nil
}

func saveRegistrySettings(settings registrySettings) error {
	content, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return putAppState("registry-settings", string(content))
}

func registrySettingsResponse() (map[string]any, error) {
	settings, err := loadRegistrySettings()
	if err != nil {
		return nil, err
	}
	registries, err := listRegistries()
	if err != nil {
		return nil, err
	}
	return map[string]any{"registries": registries, "mirrors": settings.Mirrors, "daemonConfig": map[string]any{"registry-mirrors": settings.Mirrors}}, nil
}
