package layout

import (
	"testing"

	"github.com/phongsathornpt/kokekokkor/internal/web/model"
)

func TestNavGroupsRegistryOrderVisibilityAndBadges(t *testing.T) {
	groups := NavGroups(model.Chrome{
		ActiveSection:   "providers",
		ProviderEnabled: 2,
		ProviderTotal:   3,
		RouteTotal:      4,
		MITMConfigured:  false,
	})
	if len(groups) != 2 || groups[0].Label != "Workspace" || groups[1].Label != "System" {
		t.Fatalf("groups = %+v", groups)
	}
	if got := len(groups[0].Items); got != 3 {
		t.Fatalf("workspace items = %d, want 3 (MITM hidden when unconfigured)", got)
	}
	overview := groups[0].Items[0]
	if overview.Badge != "2/3" || overview.Current {
		t.Errorf("overview item = %+v", overview)
	}
	providers := groups[0].Items[1]
	if providers.Label != "Providers" || !providers.Current || providers.Badge != "3" {
		t.Errorf("providers item = %+v", providers)
	}
	if got := groups[1].Items[0]; got.Label != "Diagnostics" || got.DotTone != "ok" {
		t.Errorf("diagnostics item = %+v", got)
	}
	if got := len(groups[1].Items); got != 2 {
		t.Fatalf("system items = %d, want 2", got)
	}
	logs := groups[1].Items[1]
	if logs.Label != "Live Logs" || logs.Href != "/admin/logs" || logs.DotTone != "info" {
		t.Errorf("logs item = %+v", logs)
	}
	if label := SectionLabel("routes"); label != "Routes & Defaults" {
		t.Errorf("SectionLabel(routes) = %q", label)
	}
	if label := SectionLabel("logs"); label != "Live Logs" {
		t.Errorf("SectionLabel(logs) = %q", label)
	}
}

func TestNavHighlightsLiveLogs(t *testing.T) {
	groups := NavGroups(model.Chrome{ActiveSection: "logs"})
	if len(groups) != 2 {
		t.Fatalf("groups = %+v", groups)
	}
	for _, item := range groups[1].Items {
		if item.ID == "logs" && !item.Current {
			t.Errorf("logs item should be current: %+v", item)
		}
		if item.ID == "diagnostics" && item.Current {
			t.Errorf("diagnostics item should not be current: %+v", item)
		}
	}
}

func TestNavShowsMITMWhenConfigured(t *testing.T) {
	groups := NavGroups(model.Chrome{MITMConfigured: true, MITMRunning: true, ActiveSection: "mitm"})
	var mitmItem *NavItem
	for _, group := range groups {
		for i := range group.Items {
			if group.Items[i].ID == "mitm" {
				mitmItem = &group.Items[i]
			}
		}
	}
	if mitmItem == nil || !mitmItem.Current || mitmItem.Badge != "On" || !mitmItem.BadgeAccent {
		t.Fatalf("mitm nav item = %+v", mitmItem)
	}
}
