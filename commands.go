package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

var (
	runFenceRe   = regexp.MustCompile("(?s)```(?:bash|sh|zsh|shell|fish|console|cmd|powershell|text)?\\s*\\r?\\n(.*?)\\r?\\n```")
	inlineCodeRe = regexp.MustCompile("`([^`\n]+)`")
)

func extractCodeBlocks(text string) string {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	type block struct {
		content string
	}
	var blocks []block
	inFence := false
	fenceTicks := 0
	var cur []string

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trimmed, "```") {
				ticks := 0
				for ticks < len(trimmed) && trimmed[ticks] == '`' {
					ticks++
				}
				if ticks >= 3 {
					inFence = true
					fenceTicks = ticks
					cur = nil
					continue
				}
			}
		} else {
			isClosing := len(trimmed) >= fenceTicks
			if isClosing {
				for i := 0; i < len(trimmed); i++ {
					if trimmed[i] != '`' {
						isClosing = false
						break
					}
				}
			}
			if isClosing {
				blocks = append(blocks, block{content: strings.Join(cur, "\n")})
				inFence = false
				fenceTicks = 0
				cur = nil
				continue
			}
			cur = append(cur, line)
		}
	}

	if inFence && len(cur) > 0 {
		blocks = append(blocks, block{content: strings.Join(cur, "\n")})
	}

	if len(blocks) == 0 {
		return strings.Trim(normalized, "\n")
	}
	// Choose the largest fenced block (avoids concatenating explanatory snippets with the full file).
	best := blocks[0].content
	for _, b := range blocks[1:] {
		if len(b.content) > len(best) {
			best = b.content
		}
	}
	return best
}

func applyTemplate(tmpl string, vars map[string]string) string {
	if strings.TrimSpace(tmpl) == "" {
		keys := make([]string, 0, len(vars))
		for k := range vars {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if vars[k] != "" {
				return vars[k]
			}
		}
		return ""
	}
	pairs := make([]string, 0, len(vars)*2)
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		pairs = append(pairs, k, vars[k])
	}
	return strings.NewReplacer(pairs...).Replace(tmpl)
}

func cmdExplain(cfg *Config, cf CommonFlags, args []string) error {
	piped := readPipedStdin()
	if len(args) < 1 && piped == "" {
		return fmt.Errorf("usage: termai explain [flags] <command> [prompt]")
	}

	sess, err := initSession(cfg, cf, cfg.Models.Light)
	if err != nil {
		return err
	}

	command, prompt := "", ""
	if len(args) >= 1 {
		command = args[0]
		prompt = strings.Join(args[1:], " ")
	}
	if piped != "" {
		if prompt != "" {
			prompt += "\n\nPiped input:\n" + piped
		} else {
			prompt = piped
		}
	}

	query := applyTemplate(cfg.Prompts.Explain, map[string]string{
		"{command}": command,
		"{prompt}":  prompt,
	})

	if !cf.Quiet {
		fmt.Fprintf(os.Stderr, "%s[%s | %s]%s\n", ansiDim, sess.Endpoint.Name, sess.Model, ansiReset)
	}
	if _, _, err := streamWithThinking(context.Background(), query, sess.Model, sess.Reasoning, sess.Endpoint, cf.Quiet); err != nil {
		return err
	}
	fmt.Println()
	return nil
}

func cmdQuery(cfg *Config, cf CommonFlags, args []string) error {
	piped := readPipedStdin()
	if len(args) == 0 && piped == "" {
		return fmt.Errorf("usage: termai query [flags] <text>")
	}

	sess, err := initSession(cfg, cf, cfg.Models.Light)
	if err != nil {
		return err
	}

	promptText := strings.Join(args, " ")
	if piped != "" {
		if promptText != "" {
			promptText += "\n\nInput:\n" + piped
		} else {
			promptText = piped
		}
	}

	if !cf.Quiet {
		fmt.Fprintf(os.Stderr, "> Query (%s/%s): %s\n\n", sess.Endpoint.Name, sess.Model, strings.Join(args, " "))
	}
	formatted := applyTemplate(cfg.Prompts.Query, map[string]string{
		"{prompt_text}": promptText,
		"{prompt}":      promptText,
		"{query}":       promptText,
	})

	if _, _, err := streamWithThinking(context.Background(), formatted, sess.Model, sess.Reasoning, sess.Endpoint, cf.Quiet); err != nil {
		return err
	}
	fmt.Println()
	return nil
}

func extractSuggestedCommand(response string) (string, bool) {
	if m := runFenceRe.FindStringSubmatch(response); len(m) > 1 {
		if cmd := strings.TrimSpace(m[1]); cmd != "" {
			return cmd, true
		}
	}
	if m := inlineCodeRe.FindStringSubmatch(response); len(m) > 1 {
		if cmd := strings.TrimSpace(m[1]); cmd != "" {
			return cmd, true
		}
	}
	return "", false
}

func cmdRun(cfg *Config, cf CommonFlags, args []string) error {
	piped := readPipedStdin()
	if len(args) == 0 && piped == "" {
		return fmt.Errorf("usage: termai run [flags] <task description>")
	}

	sess, err := initSession(cfg, cf, cfg.Models.Light)
	if err != nil {
		return err
	}

	userPrompt := strings.Join(args, " ")
	if piped != "" {
		if userPrompt != "" {
			userPrompt += "\n\nContext:\n" + piped
		} else {
			userPrompt = piped
		}
	}
	prompt := applyTemplate(cfg.Prompts.Run, map[string]string{
		"{user_prompt}": userPrompt,
		"{prompt}":      userPrompt,
	})

	if !cf.Quiet {
		fmt.Fprintf(os.Stderr, "> Suggesting a command (%s/%s) for: %s\n\n", sess.Endpoint.Name, sess.Model, strings.Join(args, " "))
	}

	stopSpin := startSpinner(fmt.Sprintf("Generating command (%s)", sess.Model))
	var fullResponse strings.Builder
	_, err = streamChat(context.Background(), []ChatMessage{{Role: "user", Content: prompt}}, sess.Model, sess.Reasoning, sess.Endpoint, func(chunk string) {
		fullResponse.WriteString(chunk)
	}, nil)
	stopSpin()
	if err != nil {
		return err
	}

	response := fullResponse.String()
	cmd, ok := extractSuggestedCommand(response)
	if !ok {
		fmt.Fprintln(os.Stderr, "No valid command found in response:")
		fmt.Println(response)
		return fmt.Errorf("model did not return a command")
	}

	fmt.Printf("Suggested command: %s%s%s\n", ansiBold, cmd, ansiReset)
	approved, _ := smartConfirm(
		cfg,
		"Do you want to run this command?",
		"shell",
		"exec",
		map[string]string{"cmd": cmd},
		sess.Flags.AutoApprove,
		false,
	)
	if approved {
		return runCommand(cmd)
	}
	return nil
}

func runCommand(command string) error {
	fmt.Fprintf(os.Stderr, "Executing: %s\n", command)
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "sh"
	}
	cmd := exec.Command(shell, "-c", command)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return &exitError{code: exitErr.ExitCode(), err: fmt.Errorf("command failed: %w", err)}
		}
		return fmt.Errorf("command failed: %w", err)
	}
	return nil
}

func cmdEdit(cfg *Config, cf CommonFlags, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: termai edit [flags] <file> <instruction>")
	}

	path := args[0]
	instruction := strings.Join(args[1:], " ")

	originalBytes, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read file: %w", err)
	}
	original := string(originalBytes)

	sess, err := initSession(cfg, cf, cfg.Models.Smart)
	if err != nil {
		return err
	}

	if !cf.Quiet {
		fmt.Fprintf(os.Stderr, "\nEditing '%s' (%s/%s) with instruction: '%s'\n\n", path, sess.Endpoint.Name, sess.Model, instruction)
	}
	prompt := applyTemplate(cfg.Prompts.Edit, map[string]string{
		"{instruction}": instruction,
		"{content}":     original,
	})

	stopSpin := startSpinner(fmt.Sprintf("Generating edit (%s)", sess.Model))
	var response strings.Builder
	_, err = streamChat(context.Background(), []ChatMessage{{Role: "user", Content: prompt}}, sess.Model, sess.Reasoning, sess.Endpoint, func(chunk string) {
		response.WriteString(chunk)
	}, nil)
	stopSpin()
	if err != nil {
		return err
	}

	filtered := extractCodeBlocks(response.String())
	if strings.HasSuffix(original, "\n") && !strings.HasSuffix(filtered, "\n") {
		filtered += "\n"
	}
	showDiff(original, filtered)

	approved, _ := smartConfirm(
		cfg,
		"Do you want to apply these changes?",
		"filesystem",
		"edit_file",
		map[string]string{"path": path, "content": filtered},
		sess.Flags.AutoApprove,
		false,
	)
	if approved {
		if err := os.WriteFile(path, []byte(filtered), 0o644); err != nil {
			return fmt.Errorf("failed to write file: %w", err)
		}
		fmt.Fprintf(os.Stderr, "File '%s' updated successfully.\n", path)
	} else {
		fmt.Fprintln(os.Stderr, "No changes applied.")
	}
	return nil
}

func cmdAttach(cfg *Config, cf CommonFlags, args []string) error {
	if len(args) < 2 {
		return fmt.Errorf("usage: termai attach [flags] <file> <query>")
	}

	path := args[0]
	queryText := strings.Join(args[1:], " ")

	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read attachment: %w", err)
	}

	sess, err := initSession(cfg, cf, cfg.Models.Light)
	if err != nil {
		return err
	}

	fullPrompt := applyTemplate(cfg.Prompts.Attach, map[string]string{
		"{query}":   queryText,
		"{prompt}":  queryText,
		"{content}": string(content),
	})

	if !cf.Quiet {
		fmt.Fprintf(os.Stderr, "%s[%s | %s]%s\n", ansiDim, sess.Endpoint.Name, sess.Model, ansiReset)
	}
	if _, _, err := streamWithThinking(context.Background(), fullPrompt, sess.Model, sess.Reasoning, sess.Endpoint, cf.Quiet); err != nil {
		return err
	}
	fmt.Println()
	return nil
}

func cmdSetModel(cfg *Config, configPath string, cf CommonFlags, args []string) error {
	flags := flag.NewFlagSet("set-model", flag.ContinueOnError)
	light := flags.String("light", "", "AI model for lightweight tasks")
	smart := flags.String("smart", "", "AI model for smarter tasks")
	reasoningFlag := flags.String("reasoning", "", "Default reasoning effort (none/minimal/low/medium/high/xhigh/max)")
	interactive := flags.Bool("interactive", false, "Interactive model selection")
	flags.BoolVar(interactive, "i", false, "Interactive model selection")
	if err := flags.Parse(args); err != nil {
		return err
	}

	reasoningVal := strings.TrimSpace(*reasoningFlag)
	if reasoningVal == "" {
		reasoningVal = strings.TrimSpace(cf.ReasoningEffort)
	}
	if reasoningVal != "" {
		clean, err := validateReasoningEffort(reasoningVal)
		if err != nil {
			return err
		}
		reasoningVal = clean
	}

	doInteractive := *interactive || cf.InteractiveModel || cf.InteractiveProvider
	if !doInteractive && *light == "" && *smart == "" && reasoningVal == "" {
		return fmt.Errorf("usage: termai set-model [--light <id>] [--smart <id>] [-r <effort>] [-p <provider>] [-i]")
	}

	updatedProvider := ""
	if doInteractive {
		ep, err := resolveEndpoint(cfg, cf)
		if err != nil {
			return err
		}
		models := getAvailableModels(ep)
		if len(models) == 0 {
			return fmt.Errorf("no chat models found on %s", ep.Name)
		}
		cfg.Models.Light, _ = interactiveSelectModel(models, cfg.Models.Light, "lightweight")
		cfg.Models.Smart, _ = interactiveSelectModel(models, cfg.Models.Smart, "smart")
		if reasoningVal == "" {
			reasoningVal = promptReasoningEffort(cfg.ReasoningEffort)
		}
		if cf.Provider != "" {
			if cfg.Providers == nil {
				cfg.Providers = make(map[string]ProviderConfig)
			}
			canonical := canonicalProviderName(cfg, cf.Provider)
			all := allProvidersMap(cfg)
			if p, ok := all[canonical]; ok {
				p.ReasoningEffort = stringPtr(reasoningVal)
				cfg.Providers[canonical] = p
				updatedProvider = canonical
			} else {
				cfg.ReasoningEffort = reasoningVal
			}
		} else {
			cfg.ReasoningEffort = reasoningVal
		}
	} else {
		if *light != "" {
			cfg.Models.Light = *light
		}
		if *smart != "" {
			cfg.Models.Smart = *smart
		}
		if reasoningVal != "" {
			if cf.Provider != "" {
				canonical := canonicalProviderName(cfg, cf.Provider)
				all := allProvidersMap(cfg)
				p, ok := all[canonical]
				if !ok {
					return fmt.Errorf("unknown provider %q", cf.Provider)
				}
				if cfg.Providers == nil {
					cfg.Providers = make(map[string]ProviderConfig)
				}
				p.ReasoningEffort = stringPtr(reasoningVal)
				cfg.Providers[canonical] = p
				updatedProvider = canonical
			} else {
				cfg.ReasoningEffort = reasoningVal
			}
		}
	}

	if err := saveConfig(configPath, cfg); err != nil {
		return fmt.Errorf("failed to save configuration: %w", err)
	}
	fmt.Printf("Lightweight model set to: %s\n", cfg.Models.Light)
	fmt.Printf("Smarter model set to: %s\n", cfg.Models.Smart)
	if updatedProvider != "" {
		fmt.Printf("Provider %q reasoning effort set to: %s (global: %s)\n", updatedProvider, reasoningVal, cfg.ReasoningEffort)
	} else {
		fmt.Printf("Reasoning effort set to: %s\n", cfg.ReasoningEffort)
	}
	fmt.Printf("Configuration saved to %s\n", configPath)
	return nil
}

func cmdDoctor(cfg *Config, cf CommonFlags, configPath string) error {
	fmt.Println("TermAI Doctor")
	fmt.Println("-------------")
	fmt.Printf("Config path:      %s\n", configPath)
	fmt.Printf("Default provider: %s\n", cfg.DefaultProvider)
	fbProvider := cfg.FallbackProvider
	if fbProvider == "" {
		fbProvider = "(none)"
	}
	fmt.Printf("Fallback provider: %s\n", fbProvider)
	fmt.Printf("Reasoning effort: %s\n", cfg.ReasoningEffort)
	fmt.Printf("Light model:      %s\n", cfg.Models.Light)
	fmt.Printf("Smart model:      %s\n", cfg.Models.Smart)
	fmt.Println()

	ep, epErr := resolveEndpoint(cfg, cf)
	if epErr != nil {
		fmt.Printf("Active endpoint:  error (%v)\n", epErr)
	} else {
		reachable := serverReachable(ep.BaseURL, ep.APIKey)
		status := ansiRed + "unreachable" + ansiReset
		if reachable {
			status = ansiGreen + "reachable" + ansiReset
		}
		fmt.Printf("Active endpoint:  %s (%s) [%s]\n", ep.Name, ep.BaseURL, status)
		if ep.ReasoningEffort != nil {
			eff := *ep.ReasoningEffort
			if eff == "" {
				eff = "(omitted)"
			}
			fmt.Printf("Endpoint effort:  %s (overrides global %q)\n", eff, cfg.ReasoningEffort)
		}
	}

	fmt.Println()
	printProviders(cfg)

	fmt.Println()
	fmt.Printf("Sentinel enabled: %v\n", cfg.Sentinel.Enabled)
	if cfg.Sentinel.Enabled {
		checkURL := strings.TrimSpace(cfg.Sentinel.URL)
		if checkURL == "" {
			checkURL = "http://127.0.0.1:8765/check"
		}
		health := ansiYellow + "offline" + ansiReset
		if sentinelHealthy(checkURL) {
			health = ansiGreen + "online" + ansiReset
		}
		fmt.Printf("Sentinel URL:     %s [%s]\n", checkURL, health)
		fmt.Printf("Sentinel dir:     %s\n", resolveSentinelDir(cfg))
		fmt.Printf("Thresholds:       auto<%.2f | warn>=%.2f | block>=%.2f\n",
			cfg.Sentinel.autoApproveThreshold(), cfg.Sentinel.warnThreshold(), cfg.Sentinel.blockThreshold())
	}
	return nil
}

func cmdCompletion(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: termai completion <bash|zsh>")
	}
	switch strings.ToLower(args[0]) {
	case "bash":
		fmt.Print(`_termai_completions() {
  local cur="${COMP_WORDS[COMP_CWORD]}"
  local cmds="explain query run edit attach agent providers set-model doctor completion help"
  local flags="-p --provider -ip --interactive-provider -m --model -im --interactive-model -r --reasoning -f --files -y -q --quiet --raw --resume --max-steps --config -h --help"
  if [[ "$cur" == -* ]]; then
    COMPREPLY=( $(compgen -W "$flags" -- "$cur") )
  elif [[ ${COMP_CWORD} -eq 1 ]]; then
    COMPREPLY=( $(compgen -W "$cmds $flags" -- "$cur") )
  fi
}
complete -F _termai_completions termai
`)
		return nil
	case "zsh":
		fmt.Print(`#compdef termai
_termai() {
  local -a cmds flags
  cmds=(
    'explain:Explain a command and its output'
    'query:Ask a free-form question'
    'run:Suggest and run a shell command'
    'edit:Edit a file based on instruction'
    'attach:Attach a file to a query'
    'agent:Run autonomous coding agent'
    'providers:List available providers'
    'set-model:Set default models and reasoning effort'
    'doctor:Check config, endpoint, and Sentinel'
    'completion:Output shell completion script'
    'help:Show help'
  )
  flags=(
    '-p[Pick provider]:provider'
    '--provider[Pick provider]:provider'
    '-ip[Interactive provider]'
    '-m[Pick model]:model'
    '--model[Pick model]:model'
    '-im[Interactive model]'
    '-r[Reasoning effort]:effort:(none minimal low medium high xhigh max)'
    '--reasoning[Reasoning effort]:effort:(none minimal low medium high xhigh max)'
    '-f[Attach files]:files:_files'
    '-y[Auto-approve low-risk actions]'
    '-q[Quiet/raw output]'
    '--quiet[Quiet/raw output]'
    '--resume[Resume saved agent session]'
    '--max-steps[Max agent steps]:steps'
    '--config[Explicit config path]:file:_files'
    '-h[Show help]'
    '--help[Show help]'
  )
  _arguments '*: :->args' && return
  if (( CURRENT == 2 )); then
    _describe 'command' cmds
  fi
  _describe 'flag' flags
}
compdef _termai termai
`)
		return nil
	default:
		return fmt.Errorf("unsupported shell %q (supported: bash, zsh)", args[0])
	}
}
