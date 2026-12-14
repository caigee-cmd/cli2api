package control

import (
	"testing"
	"time"
)

func TestBuildCoverageReportFlagsDanglingAliasAndMissingEnabled(t *testing.T) {
	report := BuildCoverageReport(
		[]map[string]any{{"id": "real", "provider": "qoder"}},
		[]AccountModelAllow{{
			AccountID: "a1", Provider: "qoder", Region: "global",
			Models:           []string{"real"},
			ModelsAt:         time.Now().Add(-time.Minute),
			EnabledModels:    []string{"real", "gone"},
			ModelsRestricted: true,
			Aliases: map[string]string{
				"good-name": "real",
				"old-name":  "missing",
			},
		}},
	)
	if report.CoverageComplete {
		t.Fatal("a dangling alias and a missing enabled model must not be complete")
	}
	if report.DanglingAliases != 1 || report.MissingEnabled != 1 {
		t.Fatalf("report counts = %+v", report)
	}
	if len(report.Issues) != 2 {
		t.Fatalf("issues = %+v", report.Issues)
	}
	if report.Issues[0].Kind != CoverageDanglingAlias && report.Issues[1].Kind != CoverageDanglingAlias {
		t.Fatalf("missing dangling alias issue: %+v", report.Issues)
	}
}

func TestBuildCoverageReportDistinguishesEmptyAndUnknownCatalog(t *testing.T) {
	empty := BuildCoverageReport(nil, []AccountModelAllow{{
		AccountID: "a1", Provider: "qoder", Models: []string{},
	}})
	if empty.EmptyCatalogs != 1 || empty.UnknownCatalogs != 0 {
		t.Fatalf("empty = %+v", empty)
	}
	unknown := BuildCoverageReport(nil, []AccountModelAllow{{
		AccountID: "a2", Provider: "qoder",
	}})
	if unknown.EmptyCatalogs != 0 || unknown.UnknownCatalogs != 1 {
		t.Fatalf("unknown = %+v", unknown)
	}
	if unknown.CoverageComplete {
		t.Fatal("unknown catalog must not be complete")
	}
}

func TestBuildCoverageReportMarksStaleCatalog(t *testing.T) {
	report := BuildCoverageReport(nil, []AccountModelAllow{{
		AccountID: "a1", Provider: "qoder",
		Models:   []string{"real"},
		ModelsAt: time.Now().Add(-2 * coverageStaleAfter),
	}})
	if report.StaleCatalogs != 1 || !report.Accounts[0].StaleCatalog {
		t.Fatalf("stale = %+v", report)
	}
}
