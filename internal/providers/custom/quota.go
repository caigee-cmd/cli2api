package custom

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
)

const defaultNewAPIQuotaPerUnit = 500000

const newAPIUnlimitedUSD = 100000000

func parseNewAPIToken(body []byte, scale func(float64) float64, now time.Time) (*providers.QuotaInfo, bool) {
	root, ok := jsonObject(body)
	if !ok {
		return nil, false
	}
	data := root
	if raw, exists := root["data"]; exists {
		nested, nestedOK := jsonObject(raw)
		if !nestedOK {
			return nil, false
		}
		data = nested
	}
	available, hasAvailable := numberField(data, "total_available")
	granted, hasGranted := numberField(data, "total_granted")
	used, hasUsed := numberField(data, "total_used")
	if !hasAvailable && !hasGranted {
		return nil, false
	}
	unlimited := boolField(data, "unlimited_quota")
	if user, exists := data["user_quota"]; exists && unlimited {
		if wallet, walletOK := jsonObject(user); walletOK {
			if next, ok := numberField(wallet, "total_available"); ok {
				available, hasAvailable = next, true
				unlimited = false
			}
			if next, ok := numberField(wallet, "total_used"); ok {
				used, hasUsed = next, true
			}
		}
	}
	if unlimited && (!hasAvailable || available == 0) && (!hasUsed || used == 0) {
		return unlimitedQuota(now), true
	}
	if !hasUsed {
		used = 0
	}
	if !hasAvailable {
		available = granted - used
	}
	if !hasGranted || granted < available+used {
		granted = available + used
	}
	return creditInfo(scale(used), scale(granted), scale(available), false, now), true
}

func parseSub2APIUsage(body []byte, now time.Time) (*providers.QuotaInfo, bool) {
	root, ok := jsonObject(body)
	if !ok {
		return nil, false
	}
	if raw, exists := root["isValid"]; exists && !boolField(map[string]json.RawMessage{"isValid": raw}, "isValid") && !numberFieldPresent(root, "remaining") {
		return nil, false
	}
	quota, _ := jsonObject(rawField(root, "quota"))
	remaining, hasRemaining := numberField(root, "remaining")
	if !hasRemaining {
		remaining, hasRemaining = numberField(quota, "remaining")
	}
	limit, hasLimit := numberField(quota, "limit")
	if !hasLimit {
		limit, hasLimit = numberField(quota, "total")
	}
	used, hasUsed := numberField(quota, "used")
	if !hasUsed {
		used, hasUsed = numberField(root, "used")
	}
	if !hasRemaining && !hasLimit {
		return nil, false
	}
	if !hasUsed {
		used = 0
	}
	if hasLimit && hasRemaining {
		return creditInfo(used, limit, remaining, false, now), true
	}
	if hasLimit {
		if used > limit {
			used = limit
		}
		return creditInfo(used, limit, limit-used, false, now), true
	}
	return creditInfo(used, used+remaining, remaining, false, now), true
}

func parseBilling(subscription, usage []byte, now time.Time) (*providers.QuotaInfo, bool) {
	root, ok := jsonObject(subscription)
	if !ok {
		return nil, false
	}
	soft, hasSoft := numberField(root, "soft_limit_usd")
	hard, hasHard := numberField(root, "hard_limit_usd")
	if !hasHard {
		hard, hasHard = numberField(root, "system_hard_limit_usd")
	}
	if !hasSoft && !hasHard {
		return nil, false
	}
	if !hasHard {
		hard = soft
	}
	if !hasSoft {
		soft = hard
	}
	if hard >= newAPIUnlimitedUSD || soft >= newAPIUnlimitedUSD {
		return unlimitedQuota(now), true
	}
	used, hasUsed := float64(0), false
	if usageRoot, usageOK := jsonObject(usage); usageOK {
		if totalUsage, ok := numberField(usageRoot, "total_usage"); ok {
			used, hasUsed = totalUsage/100, true
		}
	}
	// One API reports remaining in soft_limit and the plan total in hard_limit.
	// Current New API writes the same total into both and puts spend in
	// total_usage (cents).
	if hard > soft+1e-6 {
		return creditInfo(hard-soft, hard, soft, false, now), true
	}
	if hasUsed {
		if used > hard {
			used = hard
		}
		return creditInfo(used, hard, hard-used, false, now), true
	}
	if soft > 0 || hard > 0 {
		total := hard
		if total <= 0 {
			total = soft
		}
		return creditInfo(0, total, soft, false, now), true
	}
	return nil, false
}

func parseBalance(body []byte, now time.Time) (*providers.QuotaInfo, bool) {
	root, ok := jsonObject(body)
	if !ok {
		return nil, false
	}
	if raw, exists := root["balance_infos"]; exists {
		var infos []map[string]json.RawMessage
		if json.Unmarshal(raw, &infos) == nil && len(infos) > 0 {
			var sum float64
			found := false
			for _, info := range infos {
				if value, ok := numberField(info, "total_balance"); ok {
					sum += value
					found = true
				}
			}
			if found {
				available := true
				if _, exists := root["is_available"]; exists {
					available = boolField(root, "is_available")
				}
				return creditInfo(0, sum, sum, !available && sum <= 0, now), true
			}
		}
	}
	return parseLooseBalance(root, now)
}

func parseUserInfo(body []byte, now time.Time) (*providers.QuotaInfo, bool) {
	root, ok := jsonObject(body)
	if !ok {
		return nil, false
	}
	if data, exists := root["data"]; exists {
		if nested, nestedOK := jsonObject(data); nestedOK {
			root = nested
		}
	}
	return parseLooseBalance(root, now)
}

func parseLooseBalance(root map[string]json.RawMessage, now time.Time) (*providers.QuotaInfo, bool) {
	remaining, hasRemaining := numberField(root, "balance")
	if !hasRemaining {
		remaining, hasRemaining = numberField(root, "chargeBalance")
	}
	total, hasTotal := numberField(root, "totalBalance")
	if !hasTotal {
		total, hasTotal = numberField(root, "total_balance")
	}
	if !hasRemaining && !hasTotal {
		return nil, false
	}
	if !hasRemaining {
		remaining = total
	}
	if !hasTotal || total < remaining {
		total = remaining
	}
	used := total - remaining
	if used < 0 {
		used = 0
	}
	return creditInfo(used, total, remaining, false, now), true
}

func parseCredits(body []byte, now time.Time) (*providers.QuotaInfo, bool) {
	root, ok := jsonObject(body)
	if !ok {
		return nil, false
	}
	if data, exists := root["data"]; exists {
		if nested, nestedOK := jsonObject(data); nestedOK {
			root = nested
		}
	}
	total, hasTotal := numberField(root, "total_credits")
	if !hasTotal {
		return nil, false
	}
	used, _ := numberField(root, "total_usage")
	if used < 0 {
		used = 0
	}
	if used > total {
		used = total
	}
	return creditInfo(used, total, total-used, false, now), true
}

func creditInfo(used, total, remaining float64, exceeded bool, now time.Time) *providers.QuotaInfo {
	used = finiteNonNegative(used)
	total = finiteNonNegative(total)
	remaining = finiteNonNegative(remaining)
	if total == 0 && (used > 0 || remaining > 0) {
		total = used + remaining
	}
	if remaining == 0 && total > used {
		remaining = total - used
	}
	percentage := 0.0
	if total > 0 {
		percentage = used / total * 100
		if percentage > 100 {
			percentage = 100
		}
	}
	if total > 0 && remaining <= 0 {
		exceeded = true
	}
	// A recognized zero balance is exhausted, not "not fetched yet". An empty
	// snapshot is dropped by the runtime and the card stays on the loading line.
	if used == 0 && total == 0 && remaining == 0 {
		exceeded = true
		percentage = 100
	}
	return &providers.QuotaInfo{
		Used: used, Total: total, Remaining: remaining,
		Percentage: percentage, Unit: "credits", Exceeded: exceeded,
		FetchedAt:  now.UTC().Format(time.RFC3339),
		ProviderID: ProviderID,
	}
}

func unlimitedQuota(now time.Time) *providers.QuotaInfo {
	return &providers.QuotaInfo{
		Unit:       "credits",
		FetchedAt:  now.UTC().Format(time.RFC3339),
		ProviderID: ProviderID,
		Windows: []providers.QuotaWindow{{
			ID: "balance", Label: "Unlimited", Unit: "credits",
		}},
	}
}

func finiteNonNegative(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0
	}
	return value
}

func endpointOrigin(base string) (string, error) {
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("custom balance: invalid base url")
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

func trimVersionSuffix(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if !hasVersionSuffix(strings.ToLower(base)) {
		return base
	}
	slash := strings.LastIndex(base, "/")
	if slash <= 0 {
		return base
	}
	return base[:slash]
}

func jsonObject(raw []byte) (map[string]json.RawMessage, bool) {
	raw = bytesTrim(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return nil, false
	}
	return object, true
}

func rawField(object map[string]json.RawMessage, key string) []byte {
	if object == nil {
		return nil
	}
	return object[key]
}

func numberFieldPresent(object map[string]json.RawMessage, key string) bool {
	_, ok := numberField(object, key)
	return ok
}

func numberField(object map[string]json.RawMessage, key string) (float64, bool) {
	raw, ok := object[key]
	if !ok {
		return 0, false
	}
	return parseNumber(raw)
}

func parseNumber(raw []byte) (float64, bool) {
	raw = bytesTrim(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false
	}
	if raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return 0, false
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, false
		}
		return value, true
	}
	var value float64
	if json.Unmarshal(raw, &value) != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	return value, true
}

func boolField(object map[string]json.RawMessage, key string) bool {
	raw, ok := object[key]
	if !ok {
		return false
	}
	raw = bytesTrim(raw)
	switch string(raw) {
	case "true", `"true"`:
		return true
	}
	var value bool
	if json.Unmarshal(raw, &value) == nil {
		return value
	}
	return false
}

func bytesTrim(raw []byte) []byte {
	return []byte(strings.TrimSpace(string(raw)))
}
