package freemilk

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Credential is the stored FreeMilk session. The access token is a Bearer
// token for both api.milq.ai and ai.milq.ai. RefreshToken renews it.
type Credential struct {
	Format       string    `json:"format"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitempty"`
	DeviceID     string    `json:"device_id,omitempty"`
	UserID       string    `json:"user_id,omitempty"`
	Email        string    `json:"email,omitempty"`
	Name         string    `json:"name,omitempty"`
}

func DecodeCredential(payload []byte) (Credential, error) {
	var credential Credential
	if err := json.Unmarshal(payload, &credential); err != nil {
		return Credential{}, fmt.Errorf("freemilk credential is not json")
	}
	credential.AccessToken = strings.TrimSpace(credential.AccessToken)
	credential.RefreshToken = strings.TrimSpace(credential.RefreshToken)
	credential.DeviceID = strings.TrimSpace(credential.DeviceID)
	if credential.Format == "" {
		credential.Format = CredentialFormat
	}
	if credential.AccessToken == "" && credential.RefreshToken == "" {
		return Credential{}, fmt.Errorf("freemilk credential requires access_token or refresh_token")
	}
	return credential, nil
}

func (c Credential) Encode() ([]byte, error) {
	c.Format = CredentialFormat
	c.AccessToken = strings.TrimSpace(c.AccessToken)
	c.RefreshToken = strings.TrimSpace(c.RefreshToken)
	return json.Marshal(c)
}

func (c Credential) Ready() bool {
	return strings.TrimSpace(c.AccessToken) != "" || strings.TrimSpace(c.RefreshToken) != ""
}

// NeedsRefresh reports whether the access token is missing or inside the
// refresh window. A credential with no expiry is used as-is.
func (c Credential) NeedsRefresh(now time.Time) bool {
	if strings.TrimSpace(c.AccessToken) == "" {
		return strings.TrimSpace(c.RefreshToken) != ""
	}
	if c.ExpiresAt.IsZero() {
		return false
	}
	return !now.Add(refreshSkew).Before(c.ExpiresAt)
}

func ValidateCredential(payload []byte) error {
	credential, err := DecodeCredential(payload)
	if err != nil {
		return err
	}
	if !credential.Ready() {
		return fmt.Errorf("freemilk credential requires access_token or refresh_token")
	}
	return nil
}
