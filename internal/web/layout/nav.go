package layout

import (
	"fmt"
	"strconv"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

// NavGroup and NavItem are the rendered navigation shapes derived from the
// central registry below.
type NavGroup struct {
	Label string
	Items []NavItem
}

type NavItem struct {
	ID          string
	Label       string
	Href        string
	Current     bool
	ShowBadge   bool
	Badge       string
	BadgeAccent bool
	DotTone     string
}

type navEntry struct {
	id      string
	label   string
	href    string
	group   string
	visible func(model.Chrome) bool
	badge   func(model.Chrome) string
	accent  func(model.Chrome) bool
	dotTone string
}

var navGroupOrder = []string{"Workspace", "System"}

var navRegistry = []navEntry{
	{
		id:    "overview",
		label: "Overview",
		href:  "/admin",
		group: "Workspace",
		badge: func(c model.Chrome) string {
			return fmt.Sprintf("%d/%d", c.ProviderEnabled, c.ProviderTotal)
		},
	},
	{
		id:    "providers",
		label: "Providers",
		href:  "/admin/providers",
		group: "Workspace",
		badge: func(c model.Chrome) string { return strconv.Itoa(c.ProviderTotal) },
	},
	{
		id:    "routes",
		label: "Routes & Defaults",
		href:  "/admin/routes",
		group: "Workspace",
		badge: func(c model.Chrome) string { return strconv.Itoa(c.RouteTotal) },
	},
	{
		id:      "mitm",
		label:   "MITM Interception",
		href:    "/admin/mitm",
		group:   "Workspace",
		visible: func(c model.Chrome) bool { return c.MITMConfigured },
		badge: func(c model.Chrome) string {
			if c.MITMRunning {
				return "On"
			}
			return "Off"
		},
		accent: func(c model.Chrome) bool { return c.MITMRunning },
	},
	{
		id:      "diagnostics",
		label:   "Diagnostics",
		href:    "/admin/diagnostics",
		group:   "System",
		dotTone: "ok",
	},
	{
		id:      "logs",
		label:   "Live Logs",
		href:    "/admin/logs",
		group:   "System",
		dotTone: "info",
	},
}

// NavGroups returns visible navigation entries grouped for sidebar/mobile menu.
func NavGroups(chrome model.Chrome) []NavGroup {
	groups := make([]NavGroup, 0, len(navGroupOrder))
	for _, groupLabel := range navGroupOrder {
		group := NavGroup{Label: groupLabel}
		for _, entry := range navRegistry {
			if entry.group != groupLabel {
				continue
			}
			if entry.visible != nil && !entry.visible(chrome) {
				continue
			}
			item := NavItem{
				ID:      entry.id,
				Label:   entry.label,
				Href:    entry.href,
				Current: chrome.ActiveSection == entry.id,
				DotTone: entry.dotTone,
			}
			if entry.badge != nil {
				item.ShowBadge = true
				item.Badge = entry.badge(chrome)
			}
			if entry.accent != nil {
				item.BadgeAccent = entry.accent(chrome)
			}
			group.Items = append(group.Items, item)
		}
		if len(group.Items) > 0 {
			groups = append(groups, group)
		}
	}
	return groups
}

// SectionLabel returns the display title for the active section.
func SectionLabel(section string) string {
	for _, entry := range navRegistry {
		if entry.id == section {
			return entry.label
		}
	}
	return ""
}
