package executor

import "testing"

func TestDecodeReliabilitySettingsUpgradesLegacyCappedRetryDefaults(t *testing.T) {
	raw := `{"circuit":{"auth":0,"quota":0,"not_ready":0,"rate_limit":1,"unavailable":1,"default":0,"window_seconds":60},"retry":{"rate_limit":256,"timeout":4,"unavailable":8,"auth":2,"quota":2,"default":256},"wall_clock_seconds":0}`
	settings, err := DecodeReliabilitySettings(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := DefaultRetryPolicy()
	if settings.Retry != want {
		t.Fatalf("retry = %+v, want %+v", settings.Retry, want)
	}
}

func TestDecodeReliabilitySettingsPreservesExplicitCustomCaps(t *testing.T) {
	raw := `{"retry":{"rate_limit":9,"timeout":3,"unavailable":4,"auth":1,"quota":2,"default":9}}`
	settings, err := DecodeReliabilitySettings(raw)
	if err != nil {
		t.Fatal(err)
	}
	if settings.Retry.Timeout != 3 || settings.Retry.Unavailable != 4 || settings.Retry.Auth != 1 {
		t.Fatalf("custom retry changed: %+v", settings.Retry)
	}
}
