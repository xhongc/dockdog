package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type adminSession struct {
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"createdAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	RemoteAddr string    `json:"remoteAddr,omitempty"`
	UserAgent  string    `json:"userAgent,omitempty"`
}

type adminPasswordCredential struct {
	Salt string `json:"salt"`
	Hash string `json:"hash"`
}

type auditEvent struct {
	ID        int64     `json:"id"`
	Action    string    `json:"action"`
	Detail    string    `json:"detail"`
	Remote    string    `json:"remote"`
	CreatedAt time.Time `json:"createdAt"`
}

type notificationSettings struct {
	WebhookURL string `json:"webhookUrl"`
	Success    bool   `json:"success"`
	Failure    bool   `json:"failure"`
}

type monitoringSettings struct {
	CPUPercent    float64 `json:"cpuPercent"`
	MemoryPercent float64 `json:"memoryPercent"`
}

type metricPoint struct {
	At            time.Time `json:"at"`
	CPUPercent    float64   `json:"cpuPercent"`
	MemoryPercent float64   `json:"memoryPercent"`
}

func authenticationEnabled() bool {
	if configuredPassword() != "" {
		return true
	}
	_, ok, err := getAppState("admin-password")
	return err != nil || ok
}

func validateStartupAuthentication() error {
	if configuredPassword() != "" {
		return nil
	}
	_, ok, err := getAppState("admin-password")
	if err != nil {
		return fmt.Errorf("check administrator password: %w", err)
	}
	if !ok {
		return fmt.Errorf("set DOCKDOG_PASSWORD before starting Dockdog")
	}
	return nil
}

func derivePasswordHash(password string, salt []byte) []byte {
	const rounds = 160000
	mac := hmac.New(sha256.New, []byte(password))
	block := append(append([]byte{}, salt...), 0, 0, 0, 1)
	mac.Write(block)
	u := mac.Sum(nil)
	result := append([]byte{}, u...)
	for i := 1; i < rounds; i++ {
		mac.Reset()
		mac.Write(u)
		u = mac.Sum(nil)
		for j := range result {
			result[j] ^= u[j]
		}
	}
	return result
}

func verifyAdminPassword(password string) bool {
	stored, ok, err := getAppState("admin-password")
	if err != nil {
		return false
	}
	if ok {
		var credential adminPasswordCredential
		if json.Unmarshal([]byte(stored), &credential) != nil {
			return false
		}
		salt, saltErr := base64.RawStdEncoding.DecodeString(credential.Salt)
		expected, hashErr := base64.RawStdEncoding.DecodeString(credential.Hash)
		if saltErr != nil || hashErr != nil || len(salt) != 16 || len(expected) != sha256.Size {
			return false
		}
		actual := derivePasswordHash(password, salt)
		return subtle.ConstantTimeCompare(actual, expected) == 1
	}
	configured := configuredPassword()
	return configured != "" && subtle.ConstantTimeCompare([]byte(password), []byte(configured)) == 1
}

func saveAdminPassword(password string) error {
	if len(password) < 12 || len(password) > 1024 {
		return fmt.Errorf("新密码长度必须为 12 到 1024 个字符")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	credential := adminPasswordCredential{Salt: base64.RawStdEncoding.EncodeToString(salt), Hash: base64.RawStdEncoding.EncodeToString(derivePasswordHash(password, salt))}
	data, err := json.Marshal(credential)
	if err != nil {
		return err
	}
	return putAppState("admin-password", string(data))
}

func recordAudit(request *http.Request, action, detail string) {
	db, err := database()
	if err != nil {
		return
	}
	remote := ""
	if request != nil {
		remote = request.RemoteAddr
	}
	_, _ = db.Exec(`INSERT INTO audit_events(action,detail,remote,created_at) VALUES(?,?,?,?)`, action, detail, remote, time.Now().UTC().UnixNano())
	_, _ = db.Exec(`DELETE FROM audit_events WHERE id NOT IN (SELECT id FROM audit_events ORDER BY id DESC LIMIT 500)`)
}

func listAuditEvents() ([]auditEvent, error) {
	db, err := database()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT id,action,detail,remote,created_at FROM audit_events ORDER BY id DESC LIMIT 200`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []auditEvent{}
	for rows.Next() {
		var item auditEvent
		var at int64
		if err := rows.Scan(&item.ID, &item.Action, &item.Detail, &item.Remote, &at); err != nil {
			return nil, err
		}
		item.CreatedAt = time.Unix(0, at).UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

func listAdminSessions(currentToken string) []map[string]any {
	sessionMu.RLock()
	defer sessionMu.RUnlock()
	items := make([]map[string]any, 0, len(sessions))
	for token, session := range sessions {
		if time.Now().After(session.ExpiresAt) {
			continue
		}
		items = append(items, map[string]any{"id": session.ID, "createdAt": session.CreatedAt, "expiresAt": session.ExpiresAt, "remoteAddr": session.RemoteAddr, "userAgent": session.UserAgent, "current": token == currentToken})
	}
	return items
}

func revokeAdminSession(id string) bool {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	for token, session := range sessions {
		if session.ID == id {
			delete(sessions, token)
			return true
		}
	}
	return false
}

func revokeOtherAdminSessions(currentToken string) int {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	removed := 0
	for token := range sessions {
		if token != currentToken {
			delete(sessions, token)
			removed++
		}
	}
	return removed
}

func loadNotificationSettings() (notificationSettings, error) {
	settings := notificationSettings{Failure: true}
	data, ok, err := getAppState("notifications")
	if err != nil || !ok {
		return settings, err
	}
	if err := json.Unmarshal([]byte(data), &settings); err != nil {
		return settings, err
	}
	return settings, nil
}

func validWebhookURL(raw string) bool {
	parsed, err := url.ParseRequestURI(strings.TrimSpace(raw))
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" && parsed.User == nil && len(raw) <= 2048
}

func saveNotificationSettings(settings notificationSettings) error {
	if settings.WebhookURL != "" && !validWebhookURL(settings.WebhookURL) {
		return fmt.Errorf("Webhook 地址必须是有效的 HTTP 或 HTTPS 地址")
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return putAppState("notifications", string(data))
}

func postWebhook(settings notificationSettings, event, message string) error {
	if settings.WebhookURL == "" {
		return fmt.Errorf("尚未配置 Webhook")
	}
	body, _ := json.Marshal(map[string]any{"event": event, "text": message, "timestamp": time.Now().UTC()})
	request, err := http.NewRequest(http.MethodPost, settings.WebhookURL, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("Webhook 返回 HTTP %d", response.StatusCode)
	}
	return nil
}

func notifyEvent(event, message string) {
	go func() {
		settings, err := loadNotificationSettings()
		if err != nil || settings.WebhookURL == "" || event == "success" && !settings.Success || event == "failure" && !settings.Failure {
			return
		}
		if err := postWebhook(settings, event, message); err != nil {
			recordAudit(nil, "notification.failed", err.Error())
		}
	}()
}

func saveMonitoringSettings(settings monitoringSettings) error {
	if settings.CPUPercent < 0 || settings.CPUPercent > 100 || settings.MemoryPercent < 0 || settings.MemoryPercent > 100 {
		return fmt.Errorf("CPU 和内存阈值必须在 0 到 100 之间")
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return putAppState("monitoring", string(data))
}

func loadMonitoringSettings() (monitoringSettings, error) {
	settings := monitoringSettings{CPUPercent: 90, MemoryPercent: 90}
	data, ok, err := getAppState("monitoring")
	if err != nil || !ok {
		return settings, err
	}
	if err := json.Unmarshal([]byte(data), &settings); err != nil {
		return settings, err
	}
	return settings, nil
}

func percentValue(value string) float64 {
	parsed, _ := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(value), "%"), 64)
	return parsed
}

func collectMonitoringSample() error {
	stats, err := containerStats()
	if err != nil {
		return err
	}
	db, err := database()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for name, stat := range stats {
		if _, err := tx.Exec(`INSERT INTO metric_samples(container,cpu_percent,memory_percent,sampled_at) VALUES(?,?,?,?)`, name, percentValue(stat.CPU), percentValue(stat.MemoryPercent), now.UnixNano()); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM metric_samples WHERE sampled_at < ? OR id NOT IN (SELECT id FROM metric_samples ORDER BY sampled_at DESC LIMIT 250000)`, now.Add(-7*24*time.Hour).UnixNano()); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	settings, err := loadMonitoringSettings()
	if err != nil {
		return err
	}
	if settings.CPUPercent == 0 && settings.MemoryPercent == 0 {
		return nil
	}
	alerts := map[string]bool{}
	if raw, ok, _ := getAppState("monitoring-alerts"); ok {
		_ = json.Unmarshal([]byte(raw), &alerts)
	}
	for name, stat := range stats {
		cpu, memory := percentValue(stat.CPU), percentValue(stat.MemoryPercent)
		for metric, value := range map[string]float64{"cpu": cpu, "memory": memory} {
			threshold := settings.CPUPercent
			if metric == "memory" {
				threshold = settings.MemoryPercent
			}
			key := name + ":" + metric
			above := threshold > 0 && value >= threshold
			if above && !alerts[key] {
				notifyEvent("failure", fmt.Sprintf("容器 %s 的 %s 使用率达到 %.1f%%", name, metric, value))
			}
			alerts[key] = above
		}
	}
	alertData, _ := json.Marshal(alerts)
	return putAppState("monitoring-alerts", string(alertData))
}

func runMonitoringSampler() {
	if err := collectMonitoringSample(); err != nil {
		log.Printf("monitoring sample failed: %v", err)
	}
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		if err := collectMonitoringSample(); err != nil {
			log.Printf("monitoring sample failed: %v", err)
		}
	}
}

func monitoringHistory(hours int) (map[string][]metricPoint, error) {
	if hours < 1 || hours > 168 {
		return nil, fmt.Errorf("历史范围必须为 1 到 168 小时")
	}
	db, err := database()
	if err != nil {
		return nil, err
	}
	bucketWidth := int64(time.Duration(hours)*time.Hour/119) + 1
	rows, err := db.Query(`SELECT container,AVG(cpu_percent),AVG(memory_percent),MAX(sampled_at) FROM metric_samples WHERE sampled_at>=? GROUP BY container,sampled_at / ? ORDER BY MAX(sampled_at)`, time.Now().Add(-time.Duration(hours)*time.Hour).UnixNano(), bucketWidth)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string][]metricPoint{}
	for rows.Next() {
		var name string
		var cpu, memory float64
		var at int64
		if err := rows.Scan(&name, &cpu, &memory, &at); err != nil {
			return nil, err
		}
		result[name] = append(result[name], metricPoint{At: time.Unix(0, at).UTC(), CPUPercent: cpu, MemoryPercent: memory})
	}
	return result, rows.Err()
}

func handleAdminAPI(w http.ResponseWriter, r *http.Request, path string) bool {
	switch {
	case path == "/security/password" && r.Method == http.MethodPut:
		var req struct{ Current, New string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || !verifyAdminPassword(req.Current) {
			jsonResponse(w, map[string]string{"error": "当前密码不正确"}, http.StatusUnauthorized)
			return true
		}
		if err := saveAdminPassword(req.New); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
			return true
		}
		cookie, _ := r.Cookie("dockdog_session")
		current := ""
		if cookie != nil {
			current = cookie.Value
		}
		removed := revokeOtherAdminSessions(current)
		recordAudit(r, "security.password_changed", "管理员密码已轮换")
		jsonResponse(w, map[string]int{"revokedSessions": removed}, http.StatusOK)
		return true
	case path == "/security/sessions" && r.Method == http.MethodGet:
		cookie, _ := r.Cookie("dockdog_session")
		current := ""
		if cookie != nil {
			current = cookie.Value
		}
		jsonResponse(w, map[string]any{"sessions": listAdminSessions(current)}, http.StatusOK)
		return true
	case path == "/security/sessions/revoke-others" && r.Method == http.MethodPost:
		cookie, _ := r.Cookie("dockdog_session")
		current := ""
		if cookie != nil {
			current = cookie.Value
		}
		count := revokeOtherAdminSessions(current)
		recordAudit(r, "security.sessions_revoked", fmt.Sprintf("已撤销 %d 个其他会话", count))
		jsonResponse(w, map[string]int{"revoked": count}, http.StatusOK)
		return true
	case strings.HasPrefix(path, "/security/sessions/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(path, "/security/sessions/")
		cookie, _ := r.Cookie("dockdog_session")
		sessionMu.RLock()
		current := false
		for token, session := range sessions {
			if session.ID == id && cookie != nil && token == cookie.Value {
				current = true
			}
		}
		sessionMu.RUnlock()
		if current {
			jsonResponse(w, map[string]string{"error": "请使用退出登录结束当前会话"}, http.StatusConflict)
			return true
		}
		if !revokeAdminSession(id) {
			jsonResponse(w, map[string]string{"error": "会话不存在"}, http.StatusNotFound)
			return true
		}
		recordAudit(r, "security.session_revoked", id)
		jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		return true
	case path == "/security/audit" && r.Method == http.MethodGet:
		items, err := listAuditEvents()
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		} else {
			jsonResponse(w, map[string]any{"events": items}, http.StatusOK)
		}
		return true
	case path == "/notifications" && r.Method == http.MethodGet:
		settings, err := loadNotificationSettings()
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		} else {
			jsonResponse(w, map[string]any{"configured": settings.WebhookURL != "", "success": settings.Success, "failure": settings.Failure}, http.StatusOK)
		}
		return true
	case path == "/notifications" && r.Method == http.MethodPut:
		var req struct {
			WebhookURL string `json:"webhookUrl"`
			Clear      bool   `json:"clear"`
			Success    bool   `json:"success"`
			Failure    bool   `json:"failure"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req) != nil {
			jsonResponse(w, map[string]string{"error": "通知设置无效"}, http.StatusBadRequest)
			return true
		}
		previous, _ := loadNotificationSettings()
		if req.WebhookURL == "" && !req.Clear {
			req.WebhookURL = previous.WebhookURL
		}
		settings := notificationSettings{WebhookURL: req.WebhookURL, Success: req.Success, Failure: req.Failure}
		if err := saveNotificationSettings(settings); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
		} else {
			recordAudit(r, "notifications.updated", "Webhook 设置已更新")
			jsonResponse(w, map[string]any{"configured": settings.WebhookURL != "", "success": settings.Success, "failure": settings.Failure}, http.StatusOK)
		}
		return true
	case path == "/notifications/test" && r.Method == http.MethodPost:
		settings, err := loadNotificationSettings()
		if err == nil {
			err = postWebhook(settings, "test", "Dockdog 通知测试成功")
		}
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
		} else {
			jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		}
		return true
	case path == "/monitoring/settings" && r.Method == http.MethodGet:
		settings, err := loadMonitoringSettings()
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusInternalServerError)
		} else {
			jsonResponse(w, settings, http.StatusOK)
		}
		return true
	case path == "/monitoring/settings" && r.Method == http.MethodPut:
		var settings monitoringSettings
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&settings) != nil {
			jsonResponse(w, map[string]string{"error": "监控阈值无效"}, http.StatusBadRequest)
			return true
		}
		if err := saveMonitoringSettings(settings); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
		} else {
			jsonResponse(w, settings, http.StatusOK)
		}
		return true
	case path == "/monitoring/history" && r.Method == http.MethodGet:
		hours := 24
		if raw := r.URL.Query().Get("hours"); raw != "" {
			hours, _ = strconv.Atoi(raw)
		}
		items, err := monitoringHistory(hours)
		if err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadRequest)
		} else {
			jsonResponse(w, map[string]any{"history": items}, http.StatusOK)
		}
		return true
	case path == "/monitoring/sample" && r.Method == http.MethodPost:
		if err := collectMonitoringSample(); err != nil {
			jsonResponse(w, map[string]string{"error": err.Error()}, http.StatusBadGateway)
		} else {
			jsonResponse(w, map[string]bool{"ok": true}, http.StatusOK)
		}
		return true
	}
	return false
}
