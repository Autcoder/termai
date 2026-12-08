package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCLIFlagsAnywhere(t *testing.T) {
	cfg := defaultConfig()

	// 1. User's exact example: termai -p -m run "how to change all .zip files..."
	cmd, cf, args, help, err := parseCLI(cfg, []string{"-p", "-m", "run", "how to change all .zip files to .osk files by changing their file ending"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if help || cmd != "run" || !cf.InteractiveProvider || !cf.InteractiveModel {
		t.Fatalf("unexpected parse result: cmd=%q cf=%+v help=%v", cmd, cf, help)
	}
	if len(args) != 1 || args[0] != "how to change all .zip files to .osk files by changing their file ending" {
		t.Fatalf("unexpected args: %v", args)
	}

	// 2. Flags before subcommand with values
	cmd, cf, args, _, err = parseCLI(cfg, []string{"-p", "anthropic", "-r", "high", "query", "hello"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cmd != "query" || cf.Provider != "anthropic" || cf.ReasoningEffort != "high" || len(args) != 1 || args[0] != "hello" {
		t.Fatalf("unexpected parse: cmd=%q cf=%+v args=%v", cmd, cf, args)
	}

	// 3. Flags at the end after prompt
	cmd, cf, args, _, err = parseCLI(cfg, []string{"run", "hello", "-p", "-m", "-y", "-q"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cmd != "run" || !cf.InteractiveProvider || !cf.InteractiveModel || !cf.AutoApprove || !cf.Quiet || len(args) != 1 || args[0] != "hello" {
		t.Fatalf("unexpected parse at end: cmd=%q cf=%+v args=%v", cmd, cf, args)
	}

	// 4. -- stops flag parsing
	cmd, cf, args, _, err = parseCLI(cfg, []string{"explain", "--", "git", "commit", "-m", "fix"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cmd != "explain" || cf.InteractiveModel || cf.ModelOverride != "" || len(args) != 4 {
		t.Fatalf("expected -- to stop flag parsing, got cmd=%q cf=%+v args=%v", cmd, cf, args)
	}

	// 5. Missing value for -r before -y must error instead of swallowing -y
	_, _, _, _, err = parseCLI(cfg, []string{"agent", "-r", "-y", "task"})
	if err == nil {
		t.Fatalf("expected error for missing -r value")
	}

	// 6. Long model ID > 60 chars is not misclassified as prompt
	longModel := "mlx-community/Very-Long-Model-Name-Exceeding-Sixty-Characters-4bit-MLX"
	cmd, cf, args, _, err = parseCLI(cfg, []string{"-m", longModel, "query", "hi"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cmd != "query" || cf.ModelOverride != longModel || len(args) != 1 || args[0] != "hi" {
		t.Fatalf("long model ID misparsed: cmd=%q model=%q args=%v", cmd, cf.ModelOverride, args)
	}

	// 7. set-model -h reports helpRequested with cmd="set-model"
	cmd, _, _, help, err = parseCLI(cfg, []string{"set-model", "-h"})
	if err != nil || cmd != "set-model" || !help {
		t.Fatalf("expected set-model help, got cmd=%q help=%v err=%v", cmd, help, err)
	}

	// 8. extractConfigFlag before and after subcommand
	cfgPath, rest, err := extractConfigFlag([]string{"query", "hi", "--config", "/tmp/c.json"})
	if err != nil || cfgPath != "/tmp/c.json" || len(rest) != 2 {
		t.Fatalf("extractConfigFlag failed: path=%q rest=%v err=%v", cfgPath, rest, err)
	}
}

func TestReasoningEffortConfigAndAnthropicOmission(t *testing.T) {
	tmp := t.TempDir()
	badCfgPath := filepath.Join(tmp, "bad.json")
	if err := os.WriteFile(badCfgPath, []byte(`{"reasoning_effort":"turbo"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrInitConfig(badCfgPath); err == nil {
		t.Fatalf("expected invalid reasoning_effort in config to fail")
	}

	goodCfgPath := filepath.Join(tmp, "good.json")
	if err := os.WriteFile(goodCfgPath, []byte(`{"reasoning_effort":"low"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadOrInitConfig(goodCfgPath)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.ReasoningEffort != "low" {
		t.Fatalf("expected reasoning_effort=low, got %q", cfg.ReasoningEffort)
	}

	// Offline set-model --reasoning high persists without network
	if err := cmdSetModel(cfg, goodCfgPath, CommonFlags{}, []string{"--reasoning", "high"}); err != nil {
		t.Fatalf("cmdSetModel failed: %v", err)
	}
	reloaded, err := loadOrInitConfig(goodCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ReasoningEffort != "high" {
		t.Fatalf("expected persisted reasoning_effort=high, got %q", reloaded.ReasoningEffort)
	}

	// Payload omission for Anthropic vs inclusion for OpenAI
	anthropicEP := Endpoint{Name: "anthropic", BaseURL: "https://api.anthropic.com/v1"}
	openaiEP := Endpoint{Name: "openai", BaseURL: "https://api.openai.com"}
	if supportsReasoningEffort(anthropicEP) {
		t.Fatalf("expected supportsReasoningEffort(api.anthropic.com) to be false")
	}
	if !supportsReasoningEffort(openaiEP) {
		t.Fatalf("expected supportsReasoningEffort(api.openai.com) to be true")
	}

	pAnthropic := buildChatPayload([]ChatMessage{{Role: "user", Content: "hi"}}, nil, "claude-sonnet-4-5", "high", anthropicEP, true)
	if _, exists := pAnthropic["reasoning_effort"]; exists {
		t.Fatalf("expected reasoning_effort to be omitted for api.anthropic.com")
	}
	pOpenAI := buildChatPayload([]ChatMessage{{Role: "user", Content: "hi"}}, nil, "gpt-4o-mini", "high", openaiEP, true)
	if pOpenAI["reasoning_effort"] != "high" {
		t.Fatalf("expected reasoning_effort=high for openai, got %v", pOpenAI["reasoning_effort"])
	}
}

func TestBuiltinProvidersAndModelsAuth(t *testing.T) {
	cfg := defaultConfig()
	providers := allProvidersMap(cfg)
	for _, required := range []string{"openai", "anthropic", "google", "lmstudio", "ollama", "litellm", "mistral", "openrouter", "deepseek", "groq", "xai"} {
		if _, ok := providers[required]; !ok {
			t.Errorf("missing built-in provider %q", required)
		}
	}
	if canonicalProviderName(cfg, "claude") != "anthropic" || canonicalProviderName(cfg, "gemini") != "google" {
		t.Errorf("provider aliases claude/gemini not mapped")
	}

	var hitNative bool
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v0/models" {
			hitNative = true
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Path == "/v1/models" {
			gotAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini"},{"id":"text-embedding-3-small"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	ep := Endpoint{Name: "openai", BaseURL: srv.URL, APIKey: "tok-123", DefaultModel: "gpt-4o-mini"}
	models := getAvailableModels(ep)
	if hitNative {
		t.Fatalf("should not probe /api/v0/models for non-LM-Studio provider")
	}
	if gotAuth != "Bearer tok-123" {
		t.Fatalf("expected Authorization Bearer token, got %q", gotAuth)
	}
	if len(models) != 1 || models[0].ID != "gpt-4o-mini" {
		t.Fatalf("unexpected filtered models: %+v", models)
	}

	// Non-interactive resolveModel with preferred model skips /models fetch
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()
	m, _, _, err := resolveModel(cfg, "fallback-model", Endpoint{Name: "custom", BaseURL: closedURL, DefaultModel: "my-alias"}, CommonFlags{})
	if err != nil || m != "my-alias" {
		t.Fatalf("expected non-interactive resolveModel to return preferred model without /models call, got m=%q err=%v", m, err)
	}
}

func TestStreamChatAndAgentToolCallAccumulation(t *testing.T) {
	// 1. streamChat ignores keepalive comments and surfaces SSE error frames
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": keepalive\n\ndata: {\"error\":{\"message\":\"rate limit\"}}\n\n"))
	}))
	defer errSrv.Close()

	_, err := streamChat(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, "m", "", Endpoint{Name: "test", BaseURL: errSrv.URL}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "rate limit") {
		t.Fatalf("expected SSE error to be surfaced, got %v", err)
	}

	// 2. streamAgentCompletion reassembles tool_calls deltas and captures usage
	agentSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`data: {"choices":[{"delta":{"reasoning_content":"think "}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_abc","type":"function","function":{"name":"read_file","arguments":"{\"path\":"}}]}}]}`,
			`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"go.mod\"}"}}]}}]}`,
			`data: {"choices":[{"finish_reason":"tool_calls","delta":{}}],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}}`,
			`data: [DONE]`,
		}
		_, _ = w.Write([]byte(strings.Join(chunks, "\n\n") + "\n\n"))
	}))
	defer agentSrv.Close()

	msg, usage, err := streamAgentCompletion(context.Background(), []ChatMessage{{Role: "user", Content: "hi"}}, agentToolsSpec(), "m", "", Endpoint{Name: "test", BaseURL: agentSrv.URL}, nil, nil)
	if err != nil {
		t.Fatalf("streamAgentCompletion failed: %v", err)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "call_abc" || msg.ToolCalls[0].Function.Name != "read_file" || msg.ToolCalls[0].Function.Arguments != `{"path":"go.mod"}` {
		t.Fatalf("unexpected tool call accumulation: %+v", msg.ToolCalls)
	}
	if usage.TotalTokens != 17 || msg.ReasoningContent != "think " {
		t.Fatalf("unexpected usage/reasoning: %+v / %q", usage, msg.ReasoningContent)
	}
}

func TestHelpersTemplatesExtractionDiffMarkdownAndSessions(t *testing.T) {
	// applyTemplate single-pass
	out := applyTemplate("Instr: {instruction}\nBody: {content}", map[string]string{
		"{instruction}": "fix",
		"{content}":     "literal {instruction} text",
	})
	if out != "Instr: fix\nBody: literal {instruction} text" {
		t.Fatalf("applyTemplate cross-substituted: %q", out)
	}

	// extractCodeBlocks preserves indentation & handles nested backticks
	extracted := extractCodeBlocks("Here is code:\n````markdown\n# Title\n```go\n  indented()\n```\n````\nDone.")
	if !strings.Contains(extracted, "  indented()") || !strings.HasPrefix(extracted, "# Title") {
		t.Fatalf("unexpected extractCodeBlocks output: %q", extracted)
	}

	// formatUnifiedDiff does not mark unchanged tail lines as changed on insertion
	diffLines := formatUnifiedDiff("a\nb\nc\nd\ne\nf\ng", "a\ninserted\nb\nc\nd\ne\nf\ng")
	joinedDiff := strings.Join(diffLines, "\n")
	if strings.Contains(joinedDiff, "- c") || strings.Contains(joinedDiff, "+ c") {
		t.Fatalf("diff marked unchanged lines as changed:\n%s", joinedDiff)
	}

	// renderMarkdown protects inline code and renders italic
	resetANSIColors()
	rendered := renderMarkdown("Use `**not_bold**` and *ital* and **bold**")
	if !strings.Contains(rendered, "**not_bold**") {
		t.Fatalf("inline code was mangled: %q", rendered)
	}

	// parseChoice rejects trailing garbage
	if _, err := parseChoice("1abc"); err == nil {
		t.Fatalf("expected parseChoice(\"1abc\") to fail")
	}

	// compactMessages preserves system, initial user, and recent 6 messages
	var msgs []ChatMessage
	msgs = append(msgs, ChatMessage{Role: "system", Content: "sys"})
	msgs = append(msgs, ChatMessage{Role: "user", Content: "task"})
	msgs = append(msgs, ChatMessage{Role: "tool", ToolCallID: "1", Content: strings.Repeat("x", 1000)})
	for i := 0; i < 6; i++ {
		msgs = append(msgs, ChatMessage{Role: "assistant", Content: "recent"})
	}
	compacted, before, after := compactMessages(msgs, 500)
	if after >= before || !strings.Contains(compacted[2].Content, "[compacted tool output") {
		t.Fatalf("expected old tool output to be compacted: before=%d after=%d msg=%q", before, after, compacted[2].Content)
	}

	// Session save/load round-trip
	tmpCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", tmpCache)
	t.Setenv("HOME", tmpCache)
	saved := &SavedAgentSession{
		ID:       "sess-test-123",
		Provider: "openai",
		Model:    "gpt-4o-mini",
		Messages: []ChatMessage{{Role: "user", Content: "hello"}},
	}
	if err := saveAgentSession(saved); err != nil {
		t.Fatalf("saveAgentSession failed: %v", err)
	}
	loaded, err := loadAgentSession("last")
	if err != nil || loaded.ID != "sess-test-123" || len(loaded.Messages) != 1 {
		t.Fatalf("loadAgentSession failed: loaded=%+v err=%v", loaded, err)
	}

	// JSON serialization of ChatMessage keeps "content":""
	rawMsg, _ := json.Marshal(ChatMessage{Role: "assistant", ToolCalls: []ToolCall{{ID: "1"}}})
	if !strings.Contains(string(rawMsg), `"content":""`) {
		t.Fatalf("expected empty content field to be serialized, got %s", rawMsg)
	}
}

func TestAllReasoningEffortLevels(t *testing.T) {
	for _, level := range []string{"", "none", "minimal", "low", "medium", "high", "xhigh", "max", "  MAX "} {
		got, err := validateReasoningEffort(level)
		if err != nil {
			t.Errorf("validateReasoningEffort(%q) returned unexpected error: %v", level, err)
		}
		if got != strings.ToLower(strings.TrimSpace(level)) {
			t.Errorf("validateReasoningEffort(%q) = %q", level, got)
		}
	}
	if _, err := validateReasoningEffort("ultra"); err == nil {
		t.Errorf("expected validateReasoningEffort(\"ultra\") to fail")
	}
}

func TestPerProviderReasoningEffort(t *testing.T) {
	tmp := t.TempDir()

	// Invalid per-provider reasoning_effort in JSON fails loadOrInitConfig
	badPath := filepath.Join(tmp, "bad_provider.json")
	if err := os.WriteFile(badPath, []byte(`{"reasoning_effort":"medium","providers":{"openrouter":{"base_url":"https://openrouter.ai/api","reasoning_effort":"extreme"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadOrInitConfig(badPath); err == nil {
		t.Fatalf("expected invalid per-provider reasoning_effort to fail loadOrInitConfig")
	}

	// Valid config with global="medium", openrouter="max", local="", openai omitted
	cfgPath := filepath.Join(tmp, "cfg.json")
	raw := `{
		"reasoning_effort": "medium",
		"providers": {
			"openrouter": {"base_url": "https://openrouter.ai/api", "api_key_env": "OPENTERM", "default_model": "z-ai/glm-5.3-flash", "reasoning_effort": "max"},
			"local": {"base_url": "http://127.0.0.1:1234", "default_model": "qwen", "reasoning_effort": ""},
			"openai": {"base_url": "https://api.openai.com", "api_key_env": "OPENAI_API_KEY", "default_model": "gpt-4o-mini"}
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadOrInitConfig(cfgPath)
	if err != nil {
		t.Fatalf("loadOrInitConfig failed: %v", err)
	}

	t.Setenv("OPENTERM", "or-key")
	t.Setenv("OPENAI_API_KEY", "oa-key")

	// 1. openrouter overrides global "medium" with "max"
	epOR, err := resolveEndpoint(cfg, CommonFlags{Provider: "openrouter"})
	if err != nil {
		t.Fatal(err)
	}
	_, effOR, _, err := resolveModel(cfg, "", epOR, CommonFlags{})
	if err != nil || effOR != "max" {
		t.Fatalf("expected openrouter reasoning_effort=max, got %q (err=%v)", effOR, err)
	}

	// 2. local explicit "" overrides global "medium" so reasoning_effort is omitted
	epLocal, err := resolveEndpoint(cfg, CommonFlags{Provider: "local"})
	if err != nil {
		t.Fatal(err)
	}
	_, effLocal, _, err := resolveModel(cfg, "", epLocal, CommonFlags{})
	if err != nil || effLocal != "" {
		t.Fatalf("expected local explicit empty reasoning_effort=\"\", got %q (err=%v)", effLocal, err)
	}

	// 3. openai omits reasoning_effort in JSON -> inherits global "medium"
	epOA, err := resolveEndpoint(cfg, CommonFlags{Provider: "openai"})
	if err != nil {
		t.Fatal(err)
	}
	_, effOA, _, err := resolveModel(cfg, "", epOA, CommonFlags{})
	if err != nil || effOA != "medium" {
		t.Fatalf("expected openai to inherit global reasoning_effort=medium, got %q (err=%v)", effOA, err)
	}

	// 4. CLI -r xhigh overrides provider "max"
	_, effCLI, _, err := resolveModel(cfg, "", epOR, CommonFlags{ReasoningEffort: "xhigh"})
	if err != nil || effCLI != "xhigh" {
		t.Fatalf("expected CLI -r xhigh to override provider, got %q (err=%v)", effCLI, err)
	}

	// 5. cmdSetModel with -p openrouter sets provider-level reasoning_effort without touching global
	if err := cmdSetModel(cfg, cfgPath, CommonFlags{Provider: "openrouter"}, []string{"--reasoning", "low"}); err != nil {
		t.Fatalf("cmdSetModel failed: %v", err)
	}
	reloaded, err := loadOrInitConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.ReasoningEffort != "medium" {
		t.Fatalf("expected global reasoning_effort to remain medium, got %q", reloaded.ReasoningEffort)
	}
	if reloaded.Providers["openrouter"].ReasoningEffort == nil || *reloaded.Providers["openrouter"].ReasoningEffort != "low" {
		t.Fatalf("expected openrouter reasoning_effort=low, got %v", reloaded.Providers["openrouter"].ReasoningEffort)
	}
}

func TestFallbackProviderAutomatic(t *testing.T) {
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	fbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[{"id":"z-ai/glm-5.3-flash"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer fbSrv.Close()

	t.Setenv("TERMAI_SERVER_URL", "")
	t.Setenv("TEST_FB_KEY", "fb-secret")

	cfg := defaultConfig()
	cfg.DefaultProvider = "downlocal"
	cfg.FallbackProvider = "cloudfb"
	cfg.Providers = map[string]ProviderConfig{
		"downlocal": {BaseURL: closedURL},
		"cloudfb": {
			BaseURL:         fbSrv.URL,
			APIKeyEnv:       "TEST_FB_KEY",
			DefaultModel:    "z-ai/glm-5.3-flash",
			ReasoningEffort: stringPtr("low"),
		},
	}

	sess, err := initSession(cfg, CommonFlags{}, cfg.Models.Light)
	if err != nil {
		t.Fatalf("expected automatic fallback to succeed, got error: %v", err)
	}
	if sess.Endpoint.Name != "cloudfb" || sess.Model != "z-ai/glm-5.3-flash" || sess.Reasoning != "low" {
		t.Fatalf("unexpected fallback session: %+v", sess)
	}
}

func TestFallbackProviderNonTTYAndQuiet(t *testing.T) {
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	t.Setenv("TERMAI_SERVER_URL", "")

	cfg := defaultConfig()
	cfg.DefaultProvider = "down1"
	cfg.FallbackProvider = "down2"
	cfg.Providers = map[string]ProviderConfig{
		"down1": {BaseURL: closedURL},
		"down2": {BaseURL: closedURL},
	}

	prevCheck := interactiveTTYCheck
	interactiveTTYCheck = func() bool { return false }
	t.Cleanup(func() { interactiveTTYCheck = prevCheck })

	if _, err := resolveEndpointWithFallback(cfg, CommonFlags{}); err == nil {
		t.Fatalf("expected error in non-TTY mode when both providers fail")
	}

	// Even if TTY is true, -q/--quiet suppresses prompting and returns error.
	interactiveTTYCheck = func() bool { return true }
	if _, err := resolveEndpointWithFallback(cfg, CommonFlags{Quiet: true}); err == nil {
		t.Fatalf("expected error in quiet mode when both providers fail")
	}
}

func TestFallbackProviderInteractiveSelect(t *testing.T) {
	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":[{"id":"good-model"}]}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer okSrv.Close()

	t.Setenv("TERMAI_SERVER_URL", "")

	cfg := defaultConfig()
	cfg.DefaultProvider = "downlocal"
	cfg.FallbackProvider = ""
	cfg.Providers = map[string]ProviderConfig{
		"downlocal": {BaseURL: closedURL},
		"working":   {BaseURL: okSrv.URL, DefaultModel: "good-model"},
	}

	prevCheck := interactiveTTYCheck
	interactiveTTYCheck = func() bool { return true }
	t.Cleanup(func() { interactiveTTYCheck = prevCheck })

	// Sorted provider names include builtin + custom; find 1-based index of "working"
	names := sortedProviderNames(allProvidersMap(cfg))
	workingIdx := -1
	for i, n := range names {
		if n == "working" {
			workingIdx = i + 1
			break
		}
	}
	if workingIdx < 1 {
		t.Fatalf("could not find 'working' in provider list")
	}

	// 1. Explicit -p downlocal unreachable -> user answers "y" and selects "working"
	setMockTTYInput(t, "y\n"+string(rune('0'+workingIdx))+"\n")
	if workingIdx >= 10 {
		setMockTTYInput(t, "y\n"+strings.TrimSpace(func() string {
			b := []byte{}
			n := workingIdx
			for n > 0 {
				b = append([]byte{byte('0' + n%10)}, b...)
				n /= 10
			}
			return string(b)
		}())+"\n")
	}
	ep, err := resolveEndpointWithFallback(cfg, CommonFlags{Provider: "downlocal"})
	if err != nil {
		t.Fatalf("expected interactive re-selection to succeed, got %v", err)
	}
	if ep.Name != "working" || ep.DefaultModel != "good-model" {
		t.Fatalf("unexpected selected endpoint: %+v", ep)
	}

	// 2. User declines choosing another provider -> returns error
	setMockTTYInput(t, "n\n")
	if _, err := resolveEndpointWithFallback(cfg, CommonFlags{Provider: "downlocal"}); err == nil {
		t.Fatalf("expected error when user declines choosing another provider")
	}
}

func TestProviderListingShowsDefaultModel(t *testing.T) {
	cfg := defaultConfig()
	if got := formatProviderModel(cfg, ProviderConfig{DefaultModel: "gpt-4o-mini"}); got != "gpt-4o-mini" {
		t.Fatalf("expected DefaultModel, got %q", got)
	}
	if got := formatProviderModel(cfg, ProviderConfig{}); got != "light:qwen2.5-coder-1.5b-instruct-mlx / smart:minicpm5-2b" {
		t.Fatalf("expected config light/smart fallback, got %q", got)
	}

	// Capture stderr from printProviders and verify default models appear instead of URLs
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	t.Cleanup(func() { os.Stderr = origStderr })

	printProviders(cfg)
	_ = w.Close()

	var buf strings.Builder
	tmp := make([]byte, 4096)
	for {
		n, readErr := r.Read(tmp)
		if n > 0 {
			buf.Write(tmp[:n])
		}
		if readErr != nil {
			break
		}
	}
	out := buf.String()
	openaiModel := cfg.Providers["openai"].DefaultModel
	anthropicModel := cfg.Providers["anthropic"].DefaultModel
	if !strings.Contains(out, openaiModel) || !strings.Contains(out, anthropicModel) {
		t.Fatalf("expected default models (%q, %q) in printProviders output:\n%s", openaiModel, anthropicModel, out)
	}
	if strings.Contains(out, "https://api.openai.com") || strings.Contains(out, "http://127.0.0.1:1234") {
		t.Fatalf("expected URLs not to appear in printProviders output:\n%s", out)
	}
}
