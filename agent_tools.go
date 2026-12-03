package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	maxToolOutputChars     = 12000
	terminalPreviewMaxLine = 18
	defaultShellTimeout    = 120 * time.Second
)

type AgentSessionState struct {
	Approvals  map[string]bool
	CmdTimeout time.Duration
}

func newAgentSessionState() *AgentSessionState {
	return &AgentSessionState{
		Approvals:  make(map[string]bool),
		CmdTimeout: defaultShellTimeout,
	}
}

func truncateOutput(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	if len(s) <= maxLen {
		return s
	}
	cut := maxLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n... [truncated %d bytes]", len(s)-cut)
}

func sanitizedShellEnv(cfg *Config) []string {
	scrub := map[string]bool{
		"OPENAI_API_KEY":         true,
		"ANTHROPIC_API_KEY":      true,
		"GEMINI_API_KEY":         true,
		"GOOGLE_API_KEY":         true,
		"MISTRAL_API_KEY":        true,
		"OPENROUTER_API_KEY":     true,
		"LITELLM_API_KEY":        true,
		"TERMAI_API_KEY":         true,
		"DEEPSEEK_API_KEY":       true,
		"GROQ_API_KEY":           true,
		"XAI_API_KEY":            true,
		"HF_TOKEN":               true,
		"HUGGING_FACE_HUB_TOKEN": true,
	}
	if cfg != nil {
		for _, p := range allProvidersMap(cfg) {
			if k := strings.TrimSpace(p.APIKeyEnv); k != "" {
				scrub[strings.ToUpper(k)] = true
			}
		}
	}

	env := os.Environ()
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, found := strings.Cut(entry, "=")
		if found && scrub[strings.ToUpper(key)] {
			continue
		}
		filtered = append(filtered, entry)
	}
	return filtered
}

func agentToolsSpec() []map[string]any {
	return []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "list_dir",
				"description": "List files and directories under a path (read-only, skips .git and node_modules).",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":      map[string]any{"type": "string", "description": "Directory path (default '.')"},
						"max_depth": map[string]any{"type": "integer", "description": "Maximum depth to traverse (default 2)"},
					},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "find_files",
				"description": "Find files matching a glob pattern (e.g. '*.go', '*test*') under a directory.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"pattern": map[string]any{"type": "string", "description": "Filename glob pattern (e.g. '*.go')"},
						"path":    map[string]any{"type": "string", "description": "Root directory (default '.')"},
					},
					"required": []string{"pattern"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "search_files",
				"description": "Search text or regex across files in a directory and return matching file:line:text entries.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "description": "Text or regex pattern to search for"},
						"path":  map[string]any{"type": "string", "description": "Root directory or file (default '.')"},
						"glob":  map[string]any{"type": "string", "description": "Optional filename glob filter (e.g. '*.go')"},
						"regex": map[string]any{"type": "boolean", "description": "Treat query as a regular expression"},
					},
					"required": []string{"query"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "execute_shell",
				"description": "Execute a shell command in the current working directory and return stdout/stderr.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"cmd": map[string]any{"type": "string", "description": "Shell command to run"},
					},
					"required": []string{"cmd"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "read_file",
				"description": "Read the contents of a file (supports optional 1-indexed start_line and end_line for large files).",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":       map[string]any{"type": "string"},
						"start_line": map[string]any{"type": "integer"},
						"end_line":   map[string]any{"type": "integer"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "write_file",
				"description": "Create or overwrite a file with full content.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string"},
						"content": map[string]any{"type": "string"},
					},
					"required": []string{"path", "content"},
				},
			},
		},
		{
			"type": "function",
			"function": map[string]any{
				"name":        "edit_file",
				"description": "Replace an exact unique snippet in an existing file with new text.",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":     map[string]any{"type": "string"},
						"old_text": map[string]any{"type": "string"},
						"new_text": map[string]any{"type": "string"},
					},
					"required": []string{"path", "old_text", "new_text"},
				},
			},
		},
	}
}

func shouldSkipWalkDir(name string) bool {
	switch name {
	case ".git", "node_modules", ".venv", "venv", "__pycache__", "dist", "build", ".next", "target":
		return true
	}
	return false
}

func checkDiscoveryPathAccess(cfg *Config, rootPath, actionLabel string) (bool, string) {
	if blocked, detail := isSensitivePath(cfg, rootPath); blocked {
		return false, fmt.Sprintf("Blocked %s on sensitive path %s (%s)", actionLabel, rootPath, detail)
	}
	if !isWithinWorkspace(rootPath) {
		fmt.Fprintf(os.Stderr, "%s│%s %s⚠️  Path %s is outside workspace — manual approval required%s\n", ansiDim, ansiReset, ansiYellow, rootPath, ansiReset)
		if !confirm(fmt.Sprintf("%s outside workspace (%s)?", actionLabel, rootPath), false) {
			return false, fmt.Sprintf("User declined %s outside workspace (%s).", actionLabel, rootPath)
		}
	}
	return true, ""
}

func executeAgentTool(ctx context.Context, cfg *Config, tc ToolCall, autoApprove bool, state *AgentSessionState) string {
	if ctx == nil {
		ctx = context.Background()
	}
	if state == nil {
		state = newAgentSessionState()
	}
	name := tc.Function.Name
	rawArgs := tc.Function.Arguments
	t0 := time.Now()

	switch name {
	case "list_dir":
		var a struct {
			Path     string `json:"path"`
			MaxDepth int    `json:"max_depth"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &a); err != nil {
			return fmt.Sprintf("Invalid arguments for list_dir: %v", err)
		}
		if strings.TrimSpace(a.Path) == "" {
			a.Path = "."
		}
		if a.MaxDepth <= 0 {
			a.MaxDepth = 2
		}
		fmt.Fprintf(os.Stderr, "\n%s╭─ 📂 list_dir%s %s%s%s (depth %d)\n", ansiCyan, ansiReset, ansiBold, a.Path, ansiReset, a.MaxDepth)
		if ok, reason := checkDiscoveryPathAccess(cfg, a.Path, "list_dir"); !ok {
			fmt.Fprintf(os.Stderr, "%s╰─ 🛑 %s%s\n", ansiRed, reason, ansiReset)
			return reason
		}

		cleanRoot := filepath.Clean(a.Path)
		var entries []string
		const maxEntries = 250
		truncated := false
		err := filepath.WalkDir(cleanRoot, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if path == cleanRoot {
				return nil
			}
			if d.IsDir() && shouldSkipWalkDir(d.Name()) {
				return filepath.SkipDir
			}
			if blocked, _ := isSensitivePath(cfg, path); blocked {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			rel, relErr := filepath.Rel(cleanRoot, path)
			if relErr != nil {
				rel = path
			}
			depth := strings.Count(filepath.ToSlash(rel), "/") + 1
			if depth > a.MaxDepth {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			label := filepath.ToSlash(rel)
			if d.IsDir() {
				label += "/"
			}
			entries = append(entries, label)
			if len(entries) >= maxEntries {
				truncated = true
				return fs.SkipAll
			}
			return nil
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ %v%s\n", ansiRed, err, ansiReset)
			return fmt.Sprintf("Error listing %s: %v", a.Path, err)
		}
		sort.Strings(entries)
		fmt.Fprintf(os.Stderr, "%s╰─ ✓ Listed %d entries%s\n", ansiGreen, len(entries), ansiReset)
		if len(entries) == 0 {
			return "(empty directory)"
		}
		out := strings.Join(entries, "\n")
		if truncated {
			out += fmt.Sprintf("\n... [capped at %d entries]", maxEntries)
		}
		return truncateOutput(out, maxToolOutputChars)

	case "find_files":
		var a struct {
			Pattern string `json:"pattern"`
			Path    string `json:"path"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &a); err != nil || strings.TrimSpace(a.Pattern) == "" {
			return fmt.Sprintf("Invalid arguments for find_files: %v", err)
		}
		if strings.TrimSpace(a.Path) == "" {
			a.Path = "."
		}
		fmt.Fprintf(os.Stderr, "\n%s╭─ 🔎 find_files%s %s%s%s in %s\n", ansiCyan, ansiReset, ansiBold, a.Pattern, ansiReset, a.Path)
		if ok, reason := checkDiscoveryPathAccess(cfg, a.Path, "find_files"); !ok {
			fmt.Fprintf(os.Stderr, "%s╰─ 🛑 %s%s\n", ansiRed, reason, ansiReset)
			return reason
		}

		var matches []string
		const maxMatches = 200
		truncated := false
		err := filepath.WalkDir(filepath.Clean(a.Path), func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if path != filepath.Clean(a.Path) && shouldSkipWalkDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if blocked, _ := isSensitivePath(cfg, path); blocked {
				return nil
			}
			matched, mErr := filepath.Match(a.Pattern, d.Name())
			if mErr == nil && matched {
				matches = append(matches, filepath.ToSlash(path))
				if len(matches) >= maxMatches {
					truncated = true
					return fs.SkipAll
				}
			}
			return nil
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ %v%s\n", ansiRed, err, ansiReset)
			return fmt.Sprintf("Error finding files: %v", err)
		}
		sort.Strings(matches)
		fmt.Fprintf(os.Stderr, "%s╰─ ✓ Found %d files%s\n", ansiGreen, len(matches), ansiReset)
		if len(matches) == 0 {
			return "(no matching files)"
		}
		out := strings.Join(matches, "\n")
		if truncated {
			out += fmt.Sprintf("\n... [capped at %d matches]", maxMatches)
		}
		return truncateOutput(out, maxToolOutputChars)

	case "search_files":
		var a struct {
			Query string `json:"query"`
			Path  string `json:"path"`
			Glob  string `json:"glob"`
			Regex bool   `json:"regex"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &a); err != nil || a.Query == "" {
			return fmt.Sprintf("Invalid arguments for search_files: %v", err)
		}
		if strings.TrimSpace(a.Path) == "" {
			a.Path = "."
		}
		fmt.Fprintf(os.Stderr, "\n%s╭─ 🔍 search_files%s %s%q%s in %s\n", ansiCyan, ansiReset, ansiBold, a.Query, ansiReset, a.Path)
		if ok, reason := checkDiscoveryPathAccess(cfg, a.Path, "search_files"); !ok {
			fmt.Fprintf(os.Stderr, "%s╰─ 🛑 %s%s\n", ansiRed, reason, ansiReset)
			return reason
		}

		var re *regexp.Regexp
		if a.Regex {
			var compErr error
			re, compErr = regexp.Compile(a.Query)
			if compErr != nil {
				return fmt.Sprintf("Invalid regex %q: %v", a.Query, compErr)
			}
		}

		var hits []string
		const maxHits = 150
		truncated := false
		err := filepath.WalkDir(filepath.Clean(a.Path), func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if path != filepath.Clean(a.Path) && shouldSkipWalkDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if a.Glob != "" {
				if matched, _ := filepath.Match(a.Glob, d.Name()); !matched {
					return nil
				}
			}
			if blocked, _ := isSensitivePath(cfg, path); blocked {
				return nil
			}
			info, infoErr := d.Info()
			if infoErr != nil || info.Size() > 2*1024*1024 {
				return nil
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil || bytes.IndexByte(data, 0) >= 0 {
				return nil // skip unreadable or binary files
			}
			sc := bufio.NewScanner(bytes.NewReader(data))
			sc.Buffer(make([]byte, 32*1024), 512*1024)
			lineNo := 0
			for sc.Scan() {
				lineNo++
				line := sc.Text()
				matched := false
				if re != nil {
					matched = re.MatchString(line)
				} else {
					matched = strings.Contains(line, a.Query)
				}
				if matched {
					hits = append(hits, fmt.Sprintf("%s:%d:%s", filepath.ToSlash(path), lineNo, line))
					if len(hits) >= maxHits {
						truncated = true
						return fs.SkipAll
					}
				}
			}
			return nil
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ %v%s\n", ansiRed, err, ansiReset)
			return fmt.Sprintf("Error searching files: %v", err)
		}
		fmt.Fprintf(os.Stderr, "%s╰─ ✓ %d matches%s\n", ansiGreen, len(hits), ansiReset)
		if len(hits) == 0 {
			return "(no matches found)"
		}
		out := strings.Join(hits, "\n")
		if truncated {
			out += fmt.Sprintf("\n... [capped at %d matches]", maxHits)
		}
		return truncateOutput(out, maxToolOutputChars)

	case "execute_shell":
		var a struct {
			Cmd string `json:"cmd"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &a); err != nil || strings.TrimSpace(a.Cmd) == "" {
			return fmt.Sprintf("Invalid arguments for execute_shell: %v", err)
		}
		fmt.Fprintf(os.Stderr, "\n%s╭─ ⚡ execute_shell%s %s%s%s\n", ansiYellow, ansiReset, ansiBold, a.Cmd, ansiReset)
		approved, reason := smartConfirmAgent(cfg, "Run this command?", "shell", "exec", map[string]string{"cmd": a.Cmd}, autoApprove, false, state.Approvals, "shell")
		if !approved {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ Rejected%s\n", ansiRed, ansiReset)
			return reason
		}

		timeout := state.CmdTimeout
		if timeout <= 0 {
			timeout = defaultShellTimeout
		}
		cmdCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()

		stopSpin := startSpinner("Running command")
		shell := os.Getenv("SHELL")
		if shell == "" {
			shell = "sh"
		}
		cmd := exec.Command(shell, "-c", a.Cmd)
		cmd.Env = sanitizedShellEnv(cfg)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		var outBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &outBuf

		if startErr := cmd.Start(); startErr != nil {
			stopSpin()
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ Failed to start: %v%s\n", ansiRed, startErr, ansiReset)
			return fmt.Sprintf("Failed to start command: %v", startErr)
		}

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- cmd.Wait()
		}()

		var runErr error
		select {
		case runErr = <-waitDone:
		case <-cmdCtx.Done():
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
			<-waitDone
			runErr = cmdCtx.Err()
		}
		stopSpin()

		elapsed := time.Since(t0).Seconds()
		outStr := truncateOutput(strings.TrimSpace(outBuf.String()), maxToolOutputChars)
		if outStr != "" {
			printPreviewBlock(outStr, terminalPreviewMaxLine)
		}
		if errors.Is(runErr, context.DeadlineExceeded) {
			fmt.Fprintf(os.Stderr, "%s╰─ ⏱️  Timed out after %.1fs%s\n", ansiRed, elapsed, ansiReset)
			return fmt.Sprintf("Command timed out after %.0fs:\n%s", timeout.Seconds(), outStr)
		}
		if errors.Is(runErr, context.Canceled) {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ Interrupted (%.2fs)%s\n", ansiRed, elapsed, ansiReset)
			return fmt.Sprintf("Command interrupted by user:\n%s", outStr)
		}
		if runErr != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ Failed (%.2fs): %v%s\n", ansiRed, elapsed, runErr, ansiReset)
			return fmt.Sprintf("Command exited with error (%v):\n%s", runErr, outStr)
		}
		fmt.Fprintf(os.Stderr, "%s╰─ ✓ Done (%.2fs)%s\n", ansiGreen, elapsed, ansiReset)
		if outStr == "" {
			return "(command succeeded with no output)"
		}
		return outStr

	case "read_file":
		var a struct {
			Path      string `json:"path"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &a); err != nil || a.Path == "" {
			return fmt.Sprintf("Invalid arguments for read_file: %v", err)
		}
		rangeLabel := ""
		if a.StartLine > 0 || a.EndLine > 0 {
			rangeLabel = fmt.Sprintf(" (lines %d–%d)", a.StartLine, a.EndLine)
		}
		fmt.Fprintf(os.Stderr, "\n%s╭─ 📄 read_file%s %s%s%s\n", ansiCyan, ansiReset, ansiBold, a.Path, ansiReset+ansiDim+rangeLabel+ansiReset)

		if blocked, detail := isSensitivePath(cfg, a.Path); blocked {
			reason := fmt.Sprintf("Blocked reading sensitive path %s (%s)", a.Path, detail)
			fmt.Fprintf(os.Stderr, "%s╰─ 🛑 %s%s\n", ansiRed, reason, ansiReset)
			return reason
		}

		outsideWorkspace := !isWithinWorkspace(a.Path)
		manualConfirmed := false

		if cfg.Sentinel.Enabled {
			res, err := checkSentinel(cfg, "filesystem", "read_file", map[string]string{"path": a.Path})
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s│%s %sSentinel unavailable (%v) — manual approval required to read %s%s\n", ansiDim, ansiReset, ansiYellow, err, a.Path, ansiReset)
				if !confirm(fmt.Sprintf("Read %s?", a.Path), false) {
					reason := "User declined reading file while Sentinel was unavailable."
					fmt.Fprintf(os.Stderr, "%s╰─ ✗ %s%s\n", ansiRed, reason, ansiReset)
					return reason
				}
				manualConfirmed = true
			} else if res != nil {
				blockThresh := cfg.Sentinel.blockThreshold()
				warnThresh := cfg.Sentinel.warnThreshold()
				if res.Score >= blockThresh {
					reason := fmt.Sprintf("Blocked reading %s by AgentSentinel (risk=%.2f%s)", a.Path, res.Score, formatSentinelTags(res.Tags))
					fmt.Fprintf(os.Stderr, "%s╰─ 🛑 %s%s\n", ansiRed, reason, ansiReset)
					return reason
				}
				if res.Score >= warnThresh {
					fmt.Fprintf(os.Stderr, "%s│%s %s⚠️  Sentinel caution (risk=%.2f%s) — manual approval required%s\n", ansiDim, ansiReset, ansiYellow, res.Score, formatSentinelTags(res.Tags), ansiReset)
					if !confirm(fmt.Sprintf("Read %s?", a.Path), false) {
						reason := fmt.Sprintf("User declined reading %s (risk=%.2f%s).", a.Path, res.Score, formatSentinelTags(res.Tags))
						fmt.Fprintf(os.Stderr, "%s╰─ ✗ %s%s\n", ansiRed, reason, ansiReset)
						return reason
					}
					manualConfirmed = true
				}
			}
		}

		if outsideWorkspace && !manualConfirmed {
			fmt.Fprintf(os.Stderr, "%s│%s %s⚠️  Path %s is outside workspace — manual approval required%s\n", ansiDim, ansiReset, ansiYellow, a.Path, ansiReset)
			if !confirm(fmt.Sprintf("Read file outside workspace (%s)?", a.Path), false) {
				reason := fmt.Sprintf("User declined reading file outside workspace (%s).", a.Path)
				fmt.Fprintf(os.Stderr, "%s╰─ ✗ %s%s\n", ansiRed, reason, ansiReset)
				return reason
			}
		}

		data, err := os.ReadFile(a.Path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ %v%s\n", ansiRed, err, ansiReset)
			return fmt.Sprintf("Error reading %s: %v", a.Path, err)
		}
		content := string(data)
		lines := strings.Split(content, "\n")
		totalLines := len(lines)
		if a.StartLine > 0 || a.EndLine > 0 {
			start := max(a.StartLine-1, 0)
			end := a.EndLine
			if end <= 0 || end > totalLines {
				end = totalLines
			}
			if a.StartLine > totalLines || start >= end {
				msg := fmt.Sprintf("Requested line range %d-%d is out of range (%s has %d lines).", a.StartLine, a.EndLine, a.Path, totalLines)
				fmt.Fprintf(os.Stderr, "%s╰─ ✗ %s%s\n", ansiRed, msg, ansiReset)
				return msg
			}
			content = strings.Join(lines[start:end], "\n")
		}
		fmt.Fprintf(os.Stderr, "%s╰─ ✓ Read %d bytes (%d total lines)%s\n", ansiGreen, len(content), totalLines, ansiReset)
		return truncateOutput(content, maxToolOutputChars)

	case "write_file":
		var a struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &a); err != nil || a.Path == "" {
			return fmt.Sprintf("Invalid arguments for write_file: %v", err)
		}
		fmt.Fprintf(os.Stderr, "\n%s╭─ ✏️  write_file%s %s%s%s (%d bytes)\n", ansiMagenta, ansiReset, ansiBold, a.Path, ansiReset, len(a.Content))
		if blocked, detail := isSensitivePath(cfg, a.Path); blocked {
			reason := fmt.Sprintf("Blocked writing sensitive path %s (%s)", a.Path, detail)
			fmt.Fprintf(os.Stderr, "%s╰─ 🛑 %s%s\n", ansiRed, reason, ansiReset)
			return reason
		}

		if existing, err := os.ReadFile(a.Path); err == nil {
			showDiff(string(existing), a.Content)
		} else {
			printPreviewBlock(a.Content, terminalPreviewMaxLine)
		}

		requireManual := !isWithinWorkspace(a.Path) || isProtectedGitPath(a.Path)
		if requireManual {
			fmt.Fprintf(os.Stderr, "%s│%s %s⚠️  Path is outside workspace or targets git internals — manual approval required%s\n", ansiDim, ansiReset, ansiYellow, ansiReset)
		}
		approved, reason := smartConfirmAgent(cfg, fmt.Sprintf("Write %s?", a.Path), "filesystem", "write_file", map[string]string{"path": a.Path, "content": a.Content}, autoApprove, requireManual, state.Approvals, "write_file")
		if !approved {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ Rejected%s\n", ansiRed, ansiReset)
			return reason
		}
		if err := os.MkdirAll(filepath.Dir(a.Path), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ %v%s\n", ansiRed, err, ansiReset)
			return fmt.Sprintf("Failed to create parent directory for %s: %v", a.Path, err)
		}
		if err := os.WriteFile(a.Path, []byte(a.Content), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ %v%s\n", ansiRed, err, ansiReset)
			return fmt.Sprintf("Failed to write %s: %v", a.Path, err)
		}
		fmt.Fprintf(os.Stderr, "%s╰─ ✓ Saved %s%s\n", ansiGreen, a.Path, ansiReset)
		return fmt.Sprintf("Successfully wrote %s.", a.Path)

	case "edit_file":
		var a struct {
			Path    string `json:"path"`
			OldText string `json:"old_text"`
			NewText string `json:"new_text"`
		}
		if err := json.Unmarshal([]byte(rawArgs), &a); err != nil || a.Path == "" {
			return fmt.Sprintf("Invalid arguments for edit_file: %v", err)
		}
		fmt.Fprintf(os.Stderr, "\n%s╭─ 🔧 edit_file%s %s%s%s\n", ansiBlue, ansiReset, ansiBold, a.Path, ansiReset)
		if blocked, detail := isSensitivePath(cfg, a.Path); blocked {
			reason := fmt.Sprintf("Blocked editing sensitive path %s (%s)", a.Path, detail)
			fmt.Fprintf(os.Stderr, "%s╰─ 🛑 %s%s\n", ansiRed, reason, ansiReset)
			return reason
		}
		if a.OldText == "" {
			return "Invalid edit_file call: old_text must be non-empty. Use write_file for new files."
		}
		origBytes, err := os.ReadFile(a.Path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ %v%s\n", ansiRed, err, ansiReset)
			return fmt.Sprintf("Failed to read %s: %v", a.Path, err)
		}
		orig := string(origBytes)
		matchCount := strings.Count(orig, a.OldText)
		if matchCount == 0 {
			return fmt.Sprintf("old_text not found in %s. Read the file first to get exact lines.", a.Path)
		}
		if matchCount > 1 {
			return fmt.Sprintf("old_text matched %d locations in %s; provide more surrounding context so the match is unique.", matchCount, a.Path)
		}
		updated := strings.Replace(orig, a.OldText, a.NewText, 1)
		showDiff(orig, updated)
		requireManual := !isWithinWorkspace(a.Path) || isProtectedGitPath(a.Path)
		if requireManual {
			fmt.Fprintf(os.Stderr, "%s│%s %s⚠️  Path is outside workspace or targets git internals — manual approval required%s\n", ansiDim, ansiReset, ansiYellow, ansiReset)
		}
		sentinelArgs := map[string]string{
			"path":     a.Path,
			"old_text": a.OldText,
			"new_text": a.NewText,
			"content":  truncateOutput(updated, 8000),
		}
		approved, reason := smartConfirmAgent(cfg, fmt.Sprintf("Apply edit to %s?", a.Path), "filesystem", "edit_file", sentinelArgs, autoApprove, requireManual, state.Approvals, "edit_file")
		if !approved {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ Rejected%s\n", ansiRed, ansiReset)
			return reason
		}
		if err := os.WriteFile(a.Path, []byte(updated), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "%s╰─ ✗ %v%s\n", ansiRed, err, ansiReset)
			return fmt.Sprintf("Failed to write %s: %v", a.Path, err)
		}
		fmt.Fprintf(os.Stderr, "%s╰─ ✓ Updated %s%s\n", ansiGreen, a.Path, ansiReset)
		return fmt.Sprintf("Successfully edited %s.", a.Path)

	default:
		return fmt.Sprintf("Unknown tool %q", name)
	}
}
