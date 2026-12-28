package qoder

import (
	"encoding/base64"
	"strings"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// Test-only helpers that inspect catalog rows and reverse EncodeBody. None of
// them are used by the running gateway, so they live beside the tests.

// catalogIDsFromInfos lists every identifier a ModelInfo advertises.
func catalogIDsFromInfos(models []providers.ModelInfo) []string {
	ids := make([]string, 0, len(models)*3)
	for _, model := range models {
		ids = append(ids, model.PublicModel, model.NativeModel, model.DisplayName)
	}
	return ids
}

func CatalogIDsFromInfos(models []providers.ModelInfo) []string {
	return catalogIDsFromInfos(models)
}

func NativeCatalogIDsFromInfos(models []providers.ModelInfo) map[string]string {
	return providers.NativeModelMap(models)
}

// CatalogIDs collects every recognised identifier from raw worker catalog rows.
func CatalogIDs(entries []map[string]any, extras []string) []string {
	ids := append([]string{}, extras...)
	for _, entry := range entries {
		for _, key := range []string{"id", "mapped_key", "native_model", "display_name"} {
			value, _ := entry[key].(string)
			if strings.TrimSpace(value) != "" {
				ids = append(ids, value)
			}
		}
	}
	return ids
}

// DecodeBody reverses EncodeBody so tests can assert the signed request body.
func DecodeBody(encoded string) ([]byte, error) {
	var b strings.Builder
	b.Grow(len(encoded))
	for i := 0; i < len(encoded); i++ {
		c := encoded[i]
		if c == '$' {
			b.WriteByte('=')
			continue
		}
		if idx := strings.IndexByte(cosyCustomAlphabet, c); idx >= 0 {
			b.WriteByte(cosyStdAlphabet[idx])
			continue
		}
		b.WriteByte(c)
	}
	std := b.String()
	n := len(std)
	a := n / 3
	r1, r2, r3 := std[:a], std[a:n-a], std[n-a:]
	return base64.StdEncoding.DecodeString(r3 + r2 + r1)
}
