package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var store struct {
	sync.Mutex
	path string
	db   *sql.DB
}

func updaterPath() string { return filepath.Join(dataDir(), "updater.json") }

func database() (*sql.DB, error) {
	path := filepath.Join(dataDir(), "dockdog.db")
	store.Lock()
	defer store.Unlock()
	if store.db != nil && store.path == path {
		if err := secureDatabaseFiles(path); err != nil {
			return nil, err
		}
		return store.db, nil
	}
	if store.db != nil {
		_ = store.db.Close()
	}
	if err := os.MkdirAll(dataDir(), 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`PRAGMA busy_timeout = 5000; PRAGMA journal_mode = WAL;`); err == nil {
		_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS projects (
			name TEXT PRIMARY KEY,
			yaml TEXT NOT NULL,
			previous_yaml TEXT,
			environment TEXT NOT NULL DEFAULT '',
			previous_environment TEXT NOT NULL DEFAULT '',
			override_yaml TEXT NOT NULL DEFAULT '',
			previous_override_yaml TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS jobs (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			project TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			step TEXT NOT NULL,
			logs TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_jobs_created_at ON jobs(created_at DESC);
		CREATE TABLE IF NOT EXISTS app_state (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS volume_backups (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL DEFAULT 'volume',
			volume TEXT NOT NULL,
			size INTEGER NOT NULL,
			sha256 TEXT NOT NULL,
			encrypted INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS audit_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			action TEXT NOT NULL,
			detail TEXT NOT NULL,
			remote TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS metric_samples (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			container TEXT NOT NULL,
			cpu_percent REAL NOT NULL,
			memory_percent REAL NOT NULL,
			sampled_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_metric_samples_time ON metric_samples(sampled_at);
		CREATE INDEX IF NOT EXISTS idx_metric_samples_container_time ON metric_samples(container,sampled_at);
		CREATE TABLE IF NOT EXISTS agent_runs (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			status TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT '',
			data TEXT NOT NULL,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE INDEX IF NOT EXISTS idx_agent_runs_session_updated ON agent_runs(session_id, updated_at DESC);
		CREATE INDEX IF NOT EXISTS idx_agent_runs_updated ON agent_runs(updated_at DESC);`)
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize SQLite database: %w", err)
	}
	for _, column := range []struct{ table, name, definition string }{
		{"projects", "environment", `TEXT NOT NULL DEFAULT ''`},
		{"projects", "previous_environment", `TEXT NOT NULL DEFAULT ''`},
		{"projects", "override_yaml", `TEXT NOT NULL DEFAULT ''`},
		{"projects", "previous_override_yaml", `TEXT NOT NULL DEFAULT ''`},
		{"projects", "imported_only", `INTEGER NOT NULL DEFAULT 0`},
		{"volume_backups", "kind", `TEXT NOT NULL DEFAULT 'volume'`},
		{"volume_backups", "encrypted", `INTEGER NOT NULL DEFAULT 0`},
	} {
		if err := ensureSQLiteColumn(db, column.table, column.name, column.definition); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("migrate %s.%s: %w", column.table, column.name, err)
		}
	}
	if err := secureDatabaseFiles(path); err != nil {
		_ = db.Close()
		return nil, err
	}
	store.path, store.db = path, db
	if err := importLegacyData(db); err != nil {
		_ = db.Close()
		store.path, store.db = "", nil
		return nil, err
	}
	if err := secureDatabaseFiles(path); err != nil {
		_ = db.Close()
		store.path, store.db = "", nil
		return nil, err
	}
	return db, nil
}

func ensureSQLiteColumn(db *sql.DB, table, column, definition string) error {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	found := false
	for rows.Next() {
		var id, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&id, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			_ = rows.Close()
			return err
		}
		found = found || name == column
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if found {
		return nil
	}
	_, err = db.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + definition)
	return err
}

func secureDatabaseFiles(path string) error {
	for _, file := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.Chmod(file, 0600); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("secure SQLite file %s: %w", filepath.Base(file), err)
		}
	}
	return nil
}

func importLegacyData(db *sql.DB) error {
	transaction, err := db.Begin()
	if err != nil {
		return err
	}
	defer transaction.Rollback()
	var migrated string
	err = transaction.QueryRow(`SELECT value FROM app_state WHERE key='legacy_files_imported'`).Scan(&migrated)
	if err == nil {
		return transaction.Commit()
	}
	if err != sql.ErrNoRows {
		return err
	}
	entries, err := os.ReadDir(projectDir())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yml") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".yml")
		if !validProjectName(name) {
			continue
		}
		content, readErr := os.ReadFile(filepath.Join(projectDir(), entry.Name()))
		if readErr != nil {
			return readErr
		}
		var previous any
		if backup, backupErr := os.ReadFile(projectBackupPath(name)); backupErr == nil {
			previous = string(backup)
		} else if !os.IsNotExist(backupErr) {
			return backupErr
		}
		info, _ := entry.Info()
		updatedAt := time.Now().UnixNano()
		if info != nil {
			updatedAt = info.ModTime().UnixNano()
		}
		if _, err := transaction.Exec(`INSERT OR IGNORE INTO projects(name,yaml,previous_yaml,updated_at) VALUES(?,?,?,?)`, name, string(content), previous, updatedAt); err != nil {
			return err
		}
	}

	if data, err := os.ReadFile(jobsPath()); err == nil {
		loaded := map[string]*job{}
		if err := json.Unmarshal(data, &loaded); err != nil {
			return fmt.Errorf("read legacy job history: %w", err)
		}
		for _, item := range loaded {
			if item == nil {
				continue
			}
			if item.Status == "queued" || item.Status == "running" {
				item.Status, item.Step, item.Error = "failed", "服务重启，中断任务未恢复", "Dockdog 服务重启，任务未继续执行"
				item.UpdatedAt = time.Now().UTC()
			}
			if err := insertJob(transaction, item); err != nil {
				return err
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if data, err := os.ReadFile(updaterPath()); err == nil {
		if _, err := transaction.Exec(`INSERT OR IGNORE INTO app_state(key,value,updated_at) VALUES('updater',?,?)`, string(data), time.Now().UnixNano()); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if _, err := transaction.Exec(`INSERT INTO app_state(key,value,updated_at) VALUES('legacy_files_imported','1',?)`, time.Now().UnixNano()); err != nil {
		return err
	}
	return transaction.Commit()
}

func insertJob(db interface {
	Exec(string, ...any) (sql.Result, error)
}, item *job) error {
	_, err := db.Exec(`INSERT OR IGNORE INTO jobs(id,kind,project,status,step,logs,error,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		item.ID, item.Kind, item.Project, item.Status, item.Step, item.Logs, item.Error, item.CreatedAt.UnixNano(), item.UpdatedAt.UnixNano())
	return err
}

func finishDeployment(jobID, name, yaml, environment, override string) error {
	projectMu.Lock()
	defer projectMu.Unlock()
	db, err := database()
	if err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC().UnixNano()
	if _, err := tx.Exec(`INSERT INTO projects(name,yaml,environment,override_yaml,updated_at) VALUES(?,?,?,?,?) ON CONFLICT(name) DO UPDATE SET previous_yaml=CASE WHEN projects.imported_only=0 THEN projects.yaml END,previous_environment=projects.environment,previous_override_yaml=projects.override_yaml,yaml=excluded.yaml,environment=excluded.environment,override_yaml=excluded.override_yaml,updated_at=excluded.updated_at,imported_only=0`, name, yaml, environment, override, now); err != nil {
		return err
	}
	result, err := tx.Exec(`UPDATE jobs SET status='succeeded',step='部署完成',error='',updated_at=? WHERE id=? AND status='running'`, now, jobID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return fmt.Errorf("部署任务状态无效")
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	recordAudit(nil, "job.succeeded", "compose-deploy "+name+" 部署完成")
	notifyEvent("success", "compose-deploy "+name+" 部署完成")
	return nil
}

func putAppState(key, value string) error {
	db, err := database()
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO app_state(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, key, value, time.Now().UnixNano())
	return err
}

func getAppState(key string) (string, bool, error) {
	db, err := database()
	if err != nil {
		return "", false, err
	}
	var value string
	err = db.QueryRow(`SELECT value FROM app_state WHERE key=?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return value, err == nil, err
}

func insertVolumeBackup(item volumeBackup) error {
	db, err := database()
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO volume_backups(id,kind,volume,size,sha256,encrypted,created_at) VALUES(?,?,?,?,?,?,?)`, item.ID, item.Kind, item.Volume, item.Size, item.SHA256, item.Encrypted, item.CreatedAt.UnixNano())
	return err
}

func listVolumeBackups() ([]volumeBackup, error) {
	db, err := database()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT id,kind,volume,size,sha256,encrypted,created_at FROM volume_backups ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []volumeBackup{}
	for rows.Next() {
		var item volumeBackup
		var createdAt int64
		var encrypted int
		if err := rows.Scan(&item.ID, &item.Kind, &item.Volume, &item.Size, &item.SHA256, &encrypted, &createdAt); err != nil {
			return nil, err
		}
		item.Encrypted = encrypted != 0
		item.CreatedAt = time.Unix(0, createdAt).UTC()
		items = append(items, item)
	}
	return items, rows.Err()
}

func getVolumeBackup(id string) (volumeBackup, error) {
	db, err := database()
	if err != nil {
		return volumeBackup{}, err
	}
	var item volumeBackup
	var createdAt int64
	var encrypted int
	err = db.QueryRow(`SELECT id,kind,volume,size,sha256,encrypted,created_at FROM volume_backups WHERE id=?`, id).Scan(&item.ID, &item.Kind, &item.Volume, &item.Size, &item.SHA256, &encrypted, &createdAt)
	if err != nil {
		return volumeBackup{}, err
	}
	item.CreatedAt = time.Unix(0, createdAt).UTC()
	item.Encrypted = encrypted != 0
	return item, nil
}
