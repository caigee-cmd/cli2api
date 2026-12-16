package deveco

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// CredentialFormat is the stored credential format for a deveco account.
const CredentialFormat = "deveco-oauth-v1"

// Credential is the deveco-oauth-v1 payload.
//
// The long-lived jwtToken is the login artifact: a three-part JWT. The
// short-lived accessToken (30 min) is what chat sends as the bearer, and the
// refreshToken is the pair's companion. ExpiresAt is when the access token
// lapses (unix seconds).
type Credential struct {
	Format       string `json:"format"`
	JWTToken     string `json:"jwt_token"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
	UserID       string `json:"user_id,omitempty"`
	UserName     string `json:"user_name,omitempty"`
	CountryCode  string `json:"country_code,omitempty"`
	IsRealName   bool   `json:"is_real_name,omitempty"`
}

// DecodeCredential accepts the canonical payload and a couple of common
// camelCase aliases (jwtToken / accessToken / refreshToken) so an exported
// credential still imports.
func DecodeCredential(payload []byte) (Credential, error) {
	var canonical Credential
	if err := json.Unmarshal(payload, &canonical); err == nil && strings.TrimSpace(canonical.JWTToken) != "" {
		return normalizeCredential(canonical), nil
	}
	var alias struct {
		Format       string `json:"format"`
		JWTToken     string `json:"jwt_token"`
		JWTCamel     string `json:"jwtToken"`
		AccessToken  string `json:"access_token"`
		AccessCamel  string `json:"accessToken"`
		RefreshToken string `json:"refresh_token"`
		RefreshCamel string `json:"refreshToken"`
		ExpiresAt    int64  `json:"expires_at"`
		ExpiresCamel int64  `json:"expiresAt"`
		UserID       string `json:"user_id"`
		UserIDCamel  string `json:"userId"`
		UserName     string `json:"user_name"`
		UserNameC    string `json:"userName"`
		CountryCode  string `json:"country_code"`
		IsRealName   bool   `json:"is_real_name"`
		IsRealNameC  bool   `json:"isRealName"`
	}
	if err := json.Unmarshal(payload, &alias); err != nil {
		return Credential{}, fmt.Errorf("deveco credential is not valid json")
	}
	credential := Credential{
		Format:       firstNonEmpty(alias.Format, CredentialFormat),
		JWTToken:     firstNonEmpty(alias.JWTToken, alias.JWTCamel),
		AccessToken:  firstNonEmpty(alias.AccessToken, alias.AccessCamel),
		RefreshToken: firstNonEmpty(alias.RefreshToken, alias.RefreshCamel),
		ExpiresAt:    firstNonZero(alias.ExpiresAt, alias.ExpiresCamel),
		UserID:       firstNonEmpty(alias.UserID, alias.UserIDCamel),
		UserName:     firstNonEmpty(alias.UserName, alias.UserNameC),
		CountryCode:  firstNonEmpty(alias.CountryCode),
		IsRealName:   alias.IsRealName || alias.IsRealNameC,
	}
	if credential.JWTToken == "" && credential.AccessToken == "" {
		return Credential{}, fmt.Errorf("deveco credential requires a jwt token or access token")
	}
	return normalizeCredential(credential), nil
}

func normalizeCredential(c Credential) Credential {
	if c.Format == "" {
		c.Format = CredentialFormat
	}
	c.JWTToken = strings.TrimSpace(c.JWTToken)
	c.AccessToken = strings.TrimSpace(c.AccessToken)
	c.RefreshToken = strings.TrimSpace(c.RefreshToken)
	c.UserID = strings.TrimSpace(c.UserID)
	c.UserName = strings.TrimSpace(c.UserName)
	c.CountryCode = strings.ToUpper(strings.TrimSpace(c.CountryCode))
	return c
}

func (c Credential) Encode() ([]byte, error) {
	return json.Marshal(normalizeCredential(c))
}

// Ready reports whether the credential can authenticate anything at all.
func (c Credential) Ready() bool {
	return strings.TrimSpace(c.JWTToken) != "" || strings.TrimSpace(c.AccessToken) != ""
}

// ValidJWT reports whether the jwtToken has the expected three-part shape.
func ValidJWT(token string) bool {
	parts := strings.Split(strings.TrimSpace(token), ".")
	return len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != ""
}

// NeedsRefresh reports whether the access token is missing or expiring inside
// the refresh margin. A credential with no expiry is used as-is.
func (c Credential) NeedsRefresh(now time.Time) bool {
	if strings.TrimSpace(c.AccessToken) == "" {
		return strings.TrimSpace(c.JWTToken) != ""
	}
	if c.ExpiresAt == 0 {
		return false
	}
	return now.Add(refreshSkew).Unix() >= c.ExpiresAt
}

// ValidateCredential is the CredentialCodec entry point.
func ValidateCredential(payload []byte) error {
	credential, err := DecodeCredential(payload)
	if err != nil {
		return err
	}
	if !credential.Ready() {
		return fmt.Errorf("deveco credential requires a jwt token or access token")
	}
	if credential.JWTToken != "" && !ValidJWT(credential.JWTToken) {
		return fmt.Errorf("deveco jwt_token must be a three-part JWT")
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func firstNonZero(values ...int64) int64 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}
