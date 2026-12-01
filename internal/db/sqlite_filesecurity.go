package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// FileSecurityExclusionRecord represents a path pattern excluded from security scanning.
type FileSecurityExclusionRecord struct {
	ID        string    `json:"id"`
	ServerID  string    `json:"server_id"`
	Pattern   string    `json:"pattern"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
}

// FileSecuritySnapshotRecord represents a saved file integrity baseline.
type FileSecuritySnapshotRecord struct {
	ID             string    `json:"id"`
	ServerID       string    `json:"server_id"`
	SiteID         string    `json:"site_id"`
	Name           string    `json:"name"`
	BasePath       string    `json:"base_path"`
	FilesCount     int       `json:"files_count"`
	TotalSizeBytes int64     `json:"total_size_bytes"`
	ManifestJSON   string    `json:"manifest_json"`
	CreatedAt      time.Time `json:"created_at"`
}

// FileSecuritySignatureRecord represents a user-defined heuristic regex signature.
type FileSecuritySignatureRecord struct {
	ID          string    `json:"id"`
	ServerID    string    `json:"server_id"`
	Name        string    `json:"name"`
	Pattern     string    `json:"pattern"`
	ThreatLevel string    `json:"threat_level"` // "malicious", "suspicious"
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// FileSecurityQuarantineRecord represents a quarantined file on a server.
type FileSecurityQuarantineRecord struct {
	ID             string    `json:"id"`
	ServerID       string    `json:"server_id"`
	OriginalPath   string    `json:"original_path"`
	QuarantinePath string    `json:"quarantine_path"`
	Permissions    string    `json:"permissions"`
	Owner          string    `json:"owner"`
	SizeBytes      int64     `json:"size_bytes"`
	Reasons        string    `json:"reasons"`
	CreatedAt      time.Time `json:"created_at"`
}

// FileSecurityHistoryRecord represents a scan or snapshot comparison summary.
type FileSecurityHistoryRecord struct {
	ID          string    `json:"id"`
	ServerID    string    `json:"server_id"`
	ScanType    string    `json:"scan_type"` // "scan" | "snapshot_diff"
	BasePath    string    `json:"base_path"`
	Summary     string    `json:"summary"`
	ThreatCount int       `json:"threat_count"`
	FilesCount  int       `json:"files_count"`
	DurationMs  int64     `json:"duration_ms"`
	CreatedAt   time.Time `json:"created_at"`
}

// SaveFileSecurityExclusion inserts or updates an exclusion.
func (d *DB) SaveFileSecurityExclusion(ctx context.Context, e *FileSecurityExclusionRecord) error {
	if e.ID == "" {
		e.ID = uuid.New().String()
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}

	query := `
		INSERT INTO file_security_exclusions (id, server_id, pattern, reason, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			pattern = excluded.pattern,
			reason = excluded.reason;
	`
	_, err := d.ExecContext(ctx, query, e.ID, e.ServerID, e.Pattern, e.Reason, e.CreatedAt)
	if err != nil {
		return fmt.Errorf("failed to save file security exclusion: %w", err)
	}
	return nil
}

// ListFileSecurityExclusions returns all exclusions for a server.
func (d *DB) ListFileSecurityExclusions(ctx context.Context, serverID string) ([]*FileSecurityExclusionRecord, error) {
	query := `
		SELECT id, server_id, pattern, reason, created_at
		FROM file_security_exclusions
		WHERE server_id = ?
		ORDER BY created_at DESC;
	`
	rows, err := d.QueryContext(ctx, query, serverID)
	if err != nil {
		return nil, fmt.Errorf("failed to list file security exclusions: %w", err)
	}
	defer rows.Close()

	var result []*FileSecurityExclusionRecord
	for rows.Next() {
		var e FileSecurityExclusionRecord
		if err := rows.Scan(&e.ID, &e.ServerID, &e.Pattern, &e.Reason, &e.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, &e)
	}
	return result, rows.Err()
}

// DeleteFileSecurityExclusion deletes an exclusion by ID.
func (d *DB) DeleteFileSecurityExclusion(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, "DELETE FROM file_security_exclusions WHERE id = ?;", id)
	if err != nil {
		return fmt.Errorf("failed to delete file security exclusion: %w", err)
	}
	return nil
}

// SaveFileSecuritySnapshot saves a baseline snapshot with its manifest.
func (d *DB) SaveFileSecuritySnapshot(ctx context.Context, s *FileSecuritySnapshotRecord) error {
	if s.ID == "" {
		s.ID = uuid.New().String()
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now()
	}

	query := `
		INSERT INTO file_security_snapshots (id, server_id, site_id, name, base_path, files_count, total_size_bytes, manifest_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			files_count = excluded.files_count,
			total_size_bytes = excluded.total_size_bytes,
			manifest_json = excluded.manifest_json;
	`
	_, err := d.ExecContext(ctx, query, s.ID, s.ServerID, s.SiteID, s.Name, s.BasePath, s.FilesCount, s.TotalSizeBytes, s.ManifestJSON, s.CreatedAt)
	if err != nil {
		return fmt.Errorf("failed to save file security snapshot: %w", err)
	}
	return nil
}

// ListFileSecuritySnapshots returns snapshots for a server without large manifest_json.
func (d *DB) ListFileSecuritySnapshots(ctx context.Context, serverID string) ([]*FileSecuritySnapshotRecord, error) {
	query := `
		SELECT id, server_id, site_id, name, base_path, files_count, total_size_bytes, created_at
		FROM file_security_snapshots
		WHERE server_id = ?
		ORDER BY created_at DESC;
	`
	rows, err := d.QueryContext(ctx, query, serverID)
	if err != nil {
		return nil, fmt.Errorf("failed to list file security snapshots: %w", err)
	}
	defer rows.Close()

	var result []*FileSecuritySnapshotRecord
	for rows.Next() {
		var s FileSecuritySnapshotRecord
		if err := rows.Scan(&s.ID, &s.ServerID, &s.SiteID, &s.Name, &s.BasePath, &s.FilesCount, &s.TotalSizeBytes, &s.CreatedAt); err != nil {
			return nil, err
		}
		result = append(result, &s)
	}
	return result, rows.Err()
}

// GetFileSecuritySnapshot returns a snapshot with its full manifest_json.
func (d *DB) GetFileSecuritySnapshot(ctx context.Context, id string) (*FileSecuritySnapshotRecord, error) {
	query := `
		SELECT id, server_id, site_id, name, base_path, files_count, total_size_bytes, manifest_json, created_at
		FROM file_security_snapshots
		WHERE id = ?;
	`
	var s FileSecuritySnapshotRecord
	err := d.QueryRowContext(ctx, query, id).Scan(
		&s.ID, &s.ServerID, &s.SiteID, &s.Name, &s.BasePath, &s.FilesCount, &s.TotalSizeBytes, &s.ManifestJSON, &s.CreatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get file security snapshot: %w", err)
	}
	return &s, nil
}

// DeleteFileSecuritySnapshot deletes a snapshot.
func (d *DB) DeleteFileSecuritySnapshot(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, "DELETE FROM file_security_snapshots WHERE id = ?;", id)
	if err != nil {
		return fmt.Errorf("failed to delete file security snapshot: %w", err)
	}
	return nil
}

// SaveFileSecuritySignature inserts or updates a heuristic signature.
func (d *DB) SaveFileSecuritySignature(ctx context.Context, s *FileSecuritySignatureRecord) error {
	if s.ID == "" {
		s.ID = uuid.New().String()
	}
	if s.CreatedAt.IsZero() {
		s.CreatedAt = time.Now()
	}
	s.UpdatedAt = time.Now()
	if s.ThreatLevel == "" {
		s.ThreatLevel = "malicious"
	}

	query := `
		INSERT INTO file_security_signatures (id, server_id, name, pattern, threat_level, description, enabled, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			server_id = excluded.server_id,
			name = excluded.name,
			pattern = excluded.pattern,
			threat_level = excluded.threat_level,
			description = excluded.description,
			enabled = excluded.enabled,
			updated_at = excluded.updated_at;
	`
	enabledInt := 0
	if s.Enabled {
		enabledInt = 1
	}
	_, err := d.ExecContext(ctx, query, s.ID, s.ServerID, s.Name, s.Pattern, s.ThreatLevel, s.Description, enabledInt, s.CreatedAt, s.UpdatedAt)
	if err != nil {
		return fmt.Errorf("failed to save file security signature: %w", err)
	}
	return nil
}

// ListFileSecuritySignatures returns all signatures (both global and server-specific).
func (d *DB) ListFileSecuritySignatures(ctx context.Context, serverID string) ([]*FileSecuritySignatureRecord, error) {
	query := `
		SELECT id, server_id, name, pattern, threat_level, description, enabled, created_at, updated_at
		FROM file_security_signatures
		WHERE server_id = '' OR server_id = ?
		ORDER BY created_at ASC;
	`
	rows, err := d.QueryContext(ctx, query, serverID)
	if err != nil {
		return nil, fmt.Errorf("failed to list file security signatures: %w", err)
	}
	defer rows.Close()

	var result []*FileSecuritySignatureRecord
	for rows.Next() {
		var r FileSecuritySignatureRecord
		var enabledInt int
		if err := rows.Scan(&r.ID, &r.ServerID, &r.Name, &r.Pattern, &r.ThreatLevel, &r.Description, &enabledInt, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan file security signature: %w", err)
		}
		r.Enabled = (enabledInt == 1)
		result = append(result, &r)
	}
	return result, rows.Err()
}

// GetFileSecuritySignature returns a signature by ID.
func (d *DB) GetFileSecuritySignature(ctx context.Context, id string) (*FileSecuritySignatureRecord, error) {
	query := `
		SELECT id, server_id, name, pattern, threat_level, description, enabled, created_at, updated_at
		FROM file_security_signatures
		WHERE id = ?;
	`
	var r FileSecuritySignatureRecord
	var enabledInt int
	err := d.QueryRowContext(ctx, query, id).Scan(
		&r.ID, &r.ServerID, &r.Name, &r.Pattern, &r.ThreatLevel, &r.Description, &enabledInt, &r.CreatedAt, &r.UpdatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get file security signature: %w", err)
	}
	r.Enabled = (enabledInt == 1)
	return &r, nil
}

// DeleteFileSecuritySignature deletes a signature by ID.
func (d *DB) DeleteFileSecuritySignature(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, "DELETE FROM file_security_signatures WHERE id = ?;", id)
	if err != nil {
		return fmt.Errorf("failed to delete file security signature: %w", err)
	}
	return nil
}

// ToggleFileSecuritySignature enables or disables a signature.
func (d *DB) ToggleFileSecuritySignature(ctx context.Context, id string, enabled bool) error {
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	_, err := d.ExecContext(ctx, "UPDATE file_security_signatures SET enabled = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?;", enabledInt, id)
	if err != nil {
		return fmt.Errorf("failed to toggle file security signature: %w", err)
	}
	return nil
}

// SaveFileSecurityQuarantine inserts a quarantined file record.
func (d *DB) SaveFileSecurityQuarantine(ctx context.Context, q *FileSecurityQuarantineRecord) error {
	if q.ID == "" {
		q.ID = uuid.New().String()
	}
	if q.CreatedAt.IsZero() {
		q.CreatedAt = time.Now()
	}
	query := `
		INSERT INTO file_security_quarantine (id, server_id, original_path, quarantine_path, permissions, owner, size_bytes, reasons, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);
	`
	_, err := d.ExecContext(ctx, query, q.ID, q.ServerID, q.OriginalPath, q.QuarantinePath, q.Permissions, q.Owner, q.SizeBytes, q.Reasons, q.CreatedAt)
	if err != nil {
		return fmt.Errorf("failed to save file security quarantine record: %w", err)
	}
	return nil
}

// ListFileSecurityQuarantine returns quarantined files for a server.
func (d *DB) ListFileSecurityQuarantine(ctx context.Context, serverID string) ([]*FileSecurityQuarantineRecord, error) {
	query := `
		SELECT id, server_id, original_path, quarantine_path, permissions, owner, size_bytes, reasons, created_at
		FROM file_security_quarantine
		WHERE server_id = ?
		ORDER BY created_at DESC;
	`
	rows, err := d.QueryContext(ctx, query, serverID)
	if err != nil {
		return nil, fmt.Errorf("failed to list file security quarantine: %w", err)
	}
	defer rows.Close()

	var result []*FileSecurityQuarantineRecord
	for rows.Next() {
		var r FileSecurityQuarantineRecord
		if err := rows.Scan(&r.ID, &r.ServerID, &r.OriginalPath, &r.QuarantinePath, &r.Permissions, &r.Owner, &r.SizeBytes, &r.Reasons, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan file security quarantine: %w", err)
		}
		result = append(result, &r)
	}
	return result, rows.Err()
}

// GetFileSecurityQuarantine returns a quarantined file record by ID.
func (d *DB) GetFileSecurityQuarantine(ctx context.Context, id string) (*FileSecurityQuarantineRecord, error) {
	query := `
		SELECT id, server_id, original_path, quarantine_path, permissions, owner, size_bytes, reasons, created_at
		FROM file_security_quarantine
		WHERE id = ?;
	`
	var r FileSecurityQuarantineRecord
	err := d.QueryRowContext(ctx, query, id).Scan(
		&r.ID, &r.ServerID, &r.OriginalPath, &r.QuarantinePath, &r.Permissions, &r.Owner, &r.SizeBytes, &r.Reasons, &r.CreatedAt,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get file security quarantine: %w", err)
	}
	return &r, nil
}

// DeleteFileSecurityQuarantine deletes a quarantine record by ID.
func (d *DB) DeleteFileSecurityQuarantine(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, "DELETE FROM file_security_quarantine WHERE id = ?;", id)
	if err != nil {
		return fmt.Errorf("failed to delete file security quarantine: %w", err)
	}
	return nil
}

// SaveFileSecurityHistory saves a scan or snapshot comparison summary.
func (d *DB) SaveFileSecurityHistory(ctx context.Context, h *FileSecurityHistoryRecord) error {
	if h.ID == "" {
		h.ID = uuid.New().String()
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now()
	}
	query := `
		INSERT INTO file_security_history (id, server_id, scan_type, base_path, summary, threat_count, files_count, duration_ms, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);
	`
	_, err := d.ExecContext(ctx, query, h.ID, h.ServerID, h.ScanType, h.BasePath, h.Summary, h.ThreatCount, h.FilesCount, h.DurationMs, h.CreatedAt)
	if err != nil {
		return fmt.Errorf("failed to save file security history: %w", err)
	}
	return nil
}

// ListFileSecurityHistory returns recent scan/comparison history for a server.
func (d *DB) ListFileSecurityHistory(ctx context.Context, serverID string, limit int) ([]*FileSecurityHistoryRecord, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	query := `
		SELECT id, server_id, scan_type, base_path, summary, threat_count, files_count, duration_ms, created_at
		FROM file_security_history
		WHERE server_id = ?
		ORDER BY created_at DESC
		LIMIT ?;
	`
	rows, err := d.QueryContext(ctx, query, serverID, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to list file security history: %w", err)
	}
	defer rows.Close()

	var result []*FileSecurityHistoryRecord
	for rows.Next() {
		var r FileSecurityHistoryRecord
		if err := rows.Scan(&r.ID, &r.ServerID, &r.ScanType, &r.BasePath, &r.Summary, &r.ThreatCount, &r.FilesCount, &r.DurationMs, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan file security history: %w", err)
		}
		result = append(result, &r)
	}
	return result, rows.Err()
}

// DeleteFileSecurityHistory deletes a history entry by ID.
func (d *DB) DeleteFileSecurityHistory(ctx context.Context, id string) error {
	_, err := d.ExecContext(ctx, "DELETE FROM file_security_history WHERE id = ?;", id)
	if err != nil {
		return fmt.Errorf("failed to delete file security history: %w", err)
	}
	return nil
}
