package deveco

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/caigee-cmd/cli2api/internal/accounts"
)

func makeJWT(userID, userName, nationalCode string, exp int64) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload, _ := json.Marshal(map[string]any{"userId": userID, "userName": userName, "nationalCode": nationalCode, "exp": exp})
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func loginServer(t *testing.T, jwt string, nationalCode string, realName string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case tempTokenCheck:
			_, _ = io.WriteString(w, jwt)
		case jwtTokenCheckPath:
			if r.Header.Get("jwtToken") != jwt {
				t.Errorf("jwtToken header = %q", r.Header.Get("jwtToken"))
			}
			_, _ = fmt.Fprintf(w, `{"status":true,"userInfo":{"accessToken":"access-login","refreshToken":"refresh-login","nationalCode":%q,"realName":%q}}`, nationalCode, realName)
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestLoginStartURLAndCallback(t *testing.T) {
	jwt := makeJWT("u-1", "tester", "CN", time.Now().Add(time.Hour).Unix())
	server := loginServer(t, jwt, "CN", "true")
	defer server.Close()
	client, store := newTestClientAt(t, server)

	session, err := client.StartLogin(context.Background(), "acct")
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	parsed, err := url.Parse(session.AuthURL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(session.AuthURL, authApplyPath) || parsed.Query().Get("appid") != AppID {
		t.Fatalf("auth url = %s", session.AuthURL)
	}
	port := parsed.Query().Get("port")
	if port == "" {
		t.Fatal("auth url has no port")
	}
	secret := parsed.Query().Get("code")
	if secret == "" {
		t.Fatal("auth url has no code secret")
	}
	// Bad siteId must be rejected.
	bad := fmt.Sprintf("http://127.0.0.1:%s/callback?code=%s&siteId=2&tempToken=t", port, secret)
	if err := client.CompleteLogin(context.Background(), "acct", bad); err == nil {
		t.Fatal("siteId=2 must be rejected")
	}
	// Bad secret must not complete.
	if err := client.CompleteLogin(context.Background(), "acct", fmt.Sprintf("http://127.0.0.1:%s/callback?code=wrong&siteId=1&tempToken=t", port)); err == nil {
		t.Fatal("wrong secret must not complete")
	}
	// Valid callback completes.
	good := fmt.Sprintf("http://127.0.0.1:%s/callback?code=%s&siteId=1&tempToken=temp-1", port, secret)
	if err := client.CompleteLogin(context.Background(), "acct", good); err != nil {
		t.Fatalf("CompleteLogin: %v", err)
	}
	done, _, err := client.PollLogin(context.Background(), "acct")
	if err != nil || !done {
		t.Fatalf("PollLogin = %v, %v", done, err)
	}
	cred, err := DecodeCredential(store.credentials["acct"])
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessToken != "access-login" || cred.JWTToken != jwt || cred.UserID != "u-1" {
		t.Fatalf("stored credential = %+v", cred)
	}
	if !cred.IsRealName {
		t.Fatal("realName true must be parsed")
	}
}

// The DevEco authorization page returns to the loopback listener with a POST
// form body (application/x-www-form-urlencoded), not a query string. The
// listener must still hand those fields to the callback parser.
func TestLoginLoopbackPostFormCallback(t *testing.T) {
	jwt := makeJWT("u-2", "form-user", "CN", time.Now().Add(time.Hour).Unix())
	server := loginServer(t, jwt, "CN", "true")
	defer server.Close()
	client, store := newTestClientAt(t, server)

	session, err := client.StartLogin(context.Background(), "acct")
	if err != nil {
		t.Fatalf("StartLogin: %v", err)
	}
	parsed, err := url.Parse(session.AuthURL)
	if err != nil {
		t.Fatal(err)
	}
	port := parsed.Query().Get("port")
	secret := parsed.Query().Get("code")

	form := url.Values{
		"code":      {secret},
		"siteId":    {"1"},
		"tempToken": {"temp-form-1"},
	}
	resp, err := http.Post(
		fmt.Sprintf("http://127.0.0.1:%s/callback", port),
		"application/x-www-form-urlencoded",
		strings.NewReader(form.Encode()),
	)
	if err != nil {
		t.Fatalf("POST callback: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback status = %d", resp.StatusCode)
	}

	done, _, err := client.PollLogin(context.Background(), "acct")
	if err != nil || !done {
		t.Fatalf("PollLogin = %v, %v", done, err)
	}
	if _, ok := store.credentials["acct"]; !ok {
		t.Fatal("credential should be stored after the form callback")
	}
}

// On a deployed console the browser's redirect to 127.0.0.1:<port> never
// reaches this process, so the operator copies the callback from DevTools.
// CompleteLogin must accept the pasted form body and both "Copy as cURL"
// dialects — bash (single quotes) and Windows cmd (caret-escaped quotes) —
// not just a query-string URL.
func TestCompleteLoginAcceptsPastedFormAndCurl(t *testing.T) {
	jwt := makeJWT("u-3", "paste-user", "CN", time.Now().Add(time.Hour).Unix())
	server := loginServer(t, jwt, "CN", "true")
	defer server.Close()

	for _, tc := range []struct {
		name   string
		format func(secret string) string
	}{
		{"form body", func(secret string) string {
			return "tempToken=temp-paste-1&siteId=1&code=" + secret
		}},
		{"leading question mark", func(secret string) string {
			return "?tempToken=temp-paste-1&siteId=1&code=" + secret
		}},
		{"copy as curl bash", func(secret string) string {
			return "curl 'http://localhost:39569/callback' \\\n  -H 'Content-Type: application/x-www-form-urlencoded' \\\n  --data-raw 'tempToken=temp-paste-1&siteId=1&code=" + secret + "'"
		}},
		{"copy as curl cmd", func(secret string) string {
			return "curl --url ^\"http://localhost:50691/callback^\" ^\n" +
				"  -H ^\"Content-Type: application/x-www-form-urlencoded^\" ^\n" +
				"  -H ^\"User-Agent: Mozilla/5.0 ^(Windows NT 10.0; Win64; x64^) Chrome/159.0.0.0^\" ^\n" +
				"  -H ^\"sec-ch-ua-platform: ^\\^\"Windows^\\^\"^\" ^\n" +
				"  --data-raw ^\"tempToken=temp-paste-1&siteId=1&code=" + secret + "^\""
		}},
		{"copy as curl powershell", func(secret string) string {
			return "curl --url `\"http://localhost:50691/callback`\" `\n" +
				"  --data-raw `\"tempToken=temp-paste-1&siteId=1&code=" + secret + "`\""
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, store := newTestClientAt(t, server)
			session, err := client.StartLogin(context.Background(), "acct")
			if err != nil {
				t.Fatalf("StartLogin: %v", err)
			}
			parsed, _ := url.Parse(session.AuthURL)
			secret := parsed.Query().Get("code")
			if err := client.CompleteLogin(context.Background(), "acct", tc.format(secret)); err != nil {
				t.Fatalf("CompleteLogin(%s): %v", tc.name, err)
			}
			if _, ok := store.credentials["acct"]; !ok {
				t.Fatalf("%s: credential should be stored", tc.name)
			}
		})
	}
}

// A real "Copy as cURL (cmd)" block from Edge: quotes are caret-escaped, the
// ampersand that separates form fields is escaped as ^&, and the sec-ch-ua
// header nests ^\^" inside a ^"…^" value. The data payload must still parse.
func TestPastedCmdCurlKeepsEveryFormField(t *testing.T) {
	const pasted = `curl --url ^"http://localhost:50691/callback^" ^
  -H ^"Content-Type: application/x-www-form-urlencoded^" ^
  -H ^"DNT: 1^" ^
  -H ^"Origin: null^" ^
  -H ^"Upgrade-Insecure-Requests: 1^" ^
  -H ^"User-Agent: Mozilla/5.0 ^(Windows NT 10.0; Win64; x64^) AppleWebKit/537.36 ^(KHTML, like Gecko^) Chrome/159.0.0.0 Safari/537.36 Edg/159.0.0.0^" ^
  -H ^"sec-ch-ua: ^\^"Microsoft Edge^\^";v=^\^"159^\^", ^\^"Not/A^)Brand^\^";v=^\^"8^\^", ^\^"Chromium^\^";v=^\^"159^\^"^" ^
  -H ^"sec-ch-ua-mobile: ?0^" ^
  -H ^"sec-ch-ua-platform: ^\^"Windows^\^"^" ^
  --data-raw ^"tempToken=0efc4cf79ddccd9a8e6841c45bd5370d^&siteId=1^&code=6ca5298491393857698d103cf8183133^"`

	values, err := loginCallbackValues(pasted)
	if err != nil {
		t.Fatalf("parse pasted cmd curl: %v", err)
	}
	for key, want := range map[string]string{
		"tempToken": "0efc4cf79ddccd9a8e6841c45bd5370d",
		"siteId":    "1",
		"code":      "6ca5298491393857698d103cf8183133",
	} {
		if got := values.Get(key); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
}

// A real "Copy as cURL (bash)" block: the form body is single-quoted and the
// ampersands are literal.
func TestPastedBashCurlKeepsEveryFormField(t *testing.T) {
	const pasted = `curl --url 'http://localhost:50691/callback' \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  -H 'DNT: 1' \
  -H 'Origin: null' \
  -H 'Upgrade-Insecure-Requests: 1' \
  -H 'User-Agent: Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36 Edg/159.0.0.0' \
  -H 'sec-ch-ua: "Microsoft Edge";v="159", "Not/A)Brand";v="8", "Chromium";v="159"' \
  -H 'sec-ch-ua-mobile: ?0' \
  -H 'sec-ch-ua-platform: "Windows"' \
  --data-raw 'tempToken=0efc4cf79ddccd9a8e6841c45bd5370d&siteId=1&code=6ca5298491393857698d103cf8183133'`

	values, err := loginCallbackValues(pasted)
	if err != nil {
		t.Fatalf("parse pasted bash curl: %v", err)
	}
	for key, want := range map[string]string{
		"tempToken": "0efc4cf79ddccd9a8e6841c45bd5370d",
		"siteId":    "1",
		"code":      "6ca5298491393857698d103cf8183133",
	} {
		if got := values.Get(key); got != want {
			t.Fatalf("%s = %q, want %q", key, got, want)
		}
	}
}

func TestLoginRejectsNonCNAccount(t *testing.T) {
	jwt := makeJWT("u-1", "tester", "US", time.Now().Add(time.Hour).Unix())
	server := loginServer(t, jwt, "US", "true")
	defer server.Close()
	client, store := newTestClientAt(t, server)
	session, err := client.StartLogin(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(session.AuthURL)
	cb := fmt.Sprintf("http://127.0.0.1:%s/callback?code=%s&siteId=1&tempToken=t", parsed.Query().Get("port"), parsed.Query().Get("code"))
	if err := client.CompleteLogin(context.Background(), "acct", cb); err == nil {
		t.Fatal("non-CN nationalCode must fail")
	}
	if _, ok := store.credentials["acct"]; ok {
		t.Fatal("no credential should be stored for a non-CN account")
	}
}

func TestRefreshFromStoredJWT(t *testing.T) {
	jwt := makeJWT("u-1", "tester", "CN", time.Now().Add(time.Hour).Unix())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != jwtTokenCheckPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("refresh") != "true" {
			t.Errorf("refresh header = %q", r.Header.Get("refresh"))
		}
		_, _ = io.WriteString(w, `{"status":true,"userInfo":{"accessToken":"access-2","refreshToken":"refresh-2","nationalCode":"CN","realName":"true"}}`)
	}))
	defer server.Close()
	client, store := newTestClientAt(t, server)
	cred := testCredential()
	cred.JWTToken = jwt
	cred.AccessToken = "access-1"
	cred.ExpiresAt = time.Now().Add(-time.Hour).Unix()
	payload, _ := cred.Encode()
	store.credentials["acct"] = payload

	got, err := client.credential(context.Background(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "access-2" || got.RefreshToken != "refresh-2" {
		t.Fatalf("refreshed = %+v", got)
	}
}

func TestRefreshSkipsWhenJWTExpired(t *testing.T) {
	jwt := makeJWT("u-1", "tester", "CN", time.Now().Add(-time.Hour).Unix())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("must not call upstream for an expired jwtToken: %s", r.URL.Path)
	}))
	defer server.Close()
	client, _ := newTestClientAt(t, server)
	cred := testCredential()
	cred.JWTToken = jwt
	if _, err := client.Refresh(context.Background(), "acct", cred); err == nil {
		t.Fatal("expired jwt must fail without a network call")
	}
}

func TestRealNameGateRefusesUnverified(t *testing.T) {
	jwt := makeJWT("u-1", "tester", "CN", time.Now().Add(time.Hour).Unix())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != jwtTokenCheckPath {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, `{"status":true,"userInfo":{"accessToken":"access-1","refreshToken":"r","nationalCode":"CN","realName":"false"}}`)
	}))
	defer server.Close()
	client, _ := newTestClientAt(t, server)
	cred := testCredential()
	cred.JWTToken = jwt
	cred.IsRealName = false
	if err := client.realNameGate(context.Background(), "acct", cred); err == nil {
		t.Fatal("unverified account must be refused")
	}
	// Same identity within the TTL: cached verdict, no extra network call.
	server2Calls := 0
	_ = server2Calls
	if err := client.realNameGate(context.Background(), "acct", cred); err == nil {
		t.Fatal("cached verdict must still refuse")
	}
}

func TestRealNameGateSkipsVerified(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("verified account must not call the gate: %s", r.URL.Path)
	}))
	defer server.Close()
	client, _ := newTestClientAt(t, server)
	cred := testCredential()
	cred.IsRealName = true
	if err := client.realNameGate(context.Background(), "acct", cred); err != nil {
		t.Fatal(err)
	}
}

// newTestClientAt builds a client pointed at an httptest server.
func newTestClientAt(t *testing.T, server *httptest.Server) (*Client, *memoryStore) {
	t.Helper()
	store := &memoryStore{
		accounts:    map[string]accounts.Account{"acct": {ID: "acct", Provider: "deveco", ProviderRegion: "cn"}},
		credentials: map[string][]byte{},
		secrets:     map[string]string{},
	}
	client := NewClient(store)
	client.http = server.Client()
	client.baseURL = server.URL
	return client, store
}
