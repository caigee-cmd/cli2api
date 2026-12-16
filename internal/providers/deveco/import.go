package deveco

import (
	"context"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// importer is the ImportExporter capability: validate and normalize an
// imported credential, export stays unsupported (a stored credential is not
// exported back to the console).
type importer struct{}

func (importer) ValidateImport(payload []byte) error { return ValidateCredential(payload) }

func (importer) Export(context.Context, string) (map[string]any, error) {
	return nil, providers.ErrUnsupported
}

// credentialCodec also implements CredentialImporter so a pasted credential
// can be imported without a session.
func (credentialCodec) Format() string { return CredentialFormat }

func (credentialCodec) PrepareImport(payload []byte) (providers.CredentialImport, error) {
	credential, err := DecodeCredential(payload)
	if err != nil {
		return providers.CredentialImport{}, err
	}
	encoded, err := credential.Encode()
	if err != nil {
		return providers.CredentialImport{}, err
	}
	return providers.CredentialImport{Payload: encoded, Ready: credential.Ready()}, nil
}

// verdictCache is a tiny single-entry cache: the 30s real-name verdict for the
// (uid, accessToken) pair the adapter saw last.
type verdictCache struct {
	key       string
	expiresAt int64
	message   string
}
