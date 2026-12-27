package plugin

import (
	"testing"

	"github.com/NoorChasib/cpa-plugins/plugins/quota-cache/internal/protocol"
)

// CPA's Plugins page shows the name a plugin registers with, so it is the
// catalog's display name; the ID keeps keying the configuration and routes.
func TestRegistersItsDisplayName(t *testing.T) {
	if name := newMeterPlugin(t).configure(protocol.MethodPluginRegister, "").Metadata.Name; name != "Quota Cache" {
		t.Fatalf("registered name = %q, want %q", name, "Quota Cache")
	}
	if ID != "quota-cache" {
		t.Fatalf("ID = %q; it keys the configuration and must not change", ID)
	}
}
