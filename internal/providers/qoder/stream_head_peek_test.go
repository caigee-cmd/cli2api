package qoder

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// peekedBodyLayers counts how many replay wrappers sit on top of the upstream
// body. The head must be peeked once: a second wrapper means the same bytes
// were buffered and scanned twice before the first client byte.
func peekedBodyLayers(body io.Reader) int {
	layers := 0
	for {
		peeked, ok := body.(peekedBody)
		if !ok {
			return layers
		}
		layers++
		body = peeked.Reader
	}
}

func TestEnsureMeaningfulUpstreamPeeksHeadOnce(t *testing.T) {
	body := "data: {\"body\":{\"choices\":[{\"delta\":{},\"finish_reason\":null}]}}\n\n" +
		"data: {\"body\":{\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}]}}\n\n" +
		"data: {\"body\":{\"choices\":[{\"delta\":{\"content\":\" more\"}}]}}\n\n"
	resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
	out, detail, err := ensureMeaningfulUpstream(resp, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Body.Close()
	if detail != "" {
		t.Fatalf("content head reported detail %q", detail)
	}
	if layers := peekedBodyLayers(out.Body); layers != 1 {
		t.Fatalf("peekedBody layers = %d, want 1", layers)
	}
	got, _ := io.ReadAll(out.Body)
	if string(got) != body {
		t.Fatalf("replay mismatch:\n got %q\nwant %q", got, body)
	}
}

func TestEnsureMeaningfulUpstreamReportsErrorOnlyHead(t *testing.T) {
	cases := []struct {
		name       string
		head       string
		wantDetail string
	}{
		{
			name:       "image-conversion-timeout",
			head:       `{"body":{"error":{"message":"Image conversion timeout","code":"provider_error"}}}`,
			wantDetail: "Image conversion timeout",
		},
		{
			name:       "bare-error-envelope",
			head:       `{"error":{"message":"Image conversion timeout"}}`,
			wantDetail: "Image conversion timeout",
		},
		{
			name:       "nested-string-error",
			head:       `{"body":"{\"error\":{\"message\":\"Image conversion timeout\"}}"}`,
			wantDetail: "Image conversion timeout",
		},
		{
			name:       "other-error",
			head:       `{"body":{"error":{"message":"upstream exploded"}}}`,
			wantDetail: "upstream exploded",
		},
		{
			name: "error-with-content-is-not-error-only",
			head: `{"body":{"error":{"message":"Image conversion timeout"},"choices":[{"delta":{"content":"partial"}}]}}`,
			// Content alongside the error means the frame is not error-only;
			// the relay decides what to do with it.
			wantDetail: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := "data: {\"body\":{\"choices\":[{\"delta\":{},\"finish_reason\":null}]}}\n\n" +
				"data: " + tc.head + "\n\n" +
				"data: {\"body\":{\"choices\":[{\"delta\":{\"content\":\"tail\"}}]}}\n\n"
			resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
			out, detail, err := ensureMeaningfulUpstream(resp, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer out.Body.Close()
			if detail != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", detail, tc.wantDetail)
			}
			if isImageConversionTimeoutMessage(detail) != (tc.wantDetail == "Image conversion timeout") {
				t.Fatalf("image timeout classification wrong for %q", detail)
			}
			if layers := peekedBodyLayers(out.Body); layers != 1 {
				t.Fatalf("peekedBody layers = %d, want 1", layers)
			}
			got, _ := io.ReadAll(out.Body)
			if string(got) != body {
				t.Fatalf("replay mismatch:\n got %q\nwant %q", got, body)
			}
		})
	}
}
