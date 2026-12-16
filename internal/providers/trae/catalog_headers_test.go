package trae

import (
	"net/http"
	"testing"
)

func TestCatalogHeadersKeepVersionAndUAConsistent(t *testing.T) {
	header := http.Header{}
	SetCatalogHeaders(header, Credential{})

	if got := header.Get("X-Ide-Version"); got != IdeVersion {
		t.Fatalf("X-Ide-Version = %q, want %q", got, IdeVersion)
	}
	if got, want := header.Get("User-Agent"), "Trae/"+IdeVersion; got != want {
		t.Fatalf("User-Agent = %q, want %q", got, want)
	}
	if got := header.Get("X-Ide-Version-Code"); got != IdeVersionCode {
		t.Fatalf("X-Ide-Version-Code = %q, want %q", got, IdeVersionCode)
	}
}
