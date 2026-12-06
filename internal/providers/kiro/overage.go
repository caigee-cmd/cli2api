package kiro

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

// snapshotFromUsage reads the overage switch from a getUsageLimits payload.
// The status lives on overageConfiguration. The cap, rate, and the amount
// already billed live on a usage breakdown. A payload that omits the switch
// stays UNKNOWN. That is not a stored value: the credit refresh must keep
// the last confirmed status instead of writing this default.
func snapshotFromUsage(usage usageLimits, at time.Time) providers.OverageSnapshot {
	snap := providers.OverageSnapshot{
		Status:    "UNKNOWN",
		CheckedAt: at.UTC().Format(time.RFC3339),
	}
	if usage.OverageConfiguration != nil {
		if status := strings.ToUpper(strings.TrimSpace(usage.OverageConfiguration.OverageStatus)); status != "" {
			snap.Status = status
		}
	}
	if usage.SubscriptionInfo != nil {
		snap.Capability = strings.TrimSpace(usage.SubscriptionInfo.OverageCapability)
	}
	if credit := creditBreakdown(usage.UsageBreakdownList); credit != nil && overageFigures(*credit) {
		snap.Cap = credit.overageCap()
		snap.Rate = credit.OverageRate
		snap.Current = credit.currentOverages()
		return snap
	}
	for i := range usage.UsageBreakdownList {
		item := &usage.UsageBreakdownList[i]
		if !overageFigures(*item) {
			continue
		}
		snap.Cap = item.overageCap()
		snap.Rate = item.OverageRate
		snap.Current = item.currentOverages()
		break
	}
	return snap
}

func overageFigures(item usageBreakdown) bool {
	return item.overageCap() > 0 || item.OverageRate > 0 || item.currentOverages() > 0
}

// FetchOverage reads the user-level overage switch from AWS Q getUsageLimits.
// That host owns the switch. The CodeWhisperer usage call that fills the
// credit meter is a separate request.
func (c *Client) FetchOverage(ctx context.Context, accountID string) (providers.OverageSnapshot, error) {
	cred, client, err := c.overageClient(ctx, accountID)
	if err != nil {
		return providers.OverageSnapshot{}, err
	}
	base := restBase(cred)
	body, usage, err := c.fetchUsageRaw(ctx, client, cred, base)
	if err != nil {
		return providers.OverageSnapshot{}, err
	}
	log.Printf("[kiro-overage] account=%s getUsageLimits %s", accountID, overageShapeLine(base, body))
	c.rememberIdentity(ctx, accountID, cred, usage)
	return snapshotFromUsage(usage, time.Now()), nil
}

// SetOverage turns the AWS Q overage switch on or off, then reads it back.
// The pre-write read has to succeed: a failed read would skip the capability
// check and still POST. A subscription that reports it cannot take overages
// is refused before the write. The read-after-write status is forced to the
// value just sent, because AWS can lag one response behind the POST. When
// that second read fails, the cap, rate, and amount already billed stay
// from the pre-write read.
func (c *Client) SetOverage(ctx context.Context, accountID string, enabled bool) (providers.OverageSnapshot, error) {
	cred, client, err := c.overageClient(ctx, accountID)
	if err != nil {
		return providers.OverageSnapshot{}, err
	}
	profile := cred.requestProfileArn()
	if profile == "" {
		return providers.OverageSnapshot{}, fmt.Errorf("this Kiro account has no profile, so the overage switch cannot be changed: %w", providers.ErrOverageUnavailable)
	}
	current, readErr := c.fetchUsageFrom(ctx, client, cred, restBase(cred))
	if readErr != nil {
		return providers.OverageSnapshot{}, fmt.Errorf("read the overage switch before changing it: %w", readErr)
	}
	prior := snapshotFromUsage(current, time.Now())
	if !prior.Capable() {
		return prior, fmt.Errorf("this subscription does not support overages: %w", providers.ErrOverageUnavailable)
	}
	status := "DISABLED"
	if enabled {
		status = "ENABLED"
	}
	payload := map[string]any{
		"overageConfiguration": map[string]string{"overageStatus": status},
		"profileArn":           profile,
	}
	if _, err := c.postJSON(ctx, client, cred, restBase(cred)+"/setUserPreference", payload); err != nil {
		return providers.OverageSnapshot{}, err
	}
	snap, err := c.FetchOverage(ctx, accountID)
	if err != nil {
		prior.Status = status
		prior.CheckedAt = time.Now().UTC().Format(time.RFC3339)
		return prior, nil
	}
	snap.Status = status
	return snap, nil
}

// CanSetOverage reports whether the stored login can name a profile on the
// write. API keys never can. This does not refresh the credential or call AWS.
func (c *Client) CanSetOverage(ctx context.Context, accountID string) bool {
	if c == nil || c.store == nil {
		return false
	}
	_, payload, err := c.store.LoadCredentialPayload(ctx, accountID)
	if err != nil {
		return false
	}
	cred, err := DecodeCredential(payload)
	if err != nil {
		return false
	}
	return !cred.isAPIKey()
}

func (c *Client) overageClient(ctx context.Context, accountID string) (Credential, *http.Client, error) {
	cred, err := c.credential(ctx, accountID)
	if err != nil {
		return Credential{}, nil, err
	}
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return Credential{}, nil, err
	}
	cred, err = c.ensureProfileArn(ctx, accountID, client, cred)
	if err != nil {
		return Credential{}, nil, err
	}
	_ = waitForIDEVersion(ctx, client)
	return cred, client, nil
}

func (c *Client) postJSON(ctx context.Context, client *http.Client, cred Credential, endpoint string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	applyRuntimeHeaders(req, cred, req.URL.Host)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	noteVersionGate(client, string(raw))
	if resp.StatusCode != http.StatusOK {
		return nil, newProviderError(resp.StatusCode, string(raw))
	}
	return raw, nil
}
