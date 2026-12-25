package qauth

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestHTTPClientRejectsRedirects(t *testing.T) {
	client := HTTPClient(context.Background(), time.Second)
	if client == nil || client.CheckRedirect == nil {
		t.Fatal("expected CheckRedirect on qauth HTTPClient")
	}
	err := client.CheckRedirect(&http.Request{}, nil)
	if err != http.ErrUseLastResponse {
		t.Fatalf("CheckRedirect=%v want ErrUseLastResponse", err)
	}
}
