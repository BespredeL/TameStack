package db

import (
	"context"
	"time"
)

// ServerMetricPoint represents a single recorded telemetry sample for a server.
type ServerMetricPoint struct {
	ID          int64     `json:"id"`
	ServerID    string    `json:"server_id"`
	CPUPercent  float64   `json:"cpu_percent"`
	RAMPercent  float64   `json:"ram_percent"`
	DiskPercent float64   `json:"disk_percent"`
	Load1       float64   `json:"load_1"`
	Load5       float64   `json:"load_5"`
	Load15      float64   `json:"load_15"`
	RecordedAt  time.Time `json:"recorded_at"`
}

// SaveServerMetricPoint persists a telemetry snapshot for a server.
func (d *DB) SaveServerMetricPoint(ctx context.Context, p *ServerMetricPoint) error {
	if p.RecordedAt.IsZero() {
		p.RecordedAt = time.Now().UTC()
	}
	_, err := d.ExecContext(ctx, `
		INSERT INTO server_metrics_history (server_id, cpu_percent, ram_percent, disk_percent, load_1, load_5, load_15, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, p.ServerID, p.CPUPercent, p.RAMPercent, p.DiskPercent, p.Load1, p.Load5, p.Load15, p.RecordedAt)
	return err
}

// ListServerMetricsHistory returns telemetry points for serverID from the last `hours`.
func (d *DB) ListServerMetricsHistory(ctx context.Context, serverID string, hours int) ([]*ServerMetricPoint, error) {
	if hours <= 0 {
		hours = 24
	}
	if hours > 24*30 {
		hours = 24 * 30
	}
	since := time.Now().UTC().Add(-time.Duration(hours) * time.Hour)
	rows, err := d.QueryContext(ctx, `
		SELECT id, server_id, cpu_percent, ram_percent, disk_percent, load_1, load_5, load_15, recorded_at
		FROM server_metrics_history
		WHERE server_id = ? AND recorded_at >= ?
		ORDER BY recorded_at ASC
	`, serverID, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pts []*ServerMetricPoint
	for rows.Next() {
		p := &ServerMetricPoint{}
		if err := rows.Scan(&p.ID, &p.ServerID, &p.CPUPercent, &p.RAMPercent, &p.DiskPercent, &p.Load1, &p.Load5, &p.Load15, &p.RecordedAt); err != nil {
			return nil, err
		}
		pts = append(pts, p)
	}
	return pts, rows.Err()
}
