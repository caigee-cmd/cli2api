package custom

import "strings"

// UsageQueryView is the operator-visible balance query. The access token is
// never returned; HasAccessToken says whether one is already stored.
type UsageQueryView struct {
	Enabled        bool   `json:"enabled"`
	Template       string `json:"template"`
	Script         string `json:"script,omitempty"`
	UserID         string `json:"user_id,omitempty"`
	HasAccessToken bool   `json:"has_access_token"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// UsageQueryInput is a console save. An empty access token keeps the stored
// token unless ClearAccessToken is set.
type UsageQueryInput struct {
	Enabled          bool   `json:"enabled"`
	Template         string `json:"template"`
	Script           string `json:"script"`
	AccessToken      string `json:"access_token"`
	UserID           string `json:"user_id"`
	TimeoutSeconds   int    `json:"timeout_seconds"`
	ClearAccessToken bool   `json:"clear_access_token"`
}

func (c Credential) UsageView() UsageQueryView {
	template := c.Usage.Template
	if template == "" {
		template = TemplateOff
	}
	return UsageQueryView{
		Enabled:        c.Usage.Enabled,
		Template:       template,
		Script:         c.Usage.Script,
		UserID:         c.Usage.UserID,
		HasAccessToken: strings.TrimSpace(c.Usage.AccessToken) != "",
		TimeoutSeconds: c.Usage.TimeoutSeconds,
	}
}

func (c Credential) WithUsageQuery(input UsageQueryInput) (Credential, error) {
	token := strings.TrimSpace(input.AccessToken)
	if token == "" && !input.ClearAccessToken {
		token = c.Usage.AccessToken
	}
	next, err := NormalizeUsage(UsageQuery{
		Enabled:        input.Enabled,
		Template:       input.Template,
		Script:         input.Script,
		AccessToken:    token,
		UserID:         input.UserID,
		TimeoutSeconds: input.TimeoutSeconds,
	})
	if err != nil {
		return Credential{}, err
	}
	c.Usage = next
	return c, nil
}
