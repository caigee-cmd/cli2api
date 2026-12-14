package providers

import "testing"

func TestFreeCatalogIDs(t *testing.T) {
	models := []ModelInfo{
		{PublicModel: "free-a", NativeModel: "free-a-native", DisplayName: "Free A", Free: true},
		{PublicModel: "paid-b", NativeModel: "paid-b-native", DisplayName: "Paid B"},
		{PublicModel: "free-c", NativeModel: "free-c", Free: true},
	}
	got := FreeCatalogIDs(models)
	want := []string{"free-a", "free-a-native", "Free A", "free-c", "free-c", ""}
	if len(got) != len(want) {
		t.Fatalf("FreeCatalogIDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("FreeCatalogIDs = %v, want %v", got, want)
		}
	}
}

func TestFreeCatalogIDsIgnoresPaidOnly(t *testing.T) {
	if ids := FreeCatalogIDs([]ModelInfo{{PublicModel: "paid"}}); len(ids) != 0 {
		t.Fatalf("FreeCatalogIDs = %v, want none", ids)
	}
}
