package provider

import (
	"sync/atomic"

	"github.com/yetone/magpie/internal/catalog"
)

// Routing mode: the classic routing groups ("classic") and the independent
// smart routing rules ("smart") are two rule sets that never run together.
// The gui owns the persisted mode (internal/smartroute) and installs it
// here, so provider's catalog and group resolution follow the user's tab
// switch without provider importing smartroute.
//
// In smart mode:
//   - no routing group entry (classic groups) is listed in the catalog or
//     resolves through FindGroup; the smart router serves its own models
//     (group/smart is handled by the gateway's planSmart, not FindGroup);
//   - the catalog lists only the models the user ticked (PickedByUser).
var smartRouting atomic.Bool

// SetSmartRouting sets whether the independent smart routing rule set is
// the active one, and drops cached catalogs so the next read lists the
// active rule set's entries.
func SetSmartRouting(on bool) {
	if smartRouting.Swap(on) != on {
		catalog.Touched()
	}
}

// SmartRouting reports whether the independent smart routing rule set is
// active.
func SmartRouting() bool { return smartRouting.Load() }
