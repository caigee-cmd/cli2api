package freemilk

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	TokenType    string `json:"token_type"`
}

type accountProfile struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

type balanceResponse struct {
	InitialFreeBalance  float64    `json:"initial_free_balance"`
	PeriodicFreeBalance float64    `json:"periodic_free_balance"`
	SubscriptionBalance float64    `json:"subscription_balance"`
	PurchasedBalance    float64    `json:"purchased_balance"`
	DailyAllowance      float64    `json:"daily_allowance"`
	NextRefillAt        string     `json:"next_refill_at"`
	Limits              []limitRow `json:"limits"`
}

type limitRow struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Used float64
}

func (c *Client) exchangeGoogle(ctx context.Context, client *http.Client, identityToken, deviceID string) (Credential, error) {
	body := map[string]string{"identity_token": identityToken}
	var token tokenResponse
	if err := c.postJSON(ctx, client, deviceID, "", "/auth/google", body, &token); err != nil {
		return Credential{}, err
	}
	return credentialFromToken(token, deviceID), nil
}

func (c *Client) refresh(ctx context.Context, client *http.Client, credential Credential) (Credential, error) {
	if strings.TrimSpace(credential.RefreshToken) == "" {
		return Credential{}, fmt.Errorf("freemilk refresh token missing")
	}
	body := map[string]string{"refresh_token": credential.RefreshToken}
	var token tokenResponse
	if err := c.postJSON(ctx, client, credential.DeviceID, "", "/auth/refresh", body, &token); err != nil {
		return Credential{}, err
	}
	next := credentialFromToken(token, credential.DeviceID)
	if next.RefreshToken == "" {
		next.RefreshToken = credential.RefreshToken
	}
	next.UserID = credential.UserID
	next.Email = credential.Email
	next.Name = credential.Name
	return next, nil
}

func (c *Client) profile(ctx context.Context, client *http.Client, credential Credential) (accountProfile, error) {
	var profile accountProfile
	if err := c.getJSON(ctx, client, credential, "/auth/me", &profile); err != nil {
		return accountProfile{}, err
	}
	return profile, nil
}

func (c *Client) balance(ctx context.Context, client *http.Client, credential Credential) (balanceResponse, error) {
	var balance balanceResponse
	if err := c.getJSON(ctx, client, credential, "/auth/me/balance", &balance); err != nil {
		return balanceResponse{}, err
	}
	return balance, nil
}

func credentialFromToken(token tokenResponse, deviceID string) Credential {
	credential := Credential{
		Format:       CredentialFormat,
		AccessToken:  strings.TrimSpace(token.AccessToken),
		RefreshToken: strings.TrimSpace(token.RefreshToken),
		DeviceID:     deviceID,
	}
	if token.ExpiresIn > 0 {
		credential.ExpiresAt = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
	}
	return credential
}

func (c *Client) postJSON(ctx context.Context, client *http.Client, deviceID, accessToken, path string, body, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiBase+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	applyAccountHeaders(request, deviceID, accessToken)
	return doJSON(client, request, out)
}

func (c *Client) getJSON(ctx context.Context, client *http.Client, credential Credential, path string, out any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+path, nil)
	if err != nil {
		return err
	}
	applyAccountHeaders(request, credential.DeviceID, credential.AccessToken)
	return doJSON(client, request, out)
}

func applyAccountHeaders(request *http.Request, deviceID, accessToken string) {
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Language", "en-US,en;q=0.9")
	request.Header.Set("User-Agent", UserAgent)
	request.Header.Set("X-Client-Type", ClientType)
	request.Header.Set("X-App-Version", AppVersion)
	if deviceID != "" {
		request.Header.Set("X-Device-Id", deviceID)
	}
	if strings.TrimSpace(accessToken) != "" {
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(accessToken))
	}
}

func doJSON(client *http.Client, request *http.Request, out any) error {
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode >= 300 {
		return &upstreamError{Status: response.StatusCode, Body: string(payload)}
	}
	if out == nil || len(bytes.TrimSpace(payload)) == 0 {
		return nil
	}
	if err := json.Unmarshal(payload, out); err != nil {
		return fmt.Errorf("freemilk response is not json")
	}
	return nil
}

type upstreamError struct {
	Status int
	Body   string
}

func (e *upstreamError) Error() string {
	message := errorMessage(e.Body)
	if message == "" {
		return fmt.Sprintf("freemilk upstream status %d", e.Status)
	}
	return message
}

type hostedModelResponse struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Mode          string `json:"mode"`
	APIFormat     string `json:"api_format"`
	Tier          string `json:"tier"`
	ContextWindow int    `json:"context_window"`
	AcceptsImages bool   `json:"accepts_images"`
	IsDefault     bool   `json:"is_default"`
	Limit         string `json:"limit"`
}

type hostedCatalogResponse struct {
	Models []hostedModelResponse `json:"models"`
}

func (c *Client) hostedCatalog(ctx context.Context, client *http.Client, credential Credential) ([]hostedModel, error) {
	var catalog hostedCatalogResponse
	if err := c.getJSON(ctx, client, credential, "/auth/models", &catalog); err != nil {
		return nil, err
	}
	out := make([]hostedModel, 0, len(catalog.Models))
	for _, model := range catalog.Models {
		if strings.TrimSpace(model.ID) == "" || strings.TrimSpace(model.Mode) == "" {
			continue
		}
		out = append(out, hostedModel{
			ID:            model.ID,
			Name:          firstNonEmpty(model.Name, model.ID),
			Mode:          model.Mode,
			Format:        model.APIFormat,
			ContextWindow: model.ContextWindow,
			Images:        model.AcceptsImages,
			Free:          model.Tier != "premium",
			Premium:       model.Tier == "premium",
			Reasoning:     model.APIFormat == "chat_completions",
		})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("freemilk model catalog is empty")
	}
	return out, nil
}
