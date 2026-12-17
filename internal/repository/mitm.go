package repository

import (
	"context"
	"fmt"
	"strings"

	"github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

// LoadMITMAliases returns all configured per-tool MITM model alias mappings.
func (s *Store) LoadMITMAliases(ctx context.Context) (map[mitm.Tool]map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tool, alias, target_model FROM mitm_aliases ORDER BY tool, alias`)
	if err != nil {
		return nil, fmt.Errorf("load mitm aliases: %w", err)
	}
	defer rows.Close()

	out := make(map[mitm.Tool]map[string]string)
	for rows.Next() {
		var toolName, alias, target string
		if err := rows.Scan(&toolName, &alias, &target); err != nil {
			return nil, fmt.Errorf("scan mitm alias: %w", err)
		}
		tool := mitm.Tool(toolName)
		if !tool.Valid() {
			continue
		}
		if out[tool] == nil {
			out[tool] = make(map[string]string)
		}
		out[tool][alias] = target
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mitm aliases: %w", err)
	}
	return out, nil
}

// SetMITMAliases replaces all alias mappings for a single tool atomically.
func (s *Store) SetMITMAliases(ctx context.Context, tool mitm.Tool, aliases map[string]string) error {
	if !tool.Valid() {
		return fmt.Errorf("invalid mitm tool %q", tool)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin mitm alias tx: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM mitm_aliases WHERE tool = ?`, string(tool)); err != nil {
		return fmt.Errorf("clear mitm aliases for %q: %w", tool, err)
	}
	for alias, target := range aliases {
		a := strings.TrimSpace(alias)
		t := strings.TrimSpace(target)
		if a == "" || t == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO mitm_aliases(tool, alias, target_model) VALUES (?, ?, ?)`,
			string(tool), a, t,
		); err != nil {
			return fmt.Errorf("insert mitm alias %q for %q: %w", a, tool, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit mitm aliases: %w", err)
	}
	return nil
}

// LoadMITMDNS returns persisted per-tool DNS activation flags.
func (s *Store) LoadMITMDNS(ctx context.Context) (map[mitm.Tool]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tool, enabled FROM mitm_tool_dns`)
	if err != nil {
		return nil, fmt.Errorf("load mitm dns state: %w", err)
	}
	defer rows.Close()

	out := make(map[mitm.Tool]bool)
	for rows.Next() {
		var toolName string
		var enabled int
		if err := rows.Scan(&toolName, &enabled); err != nil {
			return nil, fmt.Errorf("scan mitm dns state: %w", err)
		}
		tool := mitm.Tool(toolName)
		if tool.Valid() {
			out[tool] = enabled != 0
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mitm dns state: %w", err)
	}
	return out, nil
}

// SetMITMDNS persists the DNS activation flag for a tool.
func (s *Store) SetMITMDNS(ctx context.Context, tool mitm.Tool, enabled bool) error {
	if !tool.Valid() {
		return fmt.Errorf("invalid mitm tool %q", tool)
	}
	val := 0
	if enabled {
		val = 1
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO mitm_tool_dns(tool, enabled) VALUES (?, ?)
		 ON CONFLICT(tool) DO UPDATE SET enabled = excluded.enabled`,
		string(tool), val,
	); err != nil {
		return fmt.Errorf("save mitm dns state for %q: %w", tool, err)
	}
	return nil
}
