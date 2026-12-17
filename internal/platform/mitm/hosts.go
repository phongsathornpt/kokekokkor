// Package mitm provides OS-level hosts file management, trust-store
// installation, DNS cache flushing, and privilege inspection for MITM mode.
package mitm

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	domainmitm "github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
)

const markerPrefix = "# kokekokkor-mitm:"

// CheckHostsStatus inspects hostsPath and reports whether every host for each
// MITM tool is currently mapped to 127.0.0.1.
func CheckHostsStatus(hostsPath string) map[domainmitm.Tool]bool {
	tools := domainmitm.AllTools()
	status := make(map[domainmitm.Tool]bool, len(tools))
	raw, err := os.ReadFile(hostsPath)
	if err != nil {
		for _, t := range tools {
			status[t.ID] = false
		}
		return status
	}
	lines := strings.Split(string(raw), "\n")
	for _, t := range tools {
		allPresent := len(t.Hosts) > 0
		for _, host := range t.Hosts {
			if !hasLoopbackMapping(lines, host) {
				allPresent = false
				break
			}
		}
		status[t.ID] = allPresent
	}
	return status
}

func hasLoopbackMapping(lines []string, host string) bool {
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "127.0.0.1" {
			continue
		}
		for _, f := range fields[1:] {
			if strings.EqualFold(f, host) {
				return true
			}
		}
	}
	return false
}

// AddHostsEntries appends 127.0.0.1 entries for tool's hosts if not already
// present, tagging each added line with `# kokekokkor-mitm:<tool>`.
func AddHostsEntries(hostsPath string, tool domainmitm.Tool) (bool, error) {
	hosts := domainmitm.Hosts(tool)
	if len(hosts) == 0 {
		return false, fmt.Errorf("unknown mitm tool %q", tool)
	}
	raw, err := os.ReadFile(hostsPath)
	if err != nil {
		return false, fmt.Errorf("read hosts file %q: %w", hostsPath, err)
	}
	eol := lineEnding(string(raw))
	lines := splitLinesNormalized(string(raw))
	var toAdd []string
	for _, host := range hosts {
		if !hasLoopbackMapping(lines, host) {
			toAdd = append(toAdd, fmt.Sprintf("127.0.0.1 %s %s%s", host, markerPrefix, tool))
		}
	}
	if len(toAdd) == 0 {
		return false, nil
	}
	lines = append(lines, toAdd...)
	next := joinLinesNormalized(lines, eol)
	if err := writeHostsAtomic(hostsPath, next); err != nil {
		return false, err
	}
	return true, nil
}

// RemoveHostsEntries removes all lines tagged for tool (or matching tool's
// hosts mapped to 127.0.0.1) from hostsPath.
func RemoveHostsEntries(hostsPath string, tool domainmitm.Tool) (bool, error) {
	hosts := domainmitm.Hosts(tool)
	if len(hosts) == 0 {
		return false, fmt.Errorf("unknown mitm tool %q", tool)
	}
	return filterHostsEntries(hostsPath, func(line string) bool {
		if strings.Contains(line, markerPrefix+string(tool)) {
			return false
		}
		for _, host := range hosts {
			if hasLoopbackMapping([]string{line}, host) {
				return false
			}
		}
		return true
	})
}

// RemoveAllHostsEntries strips all kokekokkor MITM hosts entries across tools.
func RemoveAllHostsEntries(hostsPath string) (bool, error) {
	allHosts := domainmitm.AllTargetHosts()
	return filterHostsEntries(hostsPath, func(line string) bool {
		if strings.Contains(line, markerPrefix) {
			return false
		}
		for _, host := range allHosts {
			if hasLoopbackMapping([]string{line}, host) {
				return false
			}
		}
		return true
	})
}

func filterHostsEntries(hostsPath string, keep func(string) bool) (bool, error) {
	raw, err := os.ReadFile(hostsPath)
	if err != nil {
		return false, fmt.Errorf("read hosts file %q: %w", hostsPath, err)
	}
	eol := lineEnding(string(raw))
	lines := splitLinesNormalized(string(raw))
	filtered := make([]string, 0, len(lines))
	changed := false
	for _, line := range lines {
		if keep(line) {
			filtered = append(filtered, line)
		} else {
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	next := joinLinesNormalized(filtered, eol)
	if err := writeHostsAtomic(hostsPath, next); err != nil {
		return false, err
	}
	return true, nil
}

func lineEnding(content string) string {
	if runtime.GOOS == "windows" || strings.Contains(content, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func splitLinesNormalized(content string) []string {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = strings.TrimRight(normalized, "\n")
	if normalized == "" {
		return nil
	}
	return strings.Split(normalized, "\n")
}

func joinLinesNormalized(lines []string, eol string) string {
	if len(lines) == 0 {
		return eol
	}
	return strings.Join(lines, eol) + eol
}

func writeHostsAtomic(hostsPath, content string) error {
	dir := filepath.Dir(hostsPath)
	tmp, err := os.CreateTemp(dir, ".kokekokkor-hosts-*")
	if err == nil {
		tmpName := tmp.Name()
		_, writeErr := tmp.WriteString(content)
		closeErr := tmp.Close()
		if writeErr == nil && closeErr == nil {
			if renameErr := os.Rename(tmpName, hostsPath); renameErr == nil {
				return nil
			}
		}
		_ = os.Remove(tmpName)
	}
	// Fallback for bind-mounted /etc/hosts in containers where Rename returns EBUSY/EXDEV.
	if err := os.WriteFile(hostsPath, []byte(content), 0o644); err != nil {
		return fmt.Errorf("write hosts file %q: %w", hostsPath, err)
	}
	return nil
}
