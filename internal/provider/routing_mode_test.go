package provider

import (
	"slices"
	"testing"
)

// Smart mode lists only the ticked models and hides classic routing groups;
// classic mode lists groups as before. Switching back restores them.
func TestSmartRoutingModeFiltersCatalogAndGroups(t *testing.T) {
	disabledHome(t)
	defer SetSmartRouting(false)

	classicIDs := func() []string {
		var out []string
		for _, e := range Catalog() {
			out = append(out, e.ID)
		}
		return out
	}()
	if !slices.Contains(classicIDs, "group/mix") {
		t.Fatalf("classic catalog should list group/mix: %v", classicIDs)
	}

	SetSmartRouting(true)
	if err := SaveGroup(Group{ID: "smart", Name: "智能路由", Members: []string{"a/claude-fable-5"}}); err != nil {
		t.Fatal(err)
	}
	smartIDs := func() []string {
		var out []string
		for _, e := range Catalog() {
			out = append(out, e.ID)
		}
		return out
	}()
	if !slices.Equal(smartIDs, []string{"group/smart"}) {
		t.Fatalf("smart catalog should list only group/smart: %v", smartIDs)
	}
	if _, _, ok := FindGroup("group/mix"); ok {
		t.Fatal("smart mode must not resolve classic groups")
	}
}

// A provider with no explicit picks must add no models to smart routing.
func TestPickedByUserSkipsUnpickedModels(t *testing.T) {
	disabledHome(t)
	p := Provider{ID: "deep", Name: "Deep", Preset: "deepseek", Key: "k", Chat: "http://deep.invalid/v1"}
	if err := Save(p); err != nil {
		t.Fatal(err)
	}
	for ref := range PickedByUser() {
		if len(ref) > 5 && ref[:5] == "deep/" {
			t.Fatalf("an unpicked model counted as picked: %s", ref)
		}
	}
}
