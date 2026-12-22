package control

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/caigee-cmd/cli2api/internal/accounts"
	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/proxy"
)

// ProviderSettings keeps the console's provider-wide routing and limit
// settings. The JSON secret is the source of truth for floors, prompt
// handling, enabled models, and check-in time. Account rows keep identity,
// scheduling, and an optional proxy override. Store.Get/List overlay the
// policy, leaving a non-empty account proxy in place.
type ProviderSettings struct {
	runtime Runtime

	// locksMu guards locks, a per-provider-region mutex table. Update performs
	// a read-modify-write across several store calls plus live SyncAccount
	// application; two console PATCHes for the same provider must not interleave
	// or one can save a stale proxy/policy and apply syncs out of order.
	locksMu sync.Mutex
	locks   map[string]*sync.Mutex
}

// lockProvider returns the mutex serializing updates for one provider region.
func (p *ProviderSettings) lockProvider(provider, region string) *sync.Mutex {
	key := accounts.ProviderPolicyKey(provider, region)
	p.locksMu.Lock()
	defer p.locksMu.Unlock()
	if p.locks == nil {
		p.locks = map[string]*sync.Mutex{}
	}
	lock := p.locks[key]
	if lock == nil {
		lock = &sync.Mutex{}
		p.locks[key] = lock
	}
	return lock
}

func NewProviderSettings(runtime Runtime) *ProviderSettings {
	if runtime == nil {
		return nil
	}
	return &ProviderSettings{runtime: runtime}
}

func (p *ProviderSettings) store() accounts.AccountStore {
	return p.runtime.Store()
}

// List returns one redacted policy per provider region. When no policy has
// been saved yet, the oldest existing account seeds scalar values and the
// routing fields are unioned across the provider region's accounts so the
// operator can migrate current custom settings without losing model access.
func (p *ProviderSettings) List(ctx context.Context) ([]accounts.ProviderPolicy, error) {
	store := p.store()
	stored, err := store.ListProviderPolicies(ctx)
	if err != nil {
		return nil, err
	}
	storedByKey := make(map[string]accounts.ProviderPolicy, len(stored))
	for _, policy := range stored {
		storedByKey[accounts.ProviderPolicyKey(policy.Provider, policy.Region)] = policy
	}
	all, err := store.ListRaw(ctx)
	if err != nil {
		return nil, err
	}
	accountsByKey := map[string][]accounts.Account{}
	for _, account := range all {
		key := accounts.ProviderPolicyKey(account.Provider, account.ProviderRegion)
		accountsByKey[key] = append(accountsByKey[key], account)
	}
	list := make([]accounts.ProviderPolicy, 0, len(providers.List()))
	for _, descriptor := range providers.List() {
		for _, region := range descriptor.Regions {
			key := accounts.ProviderPolicyKey(descriptor.ID, region.ID)
			policy, ok := storedByKey[key]
			if !ok {
				// No policy has been saved yet (for example a provider with no
				// accounts). Seed the form from the oldest account so the first
				// save is a migration, then union enabled models across the same
				// provider region to avoid silently dropping model access from
				// younger accounts.
				policy = providerPolicySeed(descriptor.ID, region.ID, accountsByKey[key])
			}
			p.ensureDefaults(ctx, &policy)
			policy.ProxyURL = proxy.Redact(policy.ProxyURL)
			list = append(list, policy)
		}
	}
	return list, nil
}

// SeedMissing creates a provider policy for every provider region that already
// has accounts but no saved policy. It runs once at startup so existing
// account-level values become provider-level immediately; it never writes
// those values back to account rows.
func (p *ProviderSettings) SeedMissing(ctx context.Context) error {
	store := p.store()
	stored, err := store.ListProviderPolicies(ctx)
	if err != nil {
		return err
	}
	storedByKey := make(map[string]accounts.ProviderPolicy, len(stored))
	for _, policy := range stored {
		storedByKey[accounts.ProviderPolicyKey(policy.Provider, policy.Region)] = policy
	}
	all, err := store.ListRaw(ctx)
	if err != nil {
		return err
	}
	accountsByKey := map[string][]accounts.Account{}
	for _, account := range all {
		key := accounts.ProviderPolicyKey(account.Provider, account.ProviderRegion)
		accountsByKey[key] = append(accountsByKey[key], account)
	}
	var errs []error
	for _, descriptor := range providers.List() {
		for _, region := range descriptor.Regions {
			key := accounts.ProviderPolicyKey(descriptor.ID, region.ID)
			if _, ok := storedByKey[key]; ok {
				continue
			}
			group := accountsByKey[key]
			if len(group) == 0 {
				continue
			}
			policy := providerPolicySeed(descriptor.ID, region.ID, group)
			p.ensureDefaults(ctx, &policy)
			if err := store.SaveProviderPolicy(ctx, policy); err != nil {
				errs = append(errs, fmt.Errorf("seed provider policy %s: %w", key, err))
			}
		}
	}
	return errors.Join(errs...)
}

const accountProxyReconcileSecret = "account_proxy_overrides_reconciled_v1"

// ReconcileAccountProxyOverrides runs once, after SeedMissing. Account rows
// still hold the proxy saved before provider policies existed. A value equal
// to the current provider proxy is cleared so the account keeps inheriting
// and a later provider change still applies. A different value stays on the
// row and becomes that account's override again.
func (p *ProviderSettings) ReconcileAccountProxyOverrides(ctx context.Context) error {
	store := p.store()
	if store == nil {
		return nil
	}
	if _, found, err := store.GetSecret(ctx, accountProxyReconcileSecret); err != nil || found {
		return err
	}
	raw, err := store.ListRaw(ctx)
	if err != nil {
		return err
	}
	policies, err := store.ListProviderPolicies(ctx)
	if err != nil {
		return err
	}
	policyProxy := make(map[string]string, len(policies))
	for _, policy := range policies {
		policyProxy[accounts.ProviderPolicyKey(policy.Provider, policy.Region)] = strings.TrimSpace(policy.ProxyURL)
	}
	for _, account := range raw {
		stored := strings.TrimSpace(account.ProxyURL)
		if stored == "" {
			continue
		}
		current, ok := policyProxy[accounts.ProviderPolicyKey(account.Provider, account.ProviderRegion)]
		if !ok || stored != current {
			continue
		}
		cleared := ""
		if err := store.Update(ctx, account.ID, accounts.UpdateAccount{ProxyURL: &cleared}); err != nil {
			return err
		}
	}
	return store.SetSecret(ctx, accountProxyReconcileSecret, "1")
}

func providerPolicySeed(provider, region string, group []accounts.Account) accounts.ProviderPolicy {
	policy := accounts.ProviderPolicy{Provider: provider, Region: region}
	if len(group) == 0 {
		return policy
	}
	// Same-second creates can reorder under ORDER BY created_at, id when IDs
	// are random; always seed from the oldest account for a stable migration.
	ordered := accountsOldestFirst(group)
	first := ordered[0]
	policy.CreditFloor = copyFloat(first.CreditFloor)
	policy.PercentFloor = copyFloat(first.PercentFloor)
	policy.ProxyURL = providerBaseProxy(accounts.ProviderPolicy{}, false, ordered, provider, region)
	policy.EnabledModels = mergeProviderModels(group)
	policy.ModelsRestricted = len(policy.EnabledModels) > 0
	// Check-in is provider/region scoped. WorkBuddy global, for example, has
	// no check-in endpoint; copying its legacy/default WorkBuddyCheckinTime
	// into the provider policy would make SeedMissing fail on an otherwise
	// valid account. Seed the clock only for a region that supports it.
	if _, supported := providers.CheckinFor(provider, region); supported {
		policy.CheckinTime = first.CheckinTime
		if policy.CheckinTime == "" && first.Provider == "workbuddy" {
			policy.CheckinTime = first.WorkBuddyCheckinTime
		}
	}
	return policy
}

func accountsOldestFirst(group []accounts.Account) []accounts.Account {
	out := append([]accounts.Account(nil), group...)
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func mergeProviderModels(group []accounts.Account) []string {
	// If any account still exposes the whole catalog, make the provider default
	// unrestricted rather than silently hiding models from that account.
	for _, account := range group {
		if !account.ModelsRestricted {
			return nil
		}
	}
	seen := map[string]bool{}
	var merged []string
	for _, account := range group {
		for _, model := range account.EnabledModels {
			if seen[model] {
				continue
			}
			seen[model] = true
			merged = append(merged, model)
		}
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

func providerBaseProxy(existing accounts.ProviderPolicy, found bool, all []accounts.Account, provider, region string) string {
	if found {
		// The console renders a redacted proxy. Keep the stored full value when
		// the operator did not edit it.
		return existing.ProxyURL
	}
	// First save migrates the existing account values; the form was seeded from
	// an account whose proxy may have been redacted by List. Prefer the oldest
	// non-empty account proxy so SeedMissing / Reconcile stay deterministic
	// when several accounts share a provider region and created_at ties.
	for _, account := range accountsOldestFirst(all) {
		if account.Provider == provider && account.ProviderRegion == region && account.ProxyURL != "" {
			return account.ProxyURL
		}
	}
	return ""
}

func (p *ProviderSettings) ensureDefaults(ctx context.Context, policy *accounts.ProviderPolicy) {
	if policy.CheckinTime == "" {
		if _, supported := providers.CheckinFor(policy.Provider, policy.Region); supported {
			if value, err := accounts.CheckinTimeDefault(ctx, p.store(), policy.Provider); err == nil {
				policy.CheckinTime = value
			}
		}
	}
}

// Update persists the provider policy and refreshes the live pool from the
// effective accounts. It never writes provider-owned values back to account
// rows: Store.Get/List already overlay this policy, so a later account read or
// restart sees the same values without a materialization step.
func (p *ProviderSettings) Update(ctx context.Context, input accounts.ProviderPolicy) (accounts.ProviderPolicy, error) {
	policy, err := accounts.NormalizeProviderPolicy(input)
	if err != nil {
		return accounts.ProviderPolicy{}, err
	}
	lock := p.lockProvider(policy.Provider, policy.Region)
	lock.Lock()
	defer lock.Unlock()
	store := p.store()
	existing, found, err := store.GetProviderPolicy(ctx, policy.Provider, policy.Region)
	if err != nil {
		return accounts.ProviderPolicy{}, err
	}
	all, err := store.ListRaw(ctx)
	if err != nil {
		return accounts.ProviderPolicy{}, err
	}
	baseProxy := providerBaseProxy(existing, found, all, policy.Provider, policy.Region)
	if baseProxy != "" {
		policy.ProxyURL = proxy.Preserve(baseProxy, policy.ProxyURL)
	}
	if err := accounts.ValidateAccountProxy(policy.Provider, policy.Region, policy.ProxyURL); err != nil {
		return accounts.ProviderPolicy{}, err
	}
	if err := store.SaveProviderPolicy(ctx, policy); err != nil {
		return accounts.ProviderPolicy{}, err
	}
	var applyErr error
	for _, account := range all {
		if account.Provider != policy.Provider || account.ProviderRegion != policy.Region {
			continue
		}
		// Build the effective before/after in memory. The before state uses the
		// previously saved policy when there was one, so an unchanged save does
		// not restart child-process providers or churn the pool.
		before := account
		if found {
			accounts.ApplyProviderPolicy(&before, existing)
		}
		after := account
		accounts.ApplyProviderPolicy(&after, policy)
		if err := p.runtime.SyncAccount(ctx, before, after); err != nil {
			applyErr = errors.Join(applyErr, fmt.Errorf("sync %s: %w", account.ID, err))
		}
	}
	if applyErr != nil {
		return accounts.ProviderPolicy{}, applyErr
	}
	view := copyPolicy(policy)
	view.ProxyURL = proxy.Redact(view.ProxyURL)
	return view, nil
}

// providerPolicyAllowsModel applies a provider's enabled-model list to one
// member. An empty list means the provider is unrestricted.
func providerPolicyAllowsModel(policy accounts.ProviderPolicy, model string) bool {
	if len(policy.EnabledModels) == 0 {
		return true
	}
	key := modelAllowKey(model)
	for _, enabled := range policy.EnabledModels {
		if modelAllowKey(enabled) == key {
			return true
		}
	}
	return false
}

type aggregationProviderGroup struct {
	provider string
	region   string
	accounts []accounts.Account
}

func aggregationGroupKey(provider, region string) string {
	return provider + "\x00" + region
}

func aggregationPolicyFor(
	policies map[string]accounts.ProviderPolicy,
	group *aggregationProviderGroup,
) accounts.ProviderPolicy {
	if policy, ok := policies[aggregationGroupKey(group.provider, group.region)]; ok {
		return policy
	}
	return providerPolicySeed(group.provider, group.region, group.accounts)
}

// ValidateAggregationMembers rejects a cross-provider member whose model is
// not enabled by the provider policy that owns its provider/region. For a
// region-less member, any connected region that allows the model is enough;
// a member pinned to one account is checked against that account's region.
func (p *ProviderSettings) ValidateAggregationMembers(ctx context.Context, members []accounts.AggregationMember) error {
	if len(members) == 0 {
		return nil
	}
	store := p.store()
	raw, err := store.ListRaw(ctx)
	if err != nil {
		return err
	}
	stored, err := store.ListProviderPolicies(ctx)
	if err != nil {
		return err
	}
	policies := make(map[string]accounts.ProviderPolicy, len(stored))
	for _, policy := range stored {
		provider := accounts.NormalizeProviderFamily(policy.Provider)
		region := accounts.NormalizeRegion(policy.Region)
		policies[aggregationGroupKey(provider, region)] = policy
	}
	groups := make(map[string]*aggregationProviderGroup)
	accountsByID := make(map[string]accounts.Account, len(raw))
	for _, account := range raw {
		provider := accounts.NormalizeProviderFamily(account.Provider)
		region := accounts.NormalizeRegion(account.ProviderRegion)
		key := aggregationGroupKey(provider, region)
		group := groups[key]
		if group == nil {
			group = &aggregationProviderGroup{provider: provider, region: region}
			groups[key] = group
		}
		group.accounts = append(group.accounts, account)
		accountsByID[account.ID] = account
	}
	for _, member := range members {
		if err := validateAggregationMember(member, groups, accountsByID, policies); err != nil {
			return err
		}
	}
	return nil
}

func validateAggregationMember(
	member accounts.AggregationMember,
	groups map[string]*aggregationProviderGroup,
	accountsByID map[string]accounts.Account,
	policies map[string]accounts.ProviderPolicy,
) error {
	provider := accounts.NormalizeProviderFamily(member.Provider)
	requestedRegion := strings.ToLower(strings.TrimSpace(member.Region))
	model := strings.TrimSpace(member.Model)
	accountID := strings.TrimSpace(member.AccountID)

	if accountID != "" {
		account, ok := accountsByID[accountID]
		if !ok {
			return fmt.Errorf("aggregation member account %q does not exist", accountID)
		}
		if accounts.NormalizeProviderFamily(account.Provider) != provider {
			return fmt.Errorf("aggregation member account %q is not a %s account", accountID, provider)
		}
		region := accounts.NormalizeRegion(account.ProviderRegion)
		if requestedRegion != "" && accounts.NormalizeRegion(requestedRegion) != region {
			return fmt.Errorf("aggregation member account %q is not in region %s", accountID, requestedRegion)
		}
		group := groups[aggregationGroupKey(provider, region)]
		if group == nil {
			return fmt.Errorf("provider %s/%s has no connected accounts", provider, region)
		}
		if !providerPolicyAllowsModel(aggregationPolicyFor(policies, group), model) {
			return fmt.Errorf("model %q is not enabled in provider settings for %s/%s", model, provider, region)
		}
		if !accountAllowsAggregationModel(account, model) {
			return fmt.Errorf("model %q is not enabled on account %q", model, accountID)
		}
		return nil
	}

	if requestedRegion != "" {
		region := accounts.NormalizeRegion(requestedRegion)
		group := groups[aggregationGroupKey(provider, region)]
		if group == nil {
			return fmt.Errorf("provider %s/%s has no connected accounts", provider, region)
		}
		if !providerPolicyAllowsModel(aggregationPolicyFor(policies, group), model) {
			return fmt.Errorf("model %q is not enabled in provider settings for %s/%s", model, provider, region)
		}
		return nil
	}

	connected := make([]*aggregationProviderGroup, 0)
	for _, group := range groups {
		if group.provider == provider {
			connected = append(connected, group)
		}
	}
	if len(connected) == 0 {
		return fmt.Errorf("provider %s has no connected accounts", provider)
	}
	sort.Slice(connected, func(i, j int) bool { return connected[i].region < connected[j].region })
	for _, group := range connected {
		if providerPolicyAllowsModel(aggregationPolicyFor(policies, group), model) {
			return nil
		}
	}
	return fmt.Errorf("model %q is not enabled in provider settings for any connected %s region", model, provider)
}

func copyPolicy(policy accounts.ProviderPolicy) accounts.ProviderPolicy {
	policy.CreditFloor = copyFloat(policy.CreditFloor)
	policy.PercentFloor = copyFloat(policy.PercentFloor)
	policy.EnabledModels = copyStrings(policy.EnabledModels)
	return policy
}

func copyFloat(value *float64) *float64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}

func copyStrings(value []string) []string {
	if len(value) == 0 {
		return nil
	}
	return append([]string(nil), value...)
}

func accountAllowsAggregationModel(account accounts.Account, model string) bool {
	if !account.ModelsRestricted {
		return true
	}
	want := accounts.CanonicalModelID(model)
	for _, enabled := range account.EnabledModels {
		if accounts.CanonicalModelID(enabled) == want {
			return true
		}
	}
	return false
}
