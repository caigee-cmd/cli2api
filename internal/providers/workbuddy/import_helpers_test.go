package workbuddy

import (
	"fmt"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// expandImport unwraps and prepares every entry. Production callers use
// SplitImport + per-item PrepareImport so partial success is preserved; this
// all-or-nothing helper exists for tests.
func expandImport(payload []byte) ([]providers.CredentialImport, error) {
	chunks, err := SplitImport(payload)
	if err != nil {
		return nil, err
	}
	out := make([]providers.CredentialImport, 0, len(chunks))
	for i, raw := range chunks {
		prepared, err := prepareOne(raw)
		if err != nil {
			return nil, fmt.Errorf("accounts[%d]: %w", i, err)
		}
		out = append(out, prepared)
	}
	return out, nil
}
