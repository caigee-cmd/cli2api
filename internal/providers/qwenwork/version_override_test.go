package qwenwork

import "testing"

func TestSiteVersionOverrideFeedsUAAndRelease(t *testing.T) {
	st, err := siteFor("cn")
	if err != nil {
		t.Fatal(err)
	}
	if got := st.userAgent(); got != "qoderwork/2.1.0" {
		t.Fatalf("default UA = %q", got)
	}
	if got := st.releaseVersion(); got != "2.1.0-26111906" {
		t.Fatalf("default release = %q", got)
	}

	t.Setenv("CLI2API_QWENWORK_CN_VERSION", "2.2.0")
	t.Setenv("CLI2API_QWENWORK_CN_CODE", "27010101")

	if got := st.appVersion(); got != "2.2.0" {
		t.Fatalf("override app version = %q", got)
	}
	if got := st.build(); got != "27010101" {
		t.Fatalf("override build = %q", got)
	}
	if got := st.userAgent(); got != "qoderwork/2.2.0" {
		t.Fatalf("override UA = %q", got)
	}
	if got := st.releaseVersion(); got != "2.2.0-27010101" {
		t.Fatalf("override release = %q", got)
	}
}
