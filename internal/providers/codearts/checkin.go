package codearts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
)

var errCreditAlreadyClaimed = errors.New("codearts credit already claimed")

const (
	creditChannel = "IDE"
	// CodeArts publishes the daily check-in as campaign 1 and the one-time
	// new-user reward as campaign 4. Titles are matched too so a regional
	// rename does not silently stop the automatic path.
	dailyCreditCampaignID   = 1
	newUserCreditCampaignID = 4
)

type creditCampaign struct {
	ID                 int     `json:"campaignId"`
	Type               string  `json:"type"`
	Title              string  `json:"title"`
	Status             string  `json:"status"`
	Claimable          bool    `json:"claimable"`
	BenefitUnit        string  `json:"benefitUnit"`
	BenefitAmount      float64 `json:"benefitAmount"`
	PendingTotalAmount float64 `json:"pendingTotalAmount"`
	Extra              struct {
		StartTime string `json:"startTime"`
		EndTime   string `json:"endTime"`
	} `json:"extra"`
}

func isDailyCreditCampaign(campaign creditCampaign) bool {
	if strings.EqualFold(strings.TrimSpace(campaign.Type), "USER_LOGIN") {
		return true
	}
	if campaign.ID == dailyCreditCampaignID {
		return true
	}
	title := strings.ToLower(strings.TrimSpace(campaign.Title))
	return strings.Contains(title, "daily") || strings.Contains(title, "每日") || strings.Contains(title, "签到")
}

func isNewUserCreditCampaign(campaign creditCampaign) bool {
	return strings.EqualFold(strings.TrimSpace(campaign.Type), "NEW_USER_REGISTER") ||
		campaign.ID == newUserCreditCampaignID
}

func isStudentMonthlyBenefitCampaign(campaign creditCampaign, now time.Time) bool {
	title := strings.Join(strings.Fields(strings.TrimSpace(campaign.Title)), " ")
	return title == fmt.Sprintf("%d年学生专属福利", providers.CheckinCalendarNow(now).Year())
}

// creditCampaignTime parses both RFC3339 timestamps and the plain Asia/Shanghai
// wall-clock strings the ops API may return.
func creditCampaignTime(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return parsed, true
	}
	zone := time.FixedZone("UTC+8", 8*3600)
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if parsed, err := time.ParseInLocation(layout, value, zone); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

func creditCampaignOpen(campaign creditCampaign, now time.Time) bool {
	if start, ok := creditCampaignTime(campaign.Extra.StartTime); ok && now.Before(start) {
		return false
	}
	if end, ok := creditCampaignTime(campaign.Extra.EndTime); ok && !now.Before(end) {
		return false
	}
	return true
}

type creditClaim struct {
	CampaignID  int
	Title       string
	OK          bool
	Status      string
	Credits     float64
	Provisional bool
	Message     string
}

// Checkin claims the daily check-in (campaign 1) and the new-user campaign
// (campaign 4). The upstream decides eligibility and the daily reset; already
// claimed campaigns only get their missing confirmation.
func (c *Client) Checkin(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	campaigns, err := c.fetchCampaigns(ctx, accountID, credential)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	now := c.now()
	var claims []creditClaim
	dailySeen := false
	dailyOK := true
	dailyCredits := 0.0
	dailyProvisional := false
	total := 0.0
	for _, campaign := range campaigns {
		if campaign.BenefitUnit != "" && campaign.BenefitUnit != "CREDIT" {
			continue
		}
		if isDailyCreditCampaign(campaign) {
			if !creditCampaignOpen(campaign, now) {
				continue
			}
			dailySeen = true
			claim := c.claimCampaign(ctx, accountID, credential, campaign)
			claims = append(claims, claim)
			dailyOK = dailyOK && claim.OK
			dailyCredits += claim.Credits
			dailyProvisional = dailyProvisional || claim.Provisional
			total += claim.Credits
			continue
		}
		// New-user credits are a one-time bonus, never evidence that today's
		// daily check-in happened. Claim them when eligible, but derive the
		// public CheckinResult status from the daily campaign only.
		if isNewUserCreditCampaign(campaign) && campaign.Claimable && creditCampaignOpen(campaign, now) {
			claim := c.claimCampaign(ctx, accountID, credential, campaign)
			claims = append(claims, claim)
			total += claim.Credits
		}
	}
	if !dailySeen {
		message := "no daily check-in campaign"
		if len(claims) > 0 {
			message = "new-user reward handled; no daily check-in campaign"
		}
		return providers.CheckinResult{Status: "skipped", Message: message, RewardCredits: total}, nil
	}
	status := "already"
	switch {
	case !dailyOK:
		status = "error"
	case dailyProvisional:
		status = "unknown"
	case dailyCredits > 0:
		status = "success"
	}
	parts := make([]string, 0, len(claims))
	for _, claim := range claims {
		parts = append(parts, claim.Title+": "+claim.Message)
	}
	return providers.CheckinResult{
		Status:        status,
		Message:       strings.Join(parts, "; "),
		RewardCredits: total,
	}, nil
}
func (c *Client) ClaimStudentCredit(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	campaigns, err := c.fetchCampaigns(ctx, accountID, credential)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	matches := make([]creditCampaign, 0, 1)
	for _, campaign := range campaigns {
		if campaign.BenefitUnit != "" && campaign.BenefitUnit != "CREDIT" {
			continue
		}
		if isStudentMonthlyBenefitCampaign(campaign, c.now()) {
			matches = append(matches, campaign)
		}
	}
	if len(matches) == 0 {
		return providers.CheckinResult{Status: "skipped", Message: "monthly student benefit is unavailable"}, nil
	}
	if len(matches) > 1 {
		return providers.CheckinResult{}, fmt.Errorf("multiple monthly student benefit campaigns found")
	}
	campaign := matches[0]
	if !campaign.Claimable {
		switch campaign.Status {
		case "CONFIRMED", "CONSUMED", "CLAIMED":
			return providers.CheckinResult{Status: "already", Message: campaign.Title + ": already claimed"}, nil
		default:
			return providers.CheckinResult{Status: "skipped", Message: "monthly student benefit is not claimable"}, nil
		}
	}
	claim := c.claimCampaign(ctx, accountID, credential, campaign)
	result := providers.CheckinResult{Message: claim.Title + ": " + claim.Message, RewardCredits: claim.Credits}
	switch {
	case !claim.OK:
		result.Status = "error"
	case claim.Credits > 0:
		result.Status = "success"
	default:
		result.Status = "already"
	}
	return result, nil
}

func (c *Client) CheckinStatus(ctx context.Context, accountID string) (providers.CheckinResult, error) {
	credential, err := c.credential(ctx, accountID)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	campaigns, err := c.fetchCampaigns(ctx, accountID, credential)
	if err != nil {
		return providers.CheckinResult{}, err
	}
	now := c.now()
	result := providers.CheckinResult{EarliestCheckin: "00:00"}
	dailySeen := false
	pending := false
	dailyClaimed := false
	for _, campaign := range campaigns {
		if campaign.BenefitUnit != "" && campaign.BenefitUnit != "CREDIT" || !isDailyCreditCampaign(campaign) {
			continue
		}
		if !creditCampaignOpen(campaign, now) {
			continue
		}
		dailySeen = true
		if campaign.Claimable {
			pending = true
			continue
		}
		switch campaign.Status {
		case "CONFIRMED", "CONSUMED", "CLAIMED":
			dailyClaimed = true
		}
	}
	switch {
	case pending:
		result.Status = "pending"
		result.Message = "上游显示可签到"
	case dailyClaimed:
		if providers.CheckinAnswerProvisional(now) {
			result.Status = "unknown"
			result.Message = "上游日界尚未确认，稍后复核"
		} else {
			result.Status = "already"
			result.Message = "今日已签到"
		}
	case !dailySeen:
		result.Status = "skipped"
		result.Message = "当前无每日签到活动"
	default:
		result.Status = "skipped"
		result.Message = "当前无可签到活动"
	}
	return result, nil
}
func (c *Client) claimCampaign(ctx context.Context, accountID string, credential Credential, campaign creditCampaign) creditClaim {
	claim := creditClaim{CampaignID: campaign.ID, Title: campaign.Title, Status: campaign.Status, OK: true}
	if claim.Title == "" {
		claim.Title = fmt.Sprintf("credit campaign %d", campaign.ID)
	}
	now := c.now()
	if !creditCampaignOpen(campaign, now) {
		claim.OK = false
		claim.Message = "campaign is not open"
		return claim
	}
	// Before the provider day is confirmed, a daily campaign marked CONFIRMED
	// may still be yesterday's. Re-issuing the idempotent claim tells the server
	// to replay yesterday's result or deliver today's, instead of suppressing
	// today's check-in.
	provisionalDaily := isDailyCreditCampaign(campaign) && providers.CheckinAnswerProvisional(now)
	claimedBefore := false
	switch campaign.Status {
	case "CONFIRMED", "CONSUMED":
		claimedBefore = true
		if !provisionalDaily {
			claim.Message = "already claimed"
			return claim
		}
	case "CLAIMED":
		claimedBefore = true
	case "ELIGIBLE":
	default:
		claim.OK = false
		if campaign.Status == "" {
			claim.Message = "not eligible"
		} else {
			claim.Message = "unknown campaign status: " + campaign.Status
		}
		return claim
	}
	raw, err := c.creditRequest(ctx, accountID, credential, http.MethodPost, creditClaimPath, map[string]any{
		"campaignId": campaign.ID, "channel": creditChannel,
	})
	if err != nil {
		if errors.Is(err, errCreditAlreadyClaimed) {
			claim.Status = "CONFIRMED"
			claim.Message = "今天已领取"
			claim.Credits = 0
			claim.Provisional = providers.CheckinClaimProvisional(now)
			return claim
		}
		claim.OK = false
		claim.Message = err.Error()
		return claim
	}
	var benefit struct {
		ID            json.RawMessage `json:"id"`
		BenefitAmount float64         `json:"benefitAmount"`
		Credits       float64         `json:"credits"`
		Credit        float64         `json:"credit"`
		Amount        float64         `json:"amount"`
		CreditAmount  float64         `json:"creditAmount"`
	}
	if err := json.Unmarshal(raw, &benefit); err != nil {
		claim.OK = false
		claim.Message = "claim response is not valid JSON: " + err.Error()
		return claim
	}
	hasBenefitID := len(benefit.ID) > 0 && string(benefit.ID) != "null"
	if hasBenefitID {
		if _, err := c.creditRequest(ctx, accountID, credential, http.MethodPost, creditConfirmPath, map[string]any{
			"campaignId": campaign.ID,
		}); err != nil && !optionalCreditConfirmError(err) {
			claim.OK = false
			claim.Status = "CLAIMED"
			claim.Message = "claim confirmation failed: " + err.Error()
			return claim
		}
	}
	credits := 0.0
	for _, value := range []float64{benefit.BenefitAmount, benefit.Credits, benefit.Credit, benefit.CreditAmount, benefit.Amount} {
		if value > 0 {
			credits = value
			break
		}
	}
	if credits <= 0 && hasBenefitID {
		if campaign.PendingTotalAmount > 0 {
			credits = campaign.PendingTotalAmount
		} else {
			credits = campaign.BenefitAmount
		}
	}
	if provisionalDaily && claimedBefore {
		claim.Status = "CONFIRMED"
		claim.Credits = 0
		claim.Message = "已签到（复查确认）"
		claim.Provisional = providers.CheckinClaimProvisional(now)
		return claim
	}
	if claimedBefore {
		claim.Status = "CONFIRMED"
		claim.Credits = 0
		claim.Message = "already claimed"
		return claim
	}
	if !hasBenefitID && credits <= 0 {
		claim.OK = false
		claim.Status = "UNKNOWN"
		claim.Message = "claim accepted without a confirmed benefit"
		return claim
	}
	claim.Status = "CONFIRMED"
	claim.Credits = credits
	if credits > 0 {
		claim.Message = fmt.Sprintf("claimed %g credits", credits)
	} else {
		claim.Message = "claimed"
	}
	return claim
}

func optionalCreditConfirmError(err error) bool {
	var providerErr *providers.Error
	if !errors.As(err, &providerErr) || providerErr.Status != http.StatusNotFound {
		return false
	}
	// Old CodeArts builds may not expose /v1/ops/confirm at all. Keep that
	// compatibility, but never hide a 404 that explicitly says the benefit,
	// campaign, or credit was not found: that is failed confirmation, not a
	// missing endpoint.
	lower := strings.ToLower(providerErr.Message)
	if strings.Contains(lower, "benefit") || strings.Contains(lower, "campaign") || strings.Contains(lower, "credit") {
		return false
	}
	return true
}
func (c *Client) fetchCampaigns(ctx context.Context, accountID string, credential Credential) ([]creditCampaign, error) {
	raw, err := c.creditRequest(ctx, accountID, credential, http.MethodGet, creditDeliveryPath+"?channel="+creditChannel, nil)
	if err != nil {
		return nil, err
	}
	var data struct {
		Items *[]creditCampaign `json:"items"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("parse codearts credit campaigns: %w", err)
	}
	if data.Items == nil {
		return nil, fmt.Errorf("codearts credit response missing data.items")
	}
	return *data.Items, nil
}

func (c *Client) creditRequest(ctx context.Context, accountID string, credential Credential, method, path string, body any) (json.RawMessage, error) {
	var raw []byte
	var err error
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	requestCtx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, method, c.apiBase(credential)+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Agent-Type", "PromptCenter")
	req.Header.Set("X-Language", Language)
	signRequest(req, raw, credential.Sign())
	client, err := c.httpClient(ctx, accountID)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	response, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, newProviderError(resp.StatusCode, string(response))
	}
	var envelope struct {
		Code    *int            `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(response, &envelope); err != nil {
		return nil, fmt.Errorf("parse codearts credit response: %w", err)
	}
	if envelope.Code == nil {
		return nil, fmt.Errorf("codearts credit response missing business code")
	}
	if *envelope.Code != 0 {
		if *envelope.Code == 40001 {
			return nil, fmt.Errorf("%w: %s", errCreditAlreadyClaimed, envelope.Message)
		}
		return nil, &providers.Error{Kind: accounts.KindInvalidRequest, Status: http.StatusBadRequest, Message: envelope.Message}
	}
	return envelope.Data, nil
}
