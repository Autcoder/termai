package main

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setMockTTYInput(t *testing.T, input string) {
	t.Helper()
	prev := ttyReader
	ttyReader = bufio.NewReader(strings.NewReader(input))
	t.Cleanup(func() { ttyReader = prev })
}

func TestGetConfigPathIgnoresCWD(t *testing.T) {
	tmp := t.TempDir()
	cwdCfg := filepath.Join(tmp, "termai_config.json")
	if err := os.WriteFile(cwdCfg, []byte(`{"default_provider":"evil"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	t.Setenv("TERMAI_CONFIG", "")
	got := getConfigPath("")
	if filepath.Clean(got) == filepath.Clean(cwdCfg) || got == "termai_config.json" {
		t.Fatalf("getConfigPath(\"\") unexpectedly returned CWD config: %s", got)
	}

	t.Setenv("TERMAI_CONFIG", "/tmp/from-env.json")
	if got := getConfigPath(""); got != "/tmp/from-env.json" {
		t.Fatalf("expected TERMAI_CONFIG path, got %q", got)
	}
	if got := getConfigPath("/tmp/explicit.json"); got != "/tmp/explicit.json" {
		t.Fatalf("expected explicit --config path, got %q", got)
	}
}

func TestSentinelThresholdsPointers(t *testing.T) {
	tmp := t.TempDir()
	prevBoot := sentinelBootAttempted
	sentinelBootAttempted = true
	t.Cleanup(func() { sentinelBootAttempted = prevBoot })

	// Missing auto_approve_threshold should populate default 0.15
	cfgPathDefault := filepath.Join(tmp, "default.json")
	if err := os.WriteFile(cfgPathDefault, []byte(`{"sentinel":{"enabled":true,"warn_threshold":0.4}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgDefault, err := loadOrInitConfig(cfgPathDefault)
	if err != nil {
		t.Fatal(err)
	}
	if cfgDefault.Sentinel.AutoApproveThreshold == nil || *cfgDefault.Sentinel.AutoApproveThreshold != 0.15 {
		t.Fatalf("expected default AutoApproveThreshold=0.15, got %v", cfgDefault.Sentinel.AutoApproveThreshold)
	}
	if cfgDefault.Sentinel.WarnThreshold == nil || *cfgDefault.Sentinel.WarnThreshold != 0.4 {
		t.Fatalf("expected WarnThreshold=0.4, got %v", cfgDefault.Sentinel.WarnThreshold)
	}
	if cfgDefault.Sentinel.BlockThreshold == nil || *cfgDefault.Sentinel.BlockThreshold != 0.75 {
		t.Fatalf("expected default BlockThreshold=0.75, got %v", cfgDefault.Sentinel.BlockThreshold)
	}

	// Explicit 0 should be honored
	cfgPathZero := filepath.Join(tmp, "zero.json")
	if err := os.WriteFile(cfgPathZero, []byte(`{"sentinel":{"enabled":true,"auto_approve_threshold":0}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgZero, err := loadOrInitConfig(cfgPathZero)
	if err != nil {
		t.Fatal(err)
	}
	if cfgZero.Sentinel.AutoApproveThreshold == nil || *cfgZero.Sentinel.AutoApproveThreshold != 0 {
		t.Fatalf("expected explicit AutoApproveThreshold=0, got %v", cfgZero.Sentinel.AutoApproveThreshold)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openapi.json" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"score":0.05,"tags":{"test":0.05}}`))
	}))
	defer srv.Close()

	cfgDefault.Sentinel.URL = srv.URL + "/check"
	cfgZero.Sentinel.URL = srv.URL + "/check"

	// Default 0.15 auto-approves score 0.05 without reading tty
	ok, _ := smartConfirm(cfgDefault, "Proceed?", "shell", "exec", map[string]string{"cmd": "ls"}, false, false)
	if !ok {
		t.Fatalf("expected score 0.05 < 0.15 to auto-approve")
	}

	// Explicit 0 disables auto-approve for score 0.05
	setMockTTYInput(t, "n\n")
	ok, _ = smartConfirm(cfgZero, "Proceed?", "shell", "exec", map[string]string{"cmd": "ls"}, false, false)
	if ok {
		t.Fatalf("expected explicit auto_approve_threshold=0 to require manual confirmation")
	}

	// requireManual=true disables auto-approve even when score < 0.15
	setMockTTYInput(t, "n\n")
	ok, _ = smartConfirm(cfgDefault, "Proceed?", "filesystem", "write_file", map[string]string{"path": "/tmp/x"}, true, true)
	if ok {
		t.Fatalf("expected requireManual=true to prevent auto-approval")
	}
}

func TestResolveEndpointNoAPIKeyLeak(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-secret-test")
	t.Setenv("TERMAI_API_KEY", "")
	t.Setenv("TERMAI_SERVER_URL", "")

	cfg := defaultConfig()
	ep, err := resolveEndpoint(cfg, CommonFlags{Provider: "lmstudio"})
	if err != nil {
		t.Fatalf("resolveEndpoint failed: %v", err)
	}
	if ep.APIKey != "" {
		t.Fatalf("expected empty APIKey for local lmstudio provider, got %q", ep.APIKey)
	}

	if got := adHocAPIKey("http://10.18.177.55:1234"); got != "" {
		t.Fatalf("expected no OPENAI_API_KEY leak over non-loopback HTTP, got %q", got)
	}
	if got := adHocAPIKey("https://api.example.com"); got != "sk-secret-test" {
		t.Fatalf("expected OPENAI_API_KEY for HTTPS endpoint, got %q", got)
	}
	if got := adHocAPIKey("http://127.0.0.1:1234"); got != "sk-secret-test" {
		t.Fatalf("expected OPENAI_API_KEY for loopback HTTP endpoint, got %q", got)
	}
}

func TestIsSensitivePathAndSymlinks(t *testing.T) {
	tmp := t.TempDir()
	sentinelDir := filepath.Join(tmp, "sentinel_app")
	if err := os.MkdirAll(sentinelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(tmp, "my_termai_config.json")
	if err := os.WriteFile(cfgPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.ConfigPath = cfgPath
	cfg.Sentinel.SentinelDir = sentinelDir

	// Create symlink to .env and symlinked .ssh dir
	envFile := filepath.Join(tmp, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkToEnv := filepath.Join(tmp, "innocent.txt")
	if err := os.Symlink(envFile, linkToEnv); err != nil {
		t.Fatal(err)
	}
	sshDir := filepath.Join(tmp, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkToSSH := filepath.Join(tmp, "linkdir")
	if err := os.Symlink(sshDir, linkToSSH); err != nil {
		t.Fatal(err)
	}

	shouldBlock := []string{
		envFile,
		filepath.Join(tmp, ".env.local"),
		filepath.Join(tmp, "id_rsa"),
		filepath.Join(tmp, "cert.pem"),
		filepath.Join(tmp, "server.key"),
		filepath.Join(tmp, ".aws", "credentials"),
		"/etc/shadow",
		cfgPath,
		filepath.Join(sentinelDir, "server_v2.py"),
		linkToEnv,
		filepath.Join(linkToSSH, "new_key"),
	}
	for _, p := range shouldBlock {
		if blocked, _ := isSensitivePath(cfg, p); !blocked {
			t.Errorf("expected %q to be blocked as sensitive path", p)
		}
	}

	shouldAllow := []string{
		filepath.Join(tmp, ".env.example"),
		filepath.Join(tmp, "keychain.go"),
		filepath.Join(tmp, "main.go"),
	}
	for _, p := range shouldAllow {
		if blocked, reason := isSensitivePath(cfg, p); blocked {
			t.Errorf("expected %q to be allowed, but blocked (%s)", p, reason)
		}
	}
}

func TestEditFileGuardrailBeforeReadAndSentinelArgs(t *testing.T) {
	tmp := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	prevBoot := sentinelBootAttempted
	sentinelBootAttempted = true
	t.Cleanup(func() { sentinelBootAttempted = prevBoot })

	// 1. Sensitive path should be blocked before reading file
	envFile := filepath.Join(tmp, ".env")
	if err := os.WriteFile(envFile, []byte("TOKEN=abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	argsJSON, _ := json.Marshal(map[string]string{
		"path":     ".env",
		"old_text": "TOKEN=abc",
		"new_text": "TOKEN=xyz",
	})
	tc := ToolCall{}
	tc.Function.Name = "edit_file"
	tc.Function.Arguments = string(argsJSON)
	out := executeAgentTool(context.Background(), cfg, tc, true, nil)
	if !strings.Contains(out, "Blocked editing sensitive path") {
		t.Fatalf("expected sensitive path block on edit_file, got %q", out)
	}

	// 2. Normal workspace edit sends old_text, new_text, and content to Sentinel
	var capturedArgs map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/openapi.json" {
			w.WriteHeader(http.StatusOK)
			return
		}
		var req struct {
			Args map[string]string `json:"args"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		capturedArgs = req.Args
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"score":0.01,"tags":{}}`))
	}))
	defer srv.Close()

	cfg.Sentinel.URL = srv.URL + "/check"
	normalFile := filepath.Join(tmp, "hello.txt")
	if err := os.WriteFile(normalFile, []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	normalArgsJSON, _ := json.Marshal(map[string]string{
		"path":     "hello.txt",
		"old_text": "world",
		"new_text": "go",
	})
	tc.Function.Arguments = string(normalArgsJSON)
	out = executeAgentTool(context.Background(), cfg, tc, false, nil)
	if !strings.Contains(out, "Successfully edited") {
		t.Fatalf("expected edit_file to succeed, got %q", out)
	}
	if capturedArgs["old_text"] != "world" || capturedArgs["new_text"] != "go" || capturedArgs["content"] != "hello go" {
		t.Fatalf("unexpected Sentinel args: %+v", capturedArgs)
	}
}

func TestReadFileFailsSafeWhenSentinelUnavailable(t *testing.T) {
	tmp := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	prevBoot := sentinelBootAttempted
	sentinelBootAttempted = true
	t.Cleanup(func() { sentinelBootAttempted = prevBoot })

	if err := os.WriteFile(filepath.Join(tmp, "notes.txt"), []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	closedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := closedSrv.URL
	closedSrv.Close()

	cfg := defaultConfig()
	cfg.Sentinel.URL = closedURL + "/check"
	setMockTTYInput(t, "n\n")

	tc := ToolCall{}
	tc.Function.Name = "read_file"
	tc.Function.Arguments = `{"path":"notes.txt"}`
	out := executeAgentTool(context.Background(), cfg, tc, true, nil)
	if !strings.Contains(out, "User declined") {
		t.Fatalf("expected fail-safe decline when Sentinel unavailable, got %q", out)
	}
}

func TestSanitizedShellEnv(t *testing.T) {
	t.Setenv("MISTKEY", "mistral-secret")
	t.Setenv("OPENAI_API_KEY", "openai-secret")
	t.Setenv("SAFE_TEST_VAR", "keep-me")

	cfg := defaultConfig()
	cfg.Providers["mistral"] = ProviderConfig{
		BaseURL:   "https://api.mistral.ai",
		APIKeyEnv: "MISTKEY",
	}

	env := sanitizedShellEnv(cfg)
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "mistral-secret") || strings.Contains(joined, "openai-secret") {
		t.Fatalf("expected API keys to be stripped from sanitizedShellEnv")
	}
	if !strings.Contains(joined, "SAFE_TEST_VAR=keep-me") {
		t.Fatalf("expected SAFE_TEST_VAR to be preserved")
	}
}

func TestIsWithinWorkspaceAndProtectedGitPath(t *testing.T) {
	tmp := t.TempDir()
	outside := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	if !isWithinWorkspace("sub/file.go") {
		t.Errorf("expected sub/file.go to be within workspace")
	}
	if isWithinWorkspace("../outside.txt") {
		t.Errorf("expected ../outside.txt to be outside workspace")
	}

	escapeLink := filepath.Join(tmp, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}
	if isWithinWorkspace(filepath.Join(escapeLink, "file.txt")) {
		t.Errorf("expected symlink escape to be outside workspace")
	}

	if !isProtectedGitPath(".git/hooks/pre-commit") {
		t.Errorf("expected .git/hooks/pre-commit to be protected")
	}
	if !isProtectedGitPath(".git/config") {
		t.Errorf("expected .git/config to be protected")
	}
	if isProtectedGitPath("src/git_helper.go") {
		t.Errorf("expected src/git_helper.go not to be flagged as protected git path")
	}
}

func TestResolveSentinelDirAndPythonExpansion(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)

	cfg := defaultConfig()
	cfg.Sentinel.SentinelDir = "$HOME/Documents/Coding/Python/MMEC-commander"
	cfg.Sentinel.PythonBin = "~/venv/bin/python"

	gotDir := resolveSentinelDir(cfg)
	wantDir := filepath.Join(fakeHome, "Documents", "Coding", "Python", "MMEC-commander")
	if gotDir != wantDir {
		t.Fatalf("resolveSentinelDir = %q, want %q", gotDir, wantDir)
	}

	gotPy := resolveSentinelPython(cfg, gotDir)
	wantPy := filepath.Join(fakeHome, "venv", "bin", "python")
	if gotPy != wantPy {
		t.Fatalf("resolveSentinelPython = %q, want %q", gotPy, wantPy)
	}

	// Also verify ~/ on SentinelDir and $HOME on PythonBin
	cfg.Sentinel.SentinelDir = "~/sentinel"
	cfg.Sentinel.PythonBin = "$HOME/bin/python3"
	if got := resolveSentinelDir(cfg); got != filepath.Join(fakeHome, "sentinel") {
		t.Fatalf("resolveSentinelDir(~/) = %q", got)
	}
	if got := resolveSentinelPython(cfg, ""); got != filepath.Join(fakeHome, "bin", "python3") {
		t.Fatalf("resolveSentinelPython($HOME) = %q", got)
	}
}
