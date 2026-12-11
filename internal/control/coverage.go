package control

import (
	"sort"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

// CoverageIssue is one actionable gap between what an account can serve and
// what the public model list / routing table believes it can serve.
type CoverageIssue struct {
	AccountID string `json:"account_id"`
	Provider  string `json:"provider"`
	Region    string `json:"region"`
	Kind      string `json:"kind"`
	Model     string `json:"model,omitempty"`
	Target    string `json:"target,omitempty"`
	Message   string `json:"message,omitempty"`
}

const (
	CoverageDanglingAlias  = "dangling_alias"
	CoverageMissingEnabled = "missing_enabled"
	CoverageEmptyCatalog   = "empty_catalog"
	CoverageStaleCatalog   = "stale_catalog"
	CoverageUnknownCatalog = "unknown_catalog"
)

// CoverageAccount is the per-account view behind /api/models/coverage.
type CoverageAccount struct {
	AccountID        string   `json:"account_id"`
	Provider         string   `json:"provider"`
	Region           string   `json:"region"`
	CatalogModels    int      `json:"catalog_models"`
	ProvenModels     int      `json:"proven_models"`
	EnabledModels    int      `json:"enabled_models"`
	DanglingAliases  []string `json:"dangling_aliases,omitempty"`
	MissingEnabled   []string `json:"missing_enabled,omitempty"`
	EmptyCatalog     bool     `json:"empty_catalog"`
	UnknownCatalog   bool     `json:"unknown_catalog"`
	StaleCatalog     bool     `json:"stale_catalog"`
	CatalogUpdatedAt string   `json:"catalog_updated_at,omitempty"`
}

// CoverageReport is a read-only reconciliation of the live model list and the
// account-level catalog snapshots. It never mutates a table.
type CoverageReport struct {
	GeneratedAt      string            `json:"generated_at"`
	ModelCount       int               `json:"model_count"`
	AccountCount     int               `json:"account_count"`
	DanglingAliases  int               `json:"dangling_aliases"`
	MissingEnabled   int               `json:"missing_enabled"`
	EmptyCatalogs    int               `json:"empty_catalogs"`
	UnknownCatalogs  int               `json:"unknown_catalogs"`
	StaleCatalogs    int               `json:"stale_catalogs"`
	Accounts         []CoverageAccount `json:"accounts"`
	Issues           []CoverageIssue   `json:"issues"`
	CoverageComplete bool              `json:"coverage_complete"`
}

// coverageStaleAfter is deliberately generous: provider catalogs refresh on
// the control.Catalog interval, and a single missed poll should not make a
// healthy account look broken.
const coverageStaleAfter = 30 * time.Minute

// BuildCoverageReport compares the public model list with every account's
// last-known catalog, proven models, enabled allowlist, and aliases.
//
// The report is advisory: it never removes a model or blocks a request. The
// routing layer already keeps a dangling alias from shadowing a native model;
// this surface makes the gap visible so it can be fixed instead of guessed at.
func BuildCoverageReport(models []map[string]any, pool []AccountModelAllow) CoverageReport {
	report := CoverageReport{
		GeneratedAt:  time.Now().UTC().Format(time.RFC3339),
		ModelCount:   len(models),
		AccountCount: len(pool),
		Accounts:     make([]CoverageAccount, 0, len(pool)),
	}
	if len(pool) == 0 {
		report.CoverageComplete = true
		return report
	}
	for _, account := range pool {
		provider := accounts.NormalizeProviderFamily(account.Provider)
		catalog := canonicalSet(account.Models)
		proven := canonicalSet(account.ProvenModels)
		view := CoverageAccount{
			AccountID:     account.AccountID,
			Provider:      provider,
			Region:        accounts.NormalizeRegion(account.Region),
			CatalogModels: len(catalog),
			ProvenModels:  len(proven),
			EnabledModels: len(account.EnabledModels),
		}
		if !account.ModelsAt.IsZero() {
			view.CatalogUpdatedAt = account.ModelsAt.UTC().Format(time.RFC3339)
			view.StaleCatalog = time.Since(account.ModelsAt) > coverageStaleAfter
		}
		if account.Models == nil {
			view.UnknownCatalog = true
		} else if len(catalog) == 0 && len(proven) == 0 {
			view.EmptyCatalog = true
		}
		known := func(model string) bool {
			key := accounts.CanonicalModelID(model)
			if key == "" {
				return false
			}
			return catalog[key] || proven[key]
		}
		// A dangling alias is not fatal: AccountModelID ignores it and routes
		// by the native public id. It is still a configuration gap worth fixing.
		if account.Models != nil {
			for alias, target := range account.Aliases {
				aliasKey := accounts.CanonicalModelID(alias)
				targetKey := accounts.CanonicalModelID(target)
				if aliasKey == "" || targetKey == "" || aliasKey == targetKey {
					continue
				}
				if known(targetKey) {
					continue
				}
				view.DanglingAliases = append(view.DanglingAliases, aliasKey+" -> "+targetKey)
				report.Issues = append(report.Issues, CoverageIssue{
					AccountID: account.AccountID, Provider: provider, Region: view.Region,
					Kind: CoverageDanglingAlias, Model: aliasKey, Target: targetKey,
					Message: "alias target is absent from the account catalog and proven models; routing falls back to the native id",
				})
			}
		}
		if account.ModelsRestricted {
			for _, enabled := range account.EnabledModels {
				key := accounts.CanonicalModelID(enabled)
				if key == "" || known(key) {
					continue
				}
				view.MissingEnabled = append(view.MissingEnabled, key)
				report.Issues = append(report.Issues, CoverageIssue{
					AccountID: account.AccountID, Provider: provider, Region: view.Region,
					Kind: CoverageMissingEnabled, Model: key,
					Message: "enabled model is absent from the account catalog and proven models",
				})
			}
		}
		if view.EmptyCatalog {
			report.Issues = append(report.Issues, CoverageIssue{
				AccountID: account.AccountID, Provider: provider, Region: view.Region,
				Kind:    CoverageEmptyCatalog,
				Message: "account reported neither catalog models nor proven models",
			})
		}
		if view.UnknownCatalog {
			report.Issues = append(report.Issues, CoverageIssue{
				AccountID: account.AccountID, Provider: provider, Region: view.Region,
				Kind:    CoverageUnknownCatalog,
				Message: "account has not reported a successful catalog snapshot; routing fails open",
			})
		}
		if view.StaleCatalog {
			report.Issues = append(report.Issues, CoverageIssue{
				AccountID: account.AccountID, Provider: provider, Region: view.Region,
				Kind:    CoverageStaleCatalog,
				Message: "account catalog snapshot is older than " + coverageStaleAfter.String(),
			})
		}
		report.DanglingAliases += len(view.DanglingAliases)
		report.MissingEnabled += len(view.MissingEnabled)
		if view.EmptyCatalog {
			report.EmptyCatalogs++
		}
		if view.UnknownCatalog {
			report.UnknownCatalogs++
		}
		if view.StaleCatalog {
			report.StaleCatalogs++
		}
		report.Accounts = append(report.Accounts, view)
	}
	sort.Slice(report.Accounts, func(i, j int) bool {
		if report.Accounts[i].Provider != report.Accounts[j].Provider {
			return report.Accounts[i].Provider < report.Accounts[j].Provider
		}
		return report.Accounts[i].AccountID < report.Accounts[j].AccountID
	})
	sort.Slice(report.Issues, func(i, j int) bool {
		if report.Issues[i].Kind != report.Issues[j].Kind {
			return report.Issues[i].Kind < report.Issues[j].Kind
		}
		if report.Issues[i].AccountID != report.Issues[j].AccountID {
			return report.Issues[i].AccountID < report.Issues[j].AccountID
		}
		return report.Issues[i].Model < report.Issues[j].Model
	})
	report.CoverageComplete = report.DanglingAliases == 0 && report.MissingEnabled == 0 && report.EmptyCatalogs == 0 && report.UnknownCatalogs == 0 && report.StaleCatalogs == 0
	return report
}

func canonicalSet(models []string) map[string]bool {
	out := make(map[string]bool, len(models))
	for _, model := range models {
		raw := strings.TrimSpace(model)
		if raw == "" {
			continue
		}
		out[accounts.CanonicalModelID(raw)] = true
	}
	return out
}
