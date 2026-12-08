package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

type CommonFlags struct {
	InteractiveModel    bool
	InteractiveProvider bool
	ModelOverride       string
	Provider            string
	AttachFiles         string
	AutoApprove         bool
	ReasoningEffort     string
	Quiet               bool
	ResumeSession       string
	MaxSteps            int
}

type Session struct {
	Endpoint    Endpoint
	Model       string
	Reasoning   string
	ModelMaxCtx int
	Flags       CommonFlags
}

var knownCommands = map[string]bool{
	"explain":    true,
	"query":      true,
	"run":        true,
	"edit":       true,
	"attach":     true,
	"agent":      true,
	"set-model":  true,
	"providers":  true,
	"doctor":     true,
	"completion": true,
	"help":       true,
}

func looksLikePrompt(s string) bool {
	return strings.Contains(s, " ") || strings.Contains(s, "\n")
}

func isKnownProviderToken(cfg *Config, tok string) bool {
	lower := strings.ToLower(strings.TrimSpace(tok))
	if lower == "claude" || lower == "gemini" {
		return true
	}
	if strings.HasPrefix(tok, "http://") || strings.HasPrefix(tok, "https://") {
		return true
	}
	providers := allProvidersMap(cfg)
	_, ok := providers[lower]
	return ok
}

func extractConfigFlag(args []string) (string, []string, error) {
	var configPath string
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		if arg == "--config" {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", nil, fmt.Errorf("flag --config requires a file path")
			}
			configPath = args[i+1]
			i++
			continue
		}
		if strings.HasPrefix(arg, "--config=") {
			configPath = strings.TrimPrefix(arg, "--config=")
			if strings.TrimSpace(configPath) == "" {
				return "", nil, fmt.Errorf("flag --config= requires a non-empty file path")
			}
			continue
		}
		rest = append(rest, arg)
	}
	return configPath, rest, nil
}

func parseCLI(cfg *Config, args []string) (string, CommonFlags, []string, bool, error) {
	var cf CommonFlags
	var command string
	var cmdArgs []string
	var helpRequested bool

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			if command == "" {
				if i+1 < len(args) {
					command = args[i+1]
					cmdArgs = append(cmdArgs, args[i+2:]...)
				}
			} else {
				cmdArgs = append(cmdArgs, args[i+1:]...)
			}
			break
		}

		// Subcommand-specific flags for set-model pass through to cmdSetModel.
		if command == "set-model" {
			if arg == "-i" || arg == "--interactive" || arg == "--light" || arg == "--smart" ||
				strings.HasPrefix(arg, "--light=") || strings.HasPrefix(arg, "--smart=") {
				cmdArgs = append(cmdArgs, arg)
				if (arg == "--light" || arg == "--smart") && i+1 < len(args) {
					i++
					cmdArgs = append(cmdArgs, args[i])
				}
				continue
			}
		}

		switch {
		case arg == "-h" || arg == "--help":
			helpRequested = true

		case arg == "-im" || arg == "--interactive-model":
			cf.InteractiveModel = true

		case arg == "-ip" || arg == "--interactive-provider":
			cf.InteractiveProvider = true

		case arg == "-y":
			cf.AutoApprove = true

		case arg == "-q" || arg == "--quiet" || arg == "--raw":
			cf.Quiet = true

		case arg == "-p" || arg == "--provider":
			if i+1 >= len(args) {
				cf.InteractiveProvider = true
				continue
			}
			next := args[i+1]
			if strings.HasPrefix(next, "-") ||
				(command == "" && knownCommands[next]) ||
				looksLikePrompt(next) ||
				(command != "" && i+1 == len(args)-1 && !isKnownProviderToken(cfg, next)) {
				cf.InteractiveProvider = true
			} else {
				cf.Provider = next
				i++
			}

		case strings.HasPrefix(arg, "-p="):
			cf.Provider = strings.TrimPrefix(arg, "-p=")
		case strings.HasPrefix(arg, "--provider="):
			cf.Provider = strings.TrimPrefix(arg, "--provider=")

		case arg == "-m" || arg == "--model":
			if i+1 >= len(args) {
				cf.InteractiveModel = true
				continue
			}
			next := args[i+1]
			if strings.HasPrefix(next, "-") ||
				(command == "" && knownCommands[next]) ||
				looksLikePrompt(next) {
				cf.InteractiveModel = true
			} else {
				cf.ModelOverride = next
				i++
			}

		case strings.HasPrefix(arg, "-m="):
			cf.ModelOverride = strings.TrimPrefix(arg, "-m=")
		case strings.HasPrefix(arg, "--model="):
			cf.ModelOverride = strings.TrimPrefix(arg, "--model=")

		case arg == "-r" || arg == "--reasoning":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", cf, nil, false, fmt.Errorf("flag %s requires a value (none, minimal, low, medium, high, xhigh, max)", arg)
			}
			cf.ReasoningEffort = args[i+1]
			i++

		case strings.HasPrefix(arg, "-r="):
			cf.ReasoningEffort = strings.TrimPrefix(arg, "-r=")
		case strings.HasPrefix(arg, "--reasoning="):
			cf.ReasoningEffort = strings.TrimPrefix(arg, "--reasoning=")

		case arg == "-f" || arg == "--files":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", cf, nil, false, fmt.Errorf("flag %s requires a comma-separated file list", arg)
			}
			cf.AttachFiles = args[i+1]
			i++

		case strings.HasPrefix(arg, "-f="):
			cf.AttachFiles = strings.TrimPrefix(arg, "-f=")
		case strings.HasPrefix(arg, "--files="):
			cf.AttachFiles = strings.TrimPrefix(arg, "--files=")

		case arg == "--resume":
			if i+1 < len(args) && (args[i+1] == "last" || strings.HasPrefix(args[i+1], "sess-")) {
				cf.ResumeSession = args[i+1]
				i++
			} else {
				cf.ResumeSession = "last"
			}

		case strings.HasPrefix(arg, "--resume="):
			cf.ResumeSession = strings.TrimPrefix(arg, "--resume=")
			if strings.TrimSpace(cf.ResumeSession) == "" {
				cf.ResumeSession = "last"
			}

		case arg == "--max-steps":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", cf, nil, false, fmt.Errorf("flag --max-steps requires a positive integer")
			}
			n, convErr := strconv.Atoi(args[i+1])
			if convErr != nil || n <= 0 {
				return "", cf, nil, false, fmt.Errorf("invalid --max-steps value %q", args[i+1])
			}
			cf.MaxSteps = n
			i++

		case strings.HasPrefix(arg, "--max-steps="):
			raw := strings.TrimPrefix(arg, "--max-steps=")
			n, convErr := strconv.Atoi(raw)
			if convErr != nil || n <= 0 {
				return "", cf, nil, false, fmt.Errorf("invalid --max-steps value %q", raw)
			}
			cf.MaxSteps = n

		case strings.HasPrefix(arg, "-"):
			if command == "explain" || command == "run" {
				// Allow target command flags (e.g. termai explain git -v) after subcommand.
				cmdArgs = append(cmdArgs, arg)
			} else {
				return "", cf, nil, false, fmt.Errorf("unknown flag %q", arg)
			}

		default:
			if command == "" {
				command = arg
			} else {
				cmdArgs = append(cmdArgs, arg)
			}
		}
	}

	if cf.ReasoningEffort != "" {
		clean, err := validateReasoningEffort(cf.ReasoningEffort)
		if err != nil {
			return "", cf, nil, false, err
		}
		cf.ReasoningEffort = clean
	}

	return command, cf, cmdArgs, helpRequested, nil
}

func initSession(cfg *Config, cf CommonFlags, defaultTierModel string) (Session, error) {
	ep, err := resolveEndpointWithFallback(cfg, cf)
	if err != nil {
		return Session{}, err
	}
	model, reasoning, maxCtx, err := resolveModel(cfg, defaultTierModel, ep, cf)
	if err != nil {
		return Session{}, err
	}
	return Session{
		Endpoint:    ep,
		Model:       model,
		Reasoning:   reasoning,
		ModelMaxCtx: maxCtx,
		Flags:       cf,
	}, nil
}

type SavedAgentSession struct {
	ID                    string        `json:"id"`
	CreatedAt             time.Time     `json:"created_at"`
	UpdatedAt             time.Time     `json:"updated_at"`
	CWD                   string        `json:"cwd"`
	Provider              string        `json:"provider"`
	Model                 string        `json:"model"`
	Reasoning             string        `json:"reasoning,omitempty"`
	Messages              []ChatMessage `json:"messages"`
	TotalPromptTokens     int           `json:"total_prompt_tokens"`
	TotalCompletionTokens int           `json:"total_completion_tokens"`
}

func sessionsDir() string {
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		return filepath.Join(cacheDir, "termai", "sessions")
	}
	return filepath.Join(os.TempDir(), "termai-sessions")
}

func saveAgentSession(s *SavedAgentSession) error {
	if s == nil || s.ID == "" {
		return nil
	}
	dir := sessionsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	s.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, s.ID+".json"), data, 0o600)
}

func loadAgentSession(idOrLast string) (*SavedAgentSession, error) {
	dir := sessionsDir()
	target := strings.TrimSpace(idOrLast)
	if target == "" || target == "last" {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("no saved agent sessions found in %s", dir)
		}
		type fileEntry struct {
			name string
			mod  time.Time
		}
		var files []fileEntry
		for _, e := range entries {
			if e.IsDir() || !strings.HasPrefix(e.Name(), "sess-") || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if info, err := e.Info(); err == nil {
				files = append(files, fileEntry{name: e.Name(), mod: info.ModTime()})
			}
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("no saved agent sessions found")
		}
		sort.Slice(files, func(i, j int) bool {
			return files[i].mod.After(files[j].mod)
		})
		target = strings.TrimSuffix(files[0].name, ".json")
	}

	clean := filepath.Base(strings.TrimSuffix(target, ".json"))
	data, err := os.ReadFile(filepath.Join(dir, clean+".json"))
	if err != nil {
		return nil, err
	}
	var sess SavedAgentSession
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, err
	}
	return &sess, nil
}

func estimateMessagesChars(messages []ChatMessage) int {
	total := 0
	for _, m := range messages {
		total += len(m.Content) + len(m.ReasoningContent)
		for _, tc := range m.ToolCalls {
			total += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
	}
	return total
}

func compactMessages(messages []ChatMessage, maxChars int) ([]ChatMessage, int, int) {
	before := estimateMessagesChars(messages)
	const keepRecent = 6
	if before <= maxChars || len(messages) <= 2+keepRecent {
		return messages, before, before
	}

	out := make([]ChatMessage, len(messages))
	copy(out, messages)

	cutoff := len(out) - keepRecent
	for i := 2; i < cutoff; i++ {
		if out[i].Role == "tool" && len(out[i].Content) > 400 {
			origLen := len(out[i].Content)
			preview := truncateOutput(out[i].Content, 160)
			out[i].Content = fmt.Sprintf("[compacted tool output: %d chars; preview: %s]", origLen, strings.ReplaceAll(preview, "\n", " "))
		}
		if out[i].ReasoningContent != "" {
			out[i].ReasoningContent = ""
		}
	}
	after := estimateMessagesChars(out)
	return out, before, after
}
