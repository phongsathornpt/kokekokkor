package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/phongsathornpt/kokekokkor/internal/domain/requestlog"
)

// requestLogArchiveRetention bounds the SQLite history table so persistent logs
// cannot grow without limit. The live ring remains the newest 500 entries.
const (
	requestLogArchiveRetention = 5000
	requestLogTrimInterval     = 64
)

// SaveRequestLog upserts one live/archived entry and trims rows beyond the
// bounded archive retention window.
func (s *Store) SaveRequestLog(ctx context.Context, entry requestlog.Entry) error {
	if entry.ID == "" {
		return fmt.Errorf("request log id must not be empty")
	}
	route := entry.Route
	if route == nil {
		route = []requestlog.Attempt{}
	}
	routeJSON, err := json.Marshal(route)
	if err != nil {
		return fmt.Errorf("encode request log route: %w", err)
	}
	stream := 0
	if entry.Stream {
		stream = 1
	}
	timestamp := entry.Timestamp.UTC()
	if timestamp.IsZero() {
		timestamp = time.Now().UTC()
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO request_logs (
			id, timestamp_ns, request_id, method, endpoint, protocol, source, model,
			stream, route, provider_id, provider_protocol, upstream_model, status,
			status_code, duration_ns, bytes, error
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			timestamp_ns = excluded.timestamp_ns,
			request_id = excluded.request_id,
			method = excluded.method,
			endpoint = excluded.endpoint,
			protocol = excluded.protocol,
			source = excluded.source,
			model = excluded.model,
			stream = excluded.stream,
			route = excluded.route,
			provider_id = excluded.provider_id,
			provider_protocol = excluded.provider_protocol,
			upstream_model = excluded.upstream_model,
			status = excluded.status,
			status_code = excluded.status_code,
			duration_ns = excluded.duration_ns,
			bytes = excluded.bytes,
			error = excluded.error
	`,
		entry.ID,
		timestamp.UnixNano(),
		entry.RequestID,
		entry.Method,
		entry.Endpoint,
		entry.Protocol,
		entry.Source,
		entry.Model,
		stream,
		routeJSON,
		entry.ProviderID,
		entry.ProviderProtocol,
		entry.UpstreamModel,
		entry.Status,
		entry.StatusCode,
		entry.Duration.Nanoseconds(),
		entry.Bytes,
		entry.Error,
	); err != nil {
		return fmt.Errorf("upsert request log %q: %w", entry.ID, err)
	}
	if s.logWrites.Add(1)%requestLogTrimInterval == 0 {
		if _, err := s.db.ExecContext(ctx, `
			DELETE FROM request_logs
			WHERE rowid IN (
				SELECT rowid FROM request_logs
				ORDER BY timestamp_ns DESC, rowid DESC
				LIMIT -1 OFFSET ?
			)
		`, requestLogArchiveRetention); err != nil {
			return fmt.Errorf("trim request log archive: %w", err)
		}
	}
	return nil
}

// LoadRequestLogs returns persisted entries newest-first.
func (s *Store) LoadRequestLogs(ctx context.Context) ([]requestlog.Entry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, timestamp_ns, request_id, method, endpoint, protocol, source, model,
			stream, route, provider_id, provider_protocol, upstream_model, status,
			status_code, duration_ns, bytes, error
		FROM request_logs
		ORDER BY timestamp_ns DESC, rowid DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("load request logs: %w", err)
	}
	defer rows.Close()

	var entries []requestlog.Entry
	for rows.Next() {
		entry, err := scanRequestLog(rows)
		if err != nil {
			return nil, fmt.Errorf("scan request log: %w", err)
		}
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate request logs: %w", err)
	}
	return entries, nil
}

// LoadRequestLog returns one persisted entry by ID.
func (s *Store) LoadRequestLog(ctx context.Context, id string) (requestlog.Entry, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, timestamp_ns, request_id, method, endpoint, protocol, source, model,
			stream, route, provider_id, provider_protocol, upstream_model, status,
			status_code, duration_ns, bytes, error
		FROM request_logs
		WHERE id = ?
	`, id)
	entry, err := scanRequestLog(row)
	if errors.Is(err, sql.ErrNoRows) {
		return requestlog.Entry{}, false, nil
	}
	if err != nil {
		return requestlog.Entry{}, false, fmt.Errorf("load request log %q: %w", id, err)
	}
	return entry, true, nil
}

type requestLogScanner interface {
	Scan(...any) error
}

func scanRequestLog(scanner requestLogScanner) (requestlog.Entry, error) {
	var entry requestlog.Entry
	var timestampNS int64
	var stream int
	var routeJSON []byte
	var durationNS int64
	if err := scanner.Scan(
		&entry.ID,
		&timestampNS,
		&entry.RequestID,
		&entry.Method,
		&entry.Endpoint,
		&entry.Protocol,
		&entry.Source,
		&entry.Model,
		&stream,
		&routeJSON,
		&entry.ProviderID,
		&entry.ProviderProtocol,
		&entry.UpstreamModel,
		&entry.Status,
		&entry.StatusCode,
		&durationNS,
		&entry.Bytes,
		&entry.Error,
	); err != nil {
		return requestlog.Entry{}, err
	}
	entry.Timestamp = time.Unix(0, timestampNS).UTC()
	entry.Stream = stream != 0
	entry.Duration = time.Duration(durationNS)
	if len(routeJSON) > 0 {
		if err := json.Unmarshal(routeJSON, &entry.Route); err != nil {
			return requestlog.Entry{}, fmt.Errorf("decode request log route: %w", err)
		}
	}
	return entry, nil
}
