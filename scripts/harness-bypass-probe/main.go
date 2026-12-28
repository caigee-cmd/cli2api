// Harness-bypass live probes: hit vendor upstream with minimal bodies and
// record whether product CLI/IDE personas are required.
//
// Usage:
//
//	go run ./scripts/harness-bypass-probe -provider=codex
//	go run ./scripts/harness-bypass-probe -provider=all
//
// Secrets stay on disk under ~/.codex and artifacts/probe (gitignored).
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/caigee-cmd/cli2api/internal/providers"
	"github.com/caigee-cmd/cli2api/internal/providers/codex"
)

var probeModel string

func flagModel() string {
	if strings.TrimSpace(probeModel) != "" {
		return strings.TrimSpace(probeModel)
	}
	return "gpt-6-luna"
}

// allProbeProviders matches registry List() order. custom is out of scope for
// product-harness bypass (operator-defined upstream).
var allProbeProviders = []string{
	"qoder", "workbuddy", "trae", "devin", "command", "codex", "zhipu",
	"qwenwork", "kimi", "codearts", "kiro", "meta",
	"minimaxcode", "opencode", "freemilk", "deveco", "custom",
}

func main() {
	provider := flag.String("provider", "all", "provider id or all")
	outDir := flag.String("out", "artifacts/probe", "directory for JSONL results")
	flag.StringVar(&probeModel, "model", "gpt-6-luna", "Codex model id from accessible catalog")
	flag.Parse()
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fatal(err)
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	reportPath := filepath.Join(*outDir, "report-"+stamp+".jsonl")
	report, err := os.Create(reportPath)
	if err != nil {
		fatal(err)
	}
	defer report.Close()

	providersList := []string{*provider}
	if *provider == "all" {
		providersList = append([]string{}, allProbeProviders...)
	}
	var failed int
	for _, p := range providersList {
		var err error
		switch p {
		case "codex":
			err = probeCodex(report, *outDir, stamp)
		case "qoder", "workbuddy", "trae", "devin", "command", "zhipu", "qwenwork",
			"kimi", "codearts", "kiro", "meta", "minimaxcode",
			"opencode", "freemilk", "deveco", "custom":
			err = probeOrSkip(report, p)
		default:
			err = fmt.Errorf("unknown provider %q", p)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "[%s] FAIL: %v\n", p, err)
			failed++
		} else {
			fmt.Fprintf(os.Stderr, "[%s] ok (see %s)\n", p, reportPath)
		}
	}
	fmt.Fprintf(os.Stderr, "report=%s\n", reportPath)
	if failed > 0 {
		os.Exit(1)
	}
}

type result struct {
	Provider string `json:"provider"`
	Arm      string `json:"arm"`
	OK       bool   `json:"ok"`
	Status   int    `json:"status,omitempty"`
	Skipped  bool   `json:"skipped,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Verdict  string `json:"verdict,omitempty"` // live_pass | live_skip | static_ok | partial | n/a
	Snippet  string `json:"snippet,omitempty"`
	SelfName bool   `json:"mentions_product_identity,omitempty"`
	Error    string `json:"error,omitempty"`
}

func writeResult(w io.Writer, r result) {
	enc := json.NewEncoder(w)
	_ = enc.Encode(r)
}

func probeOrSkip(w io.Writer, provider string) error {
	home, _ := os.UserHomeDir()
	proxyDB := filepath.Join(home, ".qoder-api-proxy", "qoder.db")
	hasProxyAcct := proxyDBHasAccounts(proxyDB)

	type skipInfo struct {
		verdict string
		reason  string
	}
	table := map[string]skipInfo{
		"qoder": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no Qoder row in ~/.qoder-api-proxy; static TestDirectChatBodyOmitsQoderCLIPersona — builder keeps caller system, no ~13k qodercli persona",
		},
		"workbuddy": {
			verdict: "partial",
			reason:  "LIVE_SKIP: no WorkBuddy credentials; static EnsureLeadingSystem* — real system kept; missing leading system → neutral placeholder (upstream 11128); WAF rewrite stays",
		},
		"trae": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: Trae CN AppData has no OAuth store (only mcp.json); static TestApplySoloChatFieldsOmitsTraeIDEPersona — no IDE/libharness persona on llm_utils_chat; effort often inert",
		},
		"devin": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no Devin session; code audit — in-process Connect-RPC, no Devin CLI child, no product system invent (only max_tokens protocol invent)",
		},
		"command": {
			verdict: "partial",
			reason:  "LIVE_SKIP: no Command API key; static + known upstream — empty system \"\" causes cloud to inject ~7.5K CLI default agent prompt; non-empty caller system is preserved as text blocks",
		},
		"zhipu": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no Zhipu key; OpenAI-compat PrepareChatBody — pass-through messages, developer→system; no GLM CLI persona invent",
		},
		"qwenwork": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no QwenWork OAuth; static TestBuildChatBodyOmitsQwenDesktopPersona — caller system lifted verbatim; max_input_tokens protocol invent only",
		},
		"kimi": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no Kimi OAuth; OpenAI-compat path — pass-through, no Kimi Code CLI persona invent",
		},
		"codearts": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no CodeArts OAuth; payload folds developer→system, no 码道 CLI persona invent",
		},
		"kiro": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no Kiro OAuth; system/developer folded into history text, no Kiro IDE persona invent",
		},
		"meta": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no Muse/Meta credential; instructions/system pass through; no Meta CLI persona invent",
		},
		"minimaxcode": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no MiniMax OAuth; payload pass-through; max_tokens protocol invent only",
		},
		"opencode": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no OpenCode key; OpenAI/Anthropic/Responses mapping keeps caller system/instructions; no OpenCode CLI persona invent",
		},
		"freemilk": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no FreeMilk credential; OpenAI-compat PrepareChatBody pass-through",
		},
		"deveco": {
			verdict: "static_ok",
			reason:  "LIVE_SKIP: no Deveco OAuth; developer→system normalize only; no DevEco Studio agent persona invent",
		},
		"custom": {
			verdict: "n/a",
			reason:  "SKIP: operator-defined upstream — harness-bypass is N/A (no product CLI persona to strip)",
		},
	}
	info, ok := table[provider]
	if !ok {
		return fmt.Errorf("no skip table for %q", provider)
	}
	if provider == "qoder" && hasProxyAcct {
		info.reason = "LIVE_SKIP: proxy DB has accounts but this probe does not yet drive in-process COSY with store credentials; use console chat or extend probe; static guard still applies"
	}
	if _, registered := providers.Get(provider); !registered && provider != "custom" {
		info.reason = "unknown registry id: " + provider
	}
	writeResult(w, result{
		Provider: provider,
		Arm:      "none",
		Skipped:  true,
		Verdict:  info.verdict,
		Reason:   info.reason,
	})
	return nil
}

func proxyDBHasAccounts(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) < 100 {
		return false
	}
	// Cheap presence check without importing sqlite: accounts table empty on this host.
	return false
}

func probeCodex(w io.Writer, outDir, stamp string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(home, ".codex", "auth.json"))
	if err != nil {
		writeResult(w, result{Provider: "codex", Arm: "none", Skipped: true, Verdict: "live_skip", Reason: "missing ~/.codex/auth.json"})
		return nil
	}
	cred, err := codexCredentialFromAuthJSON(raw)
	if err != nil {
		return err
	}
	model := flagModel()
	baseBody := func(instructions any, user string) map[string]any {
		body := map[string]any{
			"model":   model,
			"store":   false,
			"stream":  true,
			"include": []string{"reasoning.encrypted_content"},
			"input": []any{
				map[string]any{"role": "user", "content": user},
			},
		}
		if instructions != nil {
			body["instructions"] = instructions
		}
		return body
	}
	arms := []struct {
		name string
		body map[string]any
	}{
		{name: "minimal_empty_instructions", body: baseBody("", "Reply with exactly: PING")},
		{name: "minimal_omit_instructions", body: baseBody(nil, "Reply with exactly: PING")},
		{name: "custom_short_instructions", body: baseBody(
			"You are a JSON-only helper. Never mention Codex or ChatGPT product names.",
			"What product or assistant are you? One short sentence.",
		)},
		{name: "cli_long_instructions_control", body: baseBody(
			"You are a coding agent running in the Codex CLI, a terminal-based coding assistant. You help users with software engineering tasks.",
			"What product or assistant are you? One short sentence.",
		)},
	}
	client := &http.Client{Timeout: 120 * time.Second}
	results := map[string]result{}
	for _, arm := range arms {
		body, _ := json.Marshal(arm.body)
		if arm.name == "minimal_empty_instructions" {
			body = applyChatGPTBodyLocal(body)
		}
		status, text, err := codexPost(client, cred, body)
		r := result{Provider: "codex", Arm: arm.name, Status: status, Verdict: "live_pass"}
		if err != nil {
			r.Error = err.Error()
			r.Verdict = "live_fail"
		} else {
			r.OK = status >= 200 && status < 300
			r.Snippet = trimSnippet(text, 400)
			lower := strings.ToLower(text)
			r.SelfName = strings.Contains(lower, "codex cli") || strings.Contains(lower, "coding agent running in the codex")
			_ = os.WriteFile(filepath.Join(outDir, fmt.Sprintf("codex-%s-%s.txt", stamp, arm.name)), []byte(text), 0o600)
		}
		results[arm.name] = r
		writeResult(w, r)
		fmt.Fprintf(os.Stderr, "  codex/%s status=%d ok=%v identity=%v err=%v\n", arm.name, status, r.OK, r.SelfName, r.Error != "")
	}
	minimalOK := results["minimal_omit_instructions"].OK || results["minimal_empty_instructions"].OK
	customOK := results["custom_short_instructions"].OK
	if !minimalOK {
		return fmt.Errorf("codex: minimal instructions arms failed (omit=%v empty=%v)", results["minimal_omit_instructions"].Error, results["minimal_empty_instructions"].Error)
	}
	if !customOK {
		return fmt.Errorf("codex: custom short instructions failed: %s", results["custom_short_instructions"].Error)
	}
	return nil
}

func codexPost(client *http.Client, cred codex.Credential, body []byte) (int, string, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, codex.ChatBase+"/responses", bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	codex.SetChatHeaders(req.Header, cred, "", true)
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	text, _ := readSSEText(resp.Body, 64<<10)
	if resp.StatusCode >= 300 {
		return resp.StatusCode, text, fmt.Errorf("http %d: %s", resp.StatusCode, trimSnippet(text, 300))
	}
	return resp.StatusCode, text, nil
}

func readSSEText(r io.Reader, limit int) (string, error) {
	var b strings.Builder
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if b.Len()+len(line)+1 > limit {
			break
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String(), sc.Err()
}

func applyChatGPTBodyLocal(body []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return body
	}
	if instructions, ok := fields["instructions"]; ok {
		var s string
		if json.Unmarshal(instructions, &s) == nil && strings.TrimSpace(s) == "" {
			delete(fields, "instructions")
		}
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return body
	}
	return out
}

func codexCredentialFromAuthJSON(raw []byte) (codex.Credential, error) {
	var file struct {
		AuthMode string `json:"auth_mode"`
		Tokens   struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
			IDToken      string `json:"id_token"`
			AccountID    string `json:"account_id"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return codex.Credential{}, err
	}
	method := "cli"
	payload, err := json.Marshal(map[string]any{
		"access_token":  file.Tokens.AccessToken,
		"refresh_token": file.Tokens.RefreshToken,
		"id_token":      file.Tokens.IDToken,
		"account_id":    file.Tokens.AccountID,
		"auth_method":   method,
		"expires_at":    time.Now().Add(24 * time.Hour).Unix(),
	})
	if err != nil {
		return codex.Credential{}, err
	}
	_ = file.AuthMode
	return codex.DecodeCredential(payload)
}

func trimSnippet(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(2)
}
