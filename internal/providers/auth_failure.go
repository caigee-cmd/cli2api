package providers

import (
	"errors"
	"strings"
)

// kindAuth mirrors accounts.KindAuth without importing accounts (accounts
// already imports providers; a reverse import is a cycle).
const kindAuth = "auth"

// IsAuthFailure reports whether err should surface as login_required rather
// than a generic probe/outage error. Concrete providers may wrap *Error with
// Kind "auth", or implement AuthFailure() bool (for example qauth.AuthError).
func IsAuthFailure(err error) bool {
	if err == nil {
		return false
	}
	var pe *Error
	if errors.As(err, &pe) && pe != nil && pe.Kind == kindAuth {
		return true
	}
	type authFailer interface{ AuthFailure() bool }
	var af authFailer
	return errors.As(err, &af) && af.AuthFailure()
}

// modelIDReplacer mirrors accounts.CanonicalModelID's fold. providers cannot
// import accounts (accounts already imports providers); keep the same cached
// Replacer so NativeModelMap keys match pool lookups.
var modelIDReplacer = strings.NewReplacer("_", "-", " ", "-")

func nativeModelKey(model string) string {
	key := strings.ToLower(strings.TrimSpace(model))
	return modelIDReplacer.Replace(key)
}

// NativeModelMap maps each public model ID onto the upstream native key when
// they differ. Self-mappings are omitted so the pool does not carry redundant
// entries on every request.
func NativeModelMap(models []ModelInfo) map[string]string {
	out := make(map[string]string)
	for _, model := range models {
		public := strings.TrimSpace(model.PublicModel)
		native := strings.TrimSpace(model.NativeModel)
		if public == "" || native == "" {
			continue
		}
		pubKey := nativeModelKey(public)
		natKey := nativeModelKey(native)
		if pubKey == "" || pubKey == natKey {
			continue
		}
		out[pubKey] = native
	}
	return out
}
