package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/caigee-cmd/cli2api/internal/translate"
)

type stubNativeChat struct{}

func (stubNativeChat) ChatStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, RequestOptions) (*http.Response, ResolvedChat, error) {
	return nil, ResolvedChat{}, ErrUnsupported
}

type stubNativeChatNonStream struct{}

func (stubNativeChatNonStream) ChatNonStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, RequestOptions) (json.RawMessage, ResolvedChat, error) {
	return nil, ResolvedChat{}, ErrUnsupported
}

type stubNativeAnthropic struct{}

func (stubNativeAnthropic) MessagesStreamRaw(context.Context, string, json.RawMessage, translate.ChatRequest, RequestOptions) (*http.Response, ResolvedChat, error) {
	return nil, ResolvedChat{}, ErrUnsupported
}

type stubNativeResponses struct{}

func (stubNativeResponses) ResponsesStream(context.Context, string, *translate.NativeResponsesRequest, RequestOptions) (*http.Response, ResolvedChat, error) {
	return nil, ResolvedChat{}, ErrUnsupported
}

func TestAdapterDialectDefaultsPrivate(t *testing.T) {
	t.Parallel()
	if got := (Adapter{}).Dialect(); got != DialectPrivate {
		t.Fatalf("empty UpstreamDialect: got %q want %q", got, DialectPrivate)
	}
	if got := (Adapter{UpstreamDialect: DialectCOSY}).Dialect(); got != DialectCOSY {
		t.Fatalf("explicit dialect: got %q want %q", got, DialectCOSY)
	}
}

func TestPreferNativeChat(t *testing.T) {
	t.Parallel()
	chat := stubNativeChat{}
	cases := []struct {
		name string
		a    Adapter
		want bool
	}{
		{
			name: "openai_chat with native and entry",
			a: Adapter{
				UpstreamDialect: DialectOpenAIChat,
				NativeEntries:   []NativeEntry{NativeEntryChat},
				NativeChat:      chat,
			},
			want: true,
		},
		{
			name: "openai_chat without NativeChat",
			a: Adapter{
				UpstreamDialect: DialectOpenAIChat,
				NativeEntries:   []NativeEntry{NativeEntryChat},
			},
			want: false,
		},
		{
			name: "wrong dialect",
			a: Adapter{
				UpstreamDialect: DialectCOSY,
				NativeEntries:   []NativeEntry{NativeEntryChat},
				NativeChat:      chat,
			},
			want: false,
		},
		{
			name: "entry list excludes chat",
			a: Adapter{
				UpstreamDialect: DialectOpenAIChat,
				NativeEntries:   []NativeEntry{NativeEntryMessages},
				NativeChat:      chat,
			},
			want: false,
		},
		{
			name: "empty entries derive from NativeChat slot",
			a: Adapter{
				UpstreamDialect: DialectOpenAIChat,
				NativeChat:      chat,
			},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.a.PreferNativeChat(); got != tc.want {
				t.Fatalf("PreferNativeChat()=%v want %v", got, tc.want)
			}
		})
	}
}

func TestPreferNativeChatNonStream(t *testing.T) {
	t.Parallel()
	ns := stubNativeChatNonStream{}
	a := Adapter{
		UpstreamDialect:     DialectOpenAIChat,
		NativeEntries:       []NativeEntry{NativeEntryChat},
		NativeChatNonStream: ns,
	}
	if !a.PreferNativeChatNonStream() {
		t.Fatal("expected PreferNativeChatNonStream true")
	}
	a.UpstreamDialect = DialectPrivate
	if a.PreferNativeChatNonStream() {
		t.Fatal("expected PreferNativeChatNonStream false for private dialect")
	}
}

func TestPreferNativeAnthropic(t *testing.T) {
	t.Parallel()
	anth := stubNativeAnthropic{}
	a := Adapter{
		UpstreamDialect: DialectAnthropicMessages,
		NativeEntries:   []NativeEntry{NativeEntryMessages},
		NativeAnthropic: anth,
	}
	if !a.PreferNativeAnthropic() {
		t.Fatal("expected PreferNativeAnthropic true")
	}
	// custom-style primary dialect is openai_chat even with NativeAnthropic set
	a.UpstreamDialect = DialectOpenAIChat
	if a.PreferNativeAnthropic() {
		t.Fatal("expected PreferNativeAnthropic false when dialect is openai_chat")
	}
}

func TestPreferNativeResponses(t *testing.T) {
	t.Parallel()
	resp := stubNativeResponses{}
	a := Adapter{
		UpstreamDialect: DialectOpenAIResponses,
		NativeEntries:   []NativeEntry{NativeEntryResponses},
		NativeResponses: resp,
	}
	if !a.PreferNativeResponses() {
		t.Fatal("expected PreferNativeResponses true")
	}
	a.NativeEntries = []NativeEntry{NativeEntryChat}
	if a.PreferNativeResponses() {
		t.Fatal("expected PreferNativeResponses false when entry excluded")
	}
}

func TestIsProprietaryRebuild(t *testing.T) {
	t.Parallel()
	for _, dialect := range []UpstreamDialect{DialectCOSY, DialectSolo, DialectPrivate, ""} {
		if !(Adapter{UpstreamDialect: dialect}).IsProprietaryRebuild() {
			t.Fatalf("dialect %q should be proprietary rebuild", dialect)
		}
	}
	for _, dialect := range []UpstreamDialect{DialectOpenAIChat, DialectAnthropicMessages, DialectOpenAIResponses} {
		if (Adapter{UpstreamDialect: dialect}).IsProprietaryRebuild() {
			t.Fatalf("dialect %q should not be proprietary rebuild", dialect)
		}
	}
}

func TestAllowsNativeEntryExplicitList(t *testing.T) {
	t.Parallel()
	a := Adapter{
		NativeEntries:   []NativeEntry{NativeEntryChat, NativeEntryMessages},
		NativeResponses: stubNativeResponses{}, // slot set but not listed
	}
	if !a.AllowsNativeEntry(NativeEntryChat) || !a.AllowsNativeEntry(NativeEntryMessages) {
		t.Fatal("expected chat and messages allowed")
	}
	if a.AllowsNativeEntry(NativeEntryResponses) {
		t.Fatal("explicit list must not allow unlisted responses")
	}
}
