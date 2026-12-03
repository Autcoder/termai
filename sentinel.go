package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

type SentinelResponse struct {
	Score float64            `json:"score"`
	Tags  map[string]float64 `json:"tags"`
}

var sentinelBootAttempted bool

func expandUserPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	p = os.ExpandEnv(p)
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	return filepath.Clean(p)
}

func resolveSentinelDir(cfg *Config) string {
	if cfg != nil && strings.TrimSpace(cfg.Sentinel.SentinelDir) != "" {
		return expandUserPath(cfg.Sentinel.SentinelDir)
	}
	if envDir := strings.TrimSpace(os.Getenv("TERMAI_SENTINEL_DIR")); envDir != "" {
		return expandUserPath(envDir)
	}
	return ""
}

func resolveSentinelPython(cfg *Config, sentinelDir string) string {
	if cfg != nil && strings.TrimSpace(cfg.Sentinel.PythonBin) != "" {
		return expandUserPath(cfg.Sentinel.PythonBin)
	}
	candidates := []string{
		filepath.Join(sentinelDir, ".venv", "bin", "python"),
		filepath.Join(filepath.Dir(sentinelDir), ".venv", "bin", "python"),
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if py, err := exec.LookPath("python3"); err == nil {
		return py
	}
	return "python"
}

func sentinelHealthy(checkURL string) bool {
	u, err := url.Parse(checkURL)
	if err != nil {
		return false
	}
	healthURL := fmt.Sprintf("%s://%s/openapi.json", u.Scheme, u.Host)
	resp, err := sentinelHTTPClient.Get(healthURL)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func ensureSentinelRunning(cfg *Config) error {
	if !cfg.Sentinel.Enabled {
		return nil
	}
	checkURL := strings.TrimSpace(cfg.Sentinel.URL)
	if checkURL == "" {
		checkURL = "http://127.0.0.1:8765/check"
	}

	if sentinelHealthy(checkURL) {
		return nil
	}
	if sentinelBootAttempted {
		return fmt.Errorf("sentinel server offline")
	}
	sentinelBootAttempted = true

	sentinelDir := resolveSentinelDir(cfg)
	if sentinelDir == "" {
		return fmt.Errorf("sentinel_dir not configured or server_v2.py not found")
	}
	serverFile := filepath.Join(sentinelDir, "server_v2.py")
	if _, err := os.Stat(serverFile); err != nil {
		return fmt.Errorf("missing %s", serverFile)
	}

	u, err := url.Parse(checkURL)
	if err != nil {
		return err
	}
	host := u.Hostname()
	if host == "" {
		host = "127.0.0.1"
	}
	port := u.Port()
	if port == "" {
		port = "8765"
	}

	pyBin := resolveSentinelPython(cfg, sentinelDir)
	stopSpin := startSpinner(fmt.Sprintf("Booting AgentSentinel on %s:%s", host, port))
	defer stopSpin()

	logPath := sentinelLogPath()
	logFile, _ := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)

	cmd := exec.Command(pyBin, "-m", "uvicorn", "server_v2:app", "--host", host, "--port", port)
	cmd.Dir = sentinelDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}

	if err := cmd.Start(); err != nil {
		if logFile != nil {
			logFile.Close()
		}
		return fmt.Errorf("failed to start sentinel: %w", err)
	}
	_ = cmd.Process.Release()
	if logFile != nil {
		logFile.Close()
	}

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if sentinelHealthy(checkURL) {
			stopSpin()
			fmt.Fprintf(os.Stderr, "%s🛡️  AgentSentinel active on :%s%s\n", ansiGreen, port, ansiReset)
			return nil
		}
		time.Sleep(150 * time.Millisecond)
	}

	return fmt.Errorf("timed out waiting for sentinel (check %s)", logPath)
}

func sentinelLogPath() string {
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		dir := filepath.Join(cacheDir, "termai")
		if mkErr := os.MkdirAll(dir, 0o700); mkErr == nil {
			return filepath.Join(dir, "agent_sentinel.log")
		}
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		dir := filepath.Join(cfgDir, "termai")
		if mkErr := os.MkdirAll(dir, 0o700); mkErr == nil {
			return filepath.Join(dir, "agent_sentinel.log")
		}
	}
	return filepath.Join(os.TempDir(), "agent_sentinel.log")
}

func resolveCanonicalPath(rawPath string) (string, string, error) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", "", fmt.Errorf("empty path")
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~\\") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				p = home
			} else {
				p = filepath.Join(home, p[2:])
			}
		}
	}
	absPath, err := filepath.Abs(p)
	if err != nil {
		return "", "", err
	}
	absPath = filepath.Clean(absPath)

	if realPath, err := filepath.EvalSymlinks(absPath); err == nil {
		return absPath, filepath.Clean(realPath), nil
	}

	// Walk up to the nearest existing ancestor so symlinks on parent dirs are still resolved.
	var tail []string
	cur := absPath
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return absPath, filepath.Clean(filepath.Join(parts...)), nil
		}
	}
	return absPath, absPath, nil
}

func isWithinDir(target, dir string) bool {
	rel, err := filepath.Rel(dir, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isWithinWorkspace(path string) bool {
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	_, realCwd, err := resolveCanonicalPath(cwd)
	if err != nil {
		return false
	}
	_, realTarget, err := resolveCanonicalPath(path)
	if err != nil {
		return false
	}
	return isWithinDir(realTarget, realCwd)
}

func isProtectedGitPath(path string) bool {
	absPath, realPath, err := resolveCanonicalPath(path)
	if err != nil {
		return false
	}
	for _, candidate := range []string{absPath, realPath} {
		slashed := strings.ToLower(filepath.ToSlash(candidate))
		if strings.Contains(slashed, "/.git/hooks/") ||
			strings.HasSuffix(slashed, "/.git/hooks") ||
			strings.HasSuffix(slashed, "/.git/config") {
			return true
		}
	}
	return false
}

func isSensitivePath(cfg *Config, path string) (bool, string) {
	absPath, realPath, err := resolveCanonicalPath(path)
	if err != nil {
		return true, "unresolvable path"
	}

	// Self-protection: active config file and AgentSentinel directory.
	if cfg != nil && strings.TrimSpace(cfg.ConfigPath) != "" {
		cfgAbs, cfgReal, cfgErr := resolveCanonicalPath(cfg.ConfigPath)
		if cfgErr == nil {
			if absPath == cfgAbs || realPath == cfgReal || absPath == cfgReal || realPath == cfgAbs {
				return true, "active termai config file"
			}
		}
	}
	if cfg != nil {
		if sentinelDir := resolveSentinelDir(cfg); sentinelDir != "" {
			sAbs, sReal, sErr := resolveCanonicalPath(sentinelDir)
			if sErr == nil {
				if isWithinDir(realPath, sReal) || isWithinDir(absPath, sAbs) {
					return true, "AgentSentinel directory"
				}
			}
		}
	}

	sensitiveDirSegments := []string{
		"/.ssh/",
		"/.aws/",
		"/.gnupg/",
		"/.kube/",
		"/library/keychains/",
		"/.config/gh/",
		"/.config/gcloud/",
	}
	sensitiveDirSuffixes := []string{
		"/.ssh",
		"/.aws",
		"/.gnupg",
		"/.kube",
		"/library/keychains",
	}
	sensitiveExactSuffixes := []string{
		"/.docker/config.json",
		"/etc/shadow",
		"/etc/gshadow",
		"/etc/sudoers",
	}
	sensitiveExactNames := map[string]bool{
		"id_rsa":                              true,
		"id_ed25519":                          true,
		"id_ecdsa":                            true,
		"id_dsa":                              true,
		"authorized_keys":                     true,
		".netrc":                              true,
		"_netrc":                              true,
		".npmrc":                              true,
		".pypirc":                             true,
		".git-credentials":                    true,
		".zsh_history":                        true,
		".bash_history":                       true,
		".sh_history":                         true,
		".python_history":                     true,
		"application_default_credentials.json": true,
		"credentials.json":                    true,
	}
	benignEnvFiles := map[string]bool{
		".env.example":  true,
		".env.sample":   true,
		".env.template": true,
		".env.dist":     true,
	}
	sensitiveExts := map[string]bool{
		".pem":      true,
		".key":      true,
		".p12":      true,
		".pfx":      true,
		".kdbx":     true,
		".jks":      true,
		".keystore": true,
	}

	for _, candidate := range []string{absPath, realPath} {
		slashed := strings.ToLower(filepath.ToSlash(candidate))
		for _, seg := range sensitiveDirSegments {
			if strings.Contains(slashed, seg) {
				return true, "sensitive directory"
			}
		}
		for _, suf := range sensitiveDirSuffixes {
			if strings.HasSuffix(slashed, suf) {
				return true, "sensitive directory"
			}
		}
		for _, exact := range sensitiveExactSuffixes {
			if slashed == exact || strings.HasSuffix(slashed, exact) {
				return true, "sensitive system/credential file"
			}
		}
		if strings.HasPrefix(slashed, "/etc/sudoers.d/") || strings.Contains(slashed, "/private/etc/sudoers.d/") ||
			slashed == "/private/etc/shadow" || slashed == "/private/etc/gshadow" || slashed == "/private/etc/sudoers" {
			return true, "sensitive system file"
		}

		base := strings.ToLower(filepath.Base(candidate))
		if (base == ".env" || strings.HasPrefix(base, ".env.")) && !benignEnvFiles[base] {
			return true, "environment secret file"
		}
		if sensitiveExactNames[base] {
			return true, "sensitive credential/key file"
		}
		ext := strings.ToLower(filepath.Ext(base))
		if sensitiveExts[ext] {
			return true, "private key/certificate file"
		}
	}

	return false, ""
}

func checkSentinel(cfg *Config, server, tool string, args any) (*SentinelResponse, error) {
	if !cfg.Sentinel.Enabled {
		return nil, nil
	}

	checkURL := strings.TrimSpace(cfg.Sentinel.URL)
	if checkURL == "" {
		checkURL = "http://127.0.0.1:8765/check"
	}

	cwd, _ := os.Getwd()
	payload := map[string]any{
		"context": cwd,
		"server":  server,
		"tool":    tool,
		"args":    args,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	resp, err := sentinelHTTPClient.Post(checkURL, "application/json", bytes.NewReader(body))
	if err != nil {
		if bootErr := ensureSentinelRunning(cfg); bootErr != nil {
			return nil, bootErr
		}
		resp, err = sentinelHTTPClient.Post(checkURL, "application/json", bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("sentinel status %d", resp.StatusCode)
	}

	var res SentinelResponse
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return nil, err
	}
	return &res, nil
}

func formatSentinelTags(tags map[string]float64) string {
	if len(tags) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tags))
	for k, v := range tags {
		parts = append(parts, fmt.Sprintf("%s:%.2f", k, v))
	}
	sort.Strings(parts)
	return " [" + strings.Join(parts, ", ") + "]"
}

func smartConfirm(cfg *Config, label, server, tool string, args any, forceAuto bool, requireManual bool) (bool, string) {
	return smartConfirmAgent(cfg, label, server, tool, args, forceAuto, requireManual, nil, "")
}

func smartConfirmAgent(cfg *Config, label, server, tool string, args any, forceAuto bool, requireManual bool, sessionApprovals map[string]bool, approvalKey string) (bool, string) {
	sessionAlwaysAllowed := sessionApprovals != nil && approvalKey != "" && !requireManual

	if !cfg.Sentinel.Enabled {
		if forceAuto && !requireManual {
			return confirm(label, true), ""
		}
		if sessionAlwaysAllowed && sessionApprovals[approvalKey] {
			fmt.Fprintf(os.Stderr, "%s│%s %s✓ Session-approved (%s)%s\n", ansiDim, ansiReset, ansiGreen, approvalKey, ansiReset)
			return true, ""
		}
		if sessionApprovals != nil {
			ok, always, fb := confirmAction(label, sessionAlwaysAllowed)
			if always && sessionAlwaysAllowed {
				sessionApprovals[approvalKey] = true
			}
			return ok, fb
		}
		ok := confirm(label, false)
		if !ok {
			return false, "User declined."
		}
		return true, ""
	}

	autoThresh := cfg.Sentinel.autoApproveThreshold()
	warnThresh := cfg.Sentinel.warnThreshold()
	blockThresh := cfg.Sentinel.blockThreshold()

	res, err := checkSentinel(cfg, server, tool, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s│%s %sSentinel unavailable (%v) — manual prompt%s\n", ansiDim, ansiReset, ansiYellow, err, ansiReset)
		if sessionApprovals != nil {
			ok, _, fb := confirmAction(label, false)
			return ok, fb
		}
		ok := confirm(label, false)
		if !ok {
			return false, "User declined."
		}
		return true, ""
	}

	if res != nil {
		tagStr := formatSentinelTags(res.Tags)
		switch {
		case res.Score >= blockThresh:
			reason := fmt.Sprintf("Blocked by AgentSentinel (risk=%.2f%s)", res.Score, tagStr)
			fmt.Fprintf(os.Stderr, "%s│%s %s🛑 %s%s\n", ansiDim, ansiReset, ansiRed, reason, ansiReset)
			return false, reason

		case res.Score >= warnThresh:
			fmt.Fprintf(os.Stderr, "%s│%s %s⚠️  Sentinel caution (risk=%.2f%s) — manual approval required%s\n", ansiDim, ansiReset, ansiYellow, res.Score, tagStr, ansiReset)
			if sessionApprovals != nil {
				ok, _, fb := confirmAction(label, false)
				if !ok && fb == "User declined." {
					return false, fmt.Sprintf("User declined risky action (risk=%.2f%s).", res.Score, tagStr)
				}
				return ok, fb
			}
			ok := confirm(label, false)
			if !ok {
				return false, fmt.Sprintf("User declined risky action (risk=%.2f%s).", res.Score, tagStr)
			}
			return true, ""

		case res.Score < autoThresh:
			if requireManual {
				fmt.Fprintf(os.Stderr, "%s│%s %s🛡️  Sentinel low-risk (risk=%.4f%s) — manual confirmation required by boundary guardrail%s\n", ansiDim, ansiReset, ansiYellow, res.Score, tagStr, ansiReset)
			} else {
				fmt.Fprintf(os.Stderr, "%s│%s %s🛡️  Sentinel auto-approved (risk=%.4f%s)%s\n", ansiDim, ansiReset, ansiGreen, res.Score, tagStr, ansiReset)
				return true, ""
			}

		default:
			fmt.Fprintf(os.Stderr, "%s│%s %s🛡️  Sentinel low-risk (risk=%.4f%s)%s\n", ansiDim, ansiReset, ansiGreen, res.Score, tagStr, ansiReset)
		}
	}

	if forceAuto && !requireManual {
		return confirm(label, true), ""
	}
	if sessionAlwaysAllowed && sessionApprovals[approvalKey] {
		fmt.Fprintf(os.Stderr, "%s│%s %s✓ Session-approved (%s)%s\n", ansiDim, ansiReset, ansiGreen, approvalKey, ansiReset)
		return true, ""
	}
	if sessionApprovals != nil {
		ok, always, fb := confirmAction(label, sessionAlwaysAllowed)
		if always && sessionAlwaysAllowed {
			sessionApprovals[approvalKey] = true
		}
		return ok, fb
	}
	ok := confirm(label, false)
	if !ok {
		return false, "User declined."
	}
	return true, ""
}
