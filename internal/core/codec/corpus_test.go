package codec_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/core/codec"
)

// Seed corpus: expand toward 800 recorded fixtures under testdata/corpus.
// Each file is one {protocol, body} JSON object.

func TestCorpusDecodeRoundTrip(t *testing.T) {
	root := corpusDir(t)
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("corpus empty")
	}
	var ok int
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var item struct {
			Protocol string          `json:"protocol"`
			Body     json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatalf("%s: %v", e.Name(), err)
		}
		var reqErr error
		switch item.Protocol {
		case "chat", "":
			_, reqErr = codec.DecodeChat(item.Body)
		case "messages":
			_, reqErr = codec.DecodeMessages(item.Body)
		case "responses":
			_, reqErr = codec.DecodeResponses(item.Body)
		default:
			t.Fatalf("%s unknown protocol %q", e.Name(), item.Protocol)
		}
		if reqErr != nil {
			t.Fatalf("%s decode: %v", e.Name(), reqErr)
		}
		ok++
	}
	if ok == 0 {
		t.Fatal("no corpus files decoded")
	}
	t.Logf("decoded %d corpus fixtures", ok)
}

func corpusDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", "testdata", "corpus"))
}
