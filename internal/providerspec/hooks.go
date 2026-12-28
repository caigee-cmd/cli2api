package providerspec

import "context"

// RuntimeKind values for Hooks.Runtime — see Spec.Runtime.

// LoginFlow is the browser/device/paste login surface. Gate0 keeps it opaque;
// adapters fill it when migrating.
type LoginFlow interface {
	Start(ctx context.Context, accountID string) (loginURL string, err error)
}

// ProbeFunc checks quota / health for one account.
type ProbeFunc func(ctx context.Context, accountID string) error

// StreamDecoder handles non-standard SSE. Nil means standard OpenAI SSE.
type StreamDecoder interface {
	DecodeLine(line []byte) (event string, data []byte, ok bool)
}

// Hooks is the code half of D13. Spec cannot express these.
type Hooks struct {
	Login   LoginFlow
	Runtime RuntimeKind
	Probe   ProbeFunc
	Decode  StreamDecoder
	// TransformIDs lists policy transform names (Class Protocol/Compat) applied
	// for this provider. Operator/invent must never appear.
	TransformIDs []string
	// Identity is non-nil exactly when TransformIDs is empty and PrepareBody
	// is the byte-for-byte identity. See IdentityContract.
	Identity *IdentityContract
}

// IdentityPrepareBodyReason explains why an adapter's outbound []byte surface
// is intentionally the identity function.
type IdentityPrepareBodyReason string

const (
	// IdentityProfileNone means self-transforms do not apply: the spec declares
	// transform_profile=none and only ClientParams are layered on top.
	IdentityProfileNone IdentityPrepareBodyReason = "profile_none"
	// IdentityTypedBuilder means the provider rebuilds its outbound body from
	// the typed translate.ChatRequest builder (no []byte prepare surface).
	// Wire-shape normalization lives in that builder, not in TransformIDs.
	IdentityTypedBuilder IdentityPrepareBodyReason = "typed_builder"
)

// IdentityContract is the explicit declaration every adapters/<id> shell must
// make when its PrepareBody is the identity function and TransformIDs is empty.
// Conformance enforces both directions: declared identity adapters must really
// be byte-exact identity, and undeclared adapters must expose at least one
// transform (so silently dropping a transform list fails the build).
type IdentityContract struct {
	Reason IdentityPrepareBodyReason
	// Builder names the typed request builder that owns outbound shaping for
	// IdentityTypedBuilder adapters.
	Builder string
}
