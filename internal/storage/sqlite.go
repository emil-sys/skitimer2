package storage

import (
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// RunStatus enumerates valid persisted run outcomes.
type RunStatus string

const (
	StatusFinish  RunStatus = "FINISH"
	StatusTimeout RunStatus = "TIMEOUT"
	StatusAborted RunStatus = "ABORTED"
)

// RunRecord maps directly to a row in the SQLite `runs` table.
type RunRecord struct {
	ID             int64     `json:"id"`
	RunNumber      int       `json:"run_number"`
	Bib            int       `json:"bib"`
	StartedAt      string    `json:"started_at"`
	FinishedAt     string    `json:"finished_at"`
	ElapsedMs      *int64    `json:"elapsed_ms"`
	FormattedTime  string    `json:"formatted_time"`
	Status         RunStatus `json:"status"`
	CameraMode     string    `json:"camera_mode"`
	RawStartFrame  string    `json:"raw_start_frame"`
	RawFinishFrame string    `json:"raw_finish_frame"`
	RawRRFrame     string    `json:"raw_rr_frame"`
	Notes          string    `json:"notes"`
	CreatedAt      string    `json:"created_at"`
}

// RunFilter filters queries for /api/runs and /api/runs.csv.
type RunFilter struct {
	Limit int
	Date  string // YYYY-MM-DD
	Bib   int    // > 0 to filter by bib
}

// DailyBest holds the fastest FINISH run since max(today 00:00 local, best_time_reset_at).
type DailyBest struct {
	Bib           int    `json:"bib"`
	ElapsedMs     int64  `json:"elapsed_ms"`
	FormattedTime string `json:"formatted_time"`
	RunNumber     int    `json:"run_number"`
	CreatedAt     string `json:"created_at,omitempty"`
}

const (
	metaKeyBestResetAt = "best_time_reset_at"
	tsFormatMicro      = "2006-01-02T15:04:05.000000Z07:00"
)

// Store wraps the pure-Go SQLite database in WAL mode.
type Store struct {
	db      *sql.DB
	mu      sync.Mutex
	lastRun int
}

// Open opens (or creates) the SQLite database at dbPath, enables WAL mode and busy_timeout,
// applies the schema, and initializes the monotonic run_number counter.
func Open(dbPath string) (*Store, error) {
	if dbPath != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create db directory: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}

	// Allow concurrent reads in WAL mode while keeping writer pool modest for embedded ARM64.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)

	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA busy_timeout=5000;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %q: %w", p, err)
		}
	}

	schema := `
CREATE TABLE IF NOT EXISTS runs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	run_number INTEGER NOT NULL,
	bib INTEGER NOT NULL,
	started_at TEXT NOT NULL DEFAULT '',
	finished_at TEXT NOT NULL DEFAULT '',
	elapsed_ms INTEGER,
	formatted_time TEXT NOT NULL,
	status TEXT NOT NULL,
	camera_mode TEXT NOT NULL DEFAULT '',
	raw_start_frame TEXT NOT NULL DEFAULT '',
	raw_finish_frame TEXT NOT NULL DEFAULT '',
	raw_rr_frame TEXT NOT NULL DEFAULT '',
	notes TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_runs_created_at ON runs(created_at);
CREATE INDEX IF NOT EXISTS idx_runs_run_number ON runs(run_number);
CREATE INDEX IF NOT EXISTS idx_runs_bib ON runs(bib);
`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init schema: %w", err)
	}

	var maxRun sql.NullInt64
	if err := db.QueryRow(`SELECT COALESCE(MAX(run_number), 0) FROM runs`).Scan(&maxRun); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("query max run_number: %w", err)
	}

	return &Store{
		db:      db,
		lastRun: int(maxRun.Int64),
	}, nil
}

// NextRunNumber allocates the next sequential run number safely across concurrent runners.
func (s *Store) NextRunNumber() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastRun++
	return s.lastRun
}

// InsertRun persists a completed, timed-out, or aborted run and populates rec.ID and rec.CreatedAt.
func (s *Store) InsertRun(ctx context.Context, rec *RunRecord) (int64, error) {
	if rec.CreatedAt == "" {
		rec.CreatedAt = time.Now().Format(tsFormatMicro)
	}
	if rec.RunNumber <= 0 {
		rec.RunNumber = s.NextRunNumber()
	}

	var elapsed sql.NullInt64
	if rec.ElapsedMs != nil {
		elapsed = sql.NullInt64{Int64: *rec.ElapsedMs, Valid: true}
	}

	res, err := s.db.ExecContext(ctx, `
		INSERT INTO runs (
			run_number, bib, started_at, finished_at, elapsed_ms,
			formatted_time, status, camera_mode,
			raw_start_frame, raw_finish_frame, raw_rr_frame, notes, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.RunNumber,
		rec.Bib,
		rec.StartedAt,
		rec.FinishedAt,
		elapsed,
		rec.FormattedTime,
		string(rec.Status),
		rec.CameraMode,
		rec.RawStartFrame,
		rec.RawFinishFrame,
		rec.RawRRFrame,
		rec.Notes,
		rec.CreatedAt,
	)
	if err != nil {
		return 0, fmt.Errorf("insert run: %w", err)
	}

	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	rec.ID = id
	return id, nil
}

// UpdateRunFinishFrame enriches an already-stored RR finish with the subsequent TN finish frame.
func (s *Store) UpdateRunFinishFrame(ctx context.Context, id int64, rawFinishFrame string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE runs
		SET raw_finish_frame = ?
		WHERE id = ?`,
		rawFinishFrame, id,
	)
	if err != nil {
		return fmt.Errorf("update raw_finish_frame for run %d: %w", id, err)
	}
	return nil
}

// UpdateRunRRFrame enriches an already-stored TN finish with the official RR net time and raw frame.
func (s *Store) UpdateRunRRFrame(ctx context.Context, id int64, rawRRFrame string, elapsedMs int64, formattedTime string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE runs
		SET raw_rr_frame = ?, elapsed_ms = ?, formatted_time = ?
		WHERE id = ?`,
		rawRRFrame, elapsedMs, formattedTime, id,
	)
	if err != nil {
		return fmt.Errorf("update raw_rr_frame for run %d: %w", id, err)
	}
	return nil
}

// ListRuns queries runs ordered newest-first, supporting optional date, bib, and limit filters.
func (s *Store) ListRuns(ctx context.Context, filter RunFilter) ([]RunRecord, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 5000 {
		limit = 5000
	}

	var conds []string
	var args []any

	if date := strings.TrimSpace(filter.Date); date != "" {
		conds = append(conds, "substr(created_at, 1, 10) = ?")
		args = append(args, date)
	}
	if filter.Bib > 0 {
		conds = append(conds, "bib = ?")
		args = append(args, filter.Bib)
	}

	query := `
		SELECT id, run_number, bib, started_at, finished_at, elapsed_ms,
		       formatted_time, status, camera_mode,
		       raw_start_frame, raw_finish_frame, raw_rr_frame, notes, created_at
		FROM runs`
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query runs: %w", err)
	}
	defer rows.Close()

	out := make([]RunRecord, 0, 32)
	for rows.Next() {
		var rec RunRecord
		var elapsed sql.NullInt64
		var statusStr string
		if err := rows.Scan(
			&rec.ID,
			&rec.RunNumber,
			&rec.Bib,
			&rec.StartedAt,
			&rec.FinishedAt,
			&elapsed,
			&rec.FormattedTime,
			&statusStr,
			&rec.CameraMode,
			&rec.RawStartFrame,
			&rec.RawFinishFrame,
			&rec.RawRRFrame,
			&rec.Notes,
			&rec.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		if elapsed.Valid {
			v := elapsed.Int64
			rec.ElapsedMs = &v
		}
		rec.Status = RunStatus(statusStr)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate runs: %w", err)
	}
	return out, nil
}

// ResetBestTime persists best_time_reset_at in the SQLite meta table so it survives daemon restarts.
func (s *Store) ResetBestTime(ctx context.Context, at time.Time) error {
	val := at.Format(tsFormatMicro)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO meta (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		metaKeyBestResetAt, val,
	)
	if err != nil {
		return fmt.Errorf("persist %s: %w", metaKeyBestResetAt, err)
	}
	return nil
}

// GetBestTimeResetAt returns the persisted best_time_reset_at timestamp if present.
func (s *Store) GetBestTimeResetAt(ctx context.Context) (time.Time, bool, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaKeyBestResetAt).Scan(&raw)
	if err == sql.ErrNoRows {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read %s: %w", metaKeyBestResetAt, err)
	}
	t, parseErr := time.Parse(time.RFC3339Nano, raw)
	if parseErr != nil {
		return time.Time{}, false, fmt.Errorf("parse %s %q: %w", metaKeyBestResetAt, raw, parseErr)
	}
	return t, true, nil
}

// GetDailyBest returns the lowest elapsed_ms FINISH run since max(today 00:00 local, best_time_reset_at).
// Returns (nil, nil) if no qualifying run exists yet.
func (s *Store) GetDailyBest(ctx context.Context, now time.Time) (*DailyBest, error) {
	loc := now.Location()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	cutoff := midnight
	strictAfter := false

	if resetAt, ok, err := s.GetBestTimeResetAt(ctx); err == nil && ok && resetAt.After(cutoff) {
		cutoff = resetAt
		strictAfter = true
	}

	todayPrefix := now.Format("2006-01-02")
	rows, err := s.db.QueryContext(ctx, `
		SELECT bib, elapsed_ms, formatted_time, run_number, created_at
		FROM runs
		WHERE status = 'FINISH'
		  AND elapsed_ms IS NOT NULL
		  AND elapsed_ms > 0
		  AND substr(created_at, 1, 10) = ?
		ORDER BY elapsed_ms ASC, id ASC`,
		todayPrefix,
	)
	if err != nil {
		return nil, fmt.Errorf("query daily best: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var best DailyBest
		if err := rows.Scan(&best.Bib, &best.ElapsedMs, &best.FormattedTime, &best.RunNumber, &best.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan daily best: %w", err)
		}
		created, err := time.Parse(time.RFC3339Nano, best.CreatedAt)
		if err != nil {
			continue
		}
		if strictAfter {
			if !created.After(cutoff) {
				continue
			}
		} else {
			if created.Before(cutoff) {
				continue
			}
		}
		return &best, nil
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate daily best: %w", err)
	}
	return nil, nil
}

// WriteRunsCSV writes runs as UTF-8 BOM CSV for direct Excel / race-software import.
func WriteRunsCSV(w io.Writer, runs []RunRecord) error {
	// Write UTF-8 BOM
	if _, err := w.Write([]byte{0xEF, 0xBB, 0xBF}); err != nil {
		return err
	}

	cw := csv.NewWriter(w)
	header := []string{
		"id",
		"run_number",
		"bib",
		"started_at",
		"finished_at",
		"elapsed_ms",
		"formatted_time",
		"status",
		"camera_mode",
		"raw_start_frame",
		"raw_finish_frame",
		"raw_rr_frame",
		"notes",
		"created_at",
	}
	if err := cw.Write(header); err != nil {
		return err
	}

	for _, r := range runs {
		elapsedStr := ""
		if r.ElapsedMs != nil {
			elapsedStr = strconv.FormatInt(*r.ElapsedMs, 10)
		}
		row := []string{
			strconv.FormatInt(r.ID, 10),
			strconv.Itoa(r.RunNumber),
			strconv.Itoa(r.Bib),
			r.StartedAt,
			r.FinishedAt,
			elapsedStr,
			r.FormattedTime,
			string(r.Status),
			r.CameraMode,
			r.RawStartFrame,
			r.RawFinishFrame,
			r.RawRRFrame,
			r.Notes,
			r.CreatedAt,
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// Close cleanly closes the SQLite database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

