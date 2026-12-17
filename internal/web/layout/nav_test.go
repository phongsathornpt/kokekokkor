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
	if label := SectionLabel("routes"); label != "Routes & Defaults" {
		t.Errorf("SectionLabel(routes) = %q", label)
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
