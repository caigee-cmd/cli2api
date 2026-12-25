package runtime

import (
	"testing"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/qoder"
)

type stubWorkerRuntime struct {
	providers.WorkerRuntime
	marker string
}

func (s stubWorkerRuntime) AdminAction(string) (providers.AdminSpec, bool) {
	return providers.AdminSpec{Path: s.marker}, true
}

func TestWorkerRuntimeForPrefersRegisteredAdapterSeam(t *testing.T) {
	registry := providers.NewRegistry()
	registry.Register(providers.Adapter{ID: "qoder", Worker: stubWorkerRuntime{marker: "adapter-seam"}})
	manager := &Manager{providers: registry}

	seam := manager.workerRuntimeFor("qoder")
	if seam == nil {
		t.Fatal("registered adapter seam was not resolved")
	}
	spec, ok := seam.AdminAction("login/device")
	if !ok || spec.Path != "adapter-seam" {
		t.Fatalf("adapter seam was not preferred: spec=%+v ok=%v", spec, ok)
	}

	// Unregistered providers fall back to the default seam so bare registries
	// (and tests that only use fake workers) keep the legacy worker protocol.
	fallback := manager.workerRuntimeFor("unregistered")
	if fallback == nil {
		t.Fatal("default worker seam is nil; qoder init registration missing")
	}
	spec, ok = fallback.AdminAction("login/device")
	if !ok || spec.Path != "/admin/login/device" || !spec.WaitForAuthManager {
		t.Fatalf("default seam login/device spec = %+v ok=%v", spec, ok)
	}
	if got := fallback.InProcessCredentialFormat(); got != qoder.PATCredentialFormat {
		t.Fatalf("default seam in-process credential format = %q", got)
	}
}

func TestQoderAdapterCarriesWorkerSeam(t *testing.T) {
	adapter := qoder.NewClient().Adapter()
	if adapter.Worker == nil {
		t.Fatal("qoder Adapter.Worker seam is nil")
	}
	if _, ok := adapter.Worker.AdminAction("rewarm"); !ok {
		t.Fatal("qoder worker seam does not resolve the rewarm action")
	}
	if got := adapter.Worker.InProcessCredentialFormat(); got != qoder.PATCredentialFormat {
		t.Fatalf("qoder seam in-process credential format = %q", got)
	}
}
