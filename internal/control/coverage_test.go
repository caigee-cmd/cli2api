package control

import (
	"testing"
	"time"
)

func TestBuildCoverageReportFlagsMissingEnabled(t *testing.T) {
	report := BuildCoverageReport(
		[]map[string]any{{"id": "real", "provider": "qoder"}},
		[]AccountModelAllow{{
			AccountID: "a1", Provider: "qoder", Region: "global",
			Models:           []string{"real"},
			ModelsAt:         time.Now().Add(-time.Minute),
			EnabledModels:    []string{"real", "gone"},
			ModelsRestricted: true,
		}},
	)
	if report.CoverageComplete {
		t.Fatal("a missing enabled model must not be complete")
	}
	if report.MissingEnabled != 1 {
		t.Fatalf("report counts = %+v", report)
	}
	if len(report.Issues) != 1 || report.Issues[0].Kind != CoverageMissingEnabled {
		t.Fatalf("issues = %+v", report.Issues)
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
