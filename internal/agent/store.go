package agent

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrRunNotFound is returned when a run id does not exist.
var ErrRunNotFound = errors.New("agent run not found")

// Store persists agent runs. SQLiteStore is the production implementation.
type Store interface {
	Save(run *Run) error
	Get(id string) (*Run, error)
	List(sessionID string, limit int) ([]Run, error)
	Latest(sessionID string) (*Run, error)
	FailInterrupted() error
}

// SQLiteStore stores each run as a JSON document in the agent_runs table.
type SQLiteStore struct {
	db *sql.DB
}

// NewSQLiteStore wraps the application's existing SQLite connection.
func NewSQLiteStore(db *sql.DB) *SQLiteStore { return &SQLiteStore{db: db} }

// Save inserts or replaces a run.
func (s *SQLiteStore) Save(run *Run) error {
	if run == nil || run.ID == "" || run.SessionID == "" {
		return errors.New("invalid agent run")
	}
	data, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("encode agent run: %w", err)
	}
	_, err = s.db.Exec(`INSERT INTO agent_runs(id,session_id,status,model,data,created_at,updated_at) VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET status=excluded.status,model=excluded.model,data=excluded.data,updated_at=excluded.updated_at`,
		run.ID, run.SessionID, run.Status, run.Model, string(data), run.CreatedAt.UTC().UnixNano(), run.UpdatedAt.UTC().UnixNano())
	if err != nil {
		return fmt.Errorf("save agent run: %w", err)
	}
	return nil
}

// Get loads one run by id.
func (s *SQLiteStore) Get(id string) (*Run, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM agent_runs WHERE id=?`, id).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRunNotFound
	}
	if err != nil {
		return nil, err
	}
	var run Run
	if err := json.Unmarshal([]byte(data), &run); err != nil {
		return nil, fmt.Errorf("decode agent run: %w", err)
	}
	if run.Steps == nil {
		run.Steps = []Step{}
	}
	return &run, nil
}

// List returns runs newest first. An empty sessionID lists all sessions.
func (s *SQLiteStore) List(sessionID string, limit int) ([]Run, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	query := `SELECT data FROM agent_runs ORDER BY updated_at DESC LIMIT ?`
	args := []any{limit}
	if sessionID != "" {
		query = `SELECT data FROM (SELECT data,updated_at AS ordered_at FROM agent_runs WHERE session_id=? ORDER BY updated_at DESC LIMIT ?) ORDER BY ordered_at ASC`
		args = []any{sessionID, limit}
	}
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Run, 0)
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var run Run
		if err := json.Unmarshal([]byte(data), &run); err != nil {
			return nil, err
		}
		if run.Steps == nil {
			run.Steps = []Step{}
		}
		items = append(items, run)
	}
	return items, rows.Err()
}

// Latest returns the most recently updated run for a session.
func (s *SQLiteStore) Latest(sessionID string) (*Run, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM agent_runs WHERE session_id=? ORDER BY updated_at DESC LIMIT 1`, sessionID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrRunNotFound
	}
	if err != nil {
		return nil, err
	}
	var run Run
	if err := json.Unmarshal([]byte(data), &run); err != nil {
		return nil, err
	}
	return &run, nil
}

// FailInterrupted closes runs that cannot continue safely after a restart.
// Pending raw arguments are deliberately memory-only, so approvals cannot be
// resumed across a process restart and must be requested again.
func (s *SQLiteStore) FailInterrupted() error {
	rows, err := s.db.Query(`SELECT data FROM agent_runs WHERE status IN (?,?,?)`, StatusQueued, StatusRunning, StatusAwaitingApproval)
	if err != nil {
		return err
	}
	var pending []*Run
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			rows.Close()
			return err
		}
		var run Run
		if json.Unmarshal([]byte(data), &run) == nil {
			run.Status = StatusFailed
			run.Error = "Dockdog 服务重启，本次 Agent 运行或待审批操作已失效，请重新发起。"
			run.Pending = nil
			for index := range run.Steps {
				if run.Steps[index].Status == StepPending {
					run.Steps[index].Status = StepError
					run.Steps[index].Error = "服务重启，审批已失效"
				}
			}
			run.UpdatedAt = time.Now().UTC()
			pending = append(pending, &run)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, run := range pending {
		if err := s.Save(run); err != nil {
			return err
		}
	}
	return nil
}
