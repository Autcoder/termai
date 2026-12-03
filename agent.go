package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultAgentMaxSteps     = 30
	defaultAgentContextChars = 160000
)

func trustedGlobalAgentPromptPaths() []string {
	var paths []string
	if exe, err := os.Executable(); err == nil {
		paths = append(paths, filepath.Join(filepath.Dir(exe), "agent_prompt.txt"))
		if realExe, err := filepath.EvalSymlinks(exe); err == nil && filepath.Dir(realExe) != filepath.Dir(exe) {
			paths = append(paths, filepath.Join(filepath.Dir(realExe), "agent_prompt.txt"))
		}
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		paths = append(paths, filepath.Join(cfgDir, "termai", "agent_prompt.txt"))
	}
	return paths
}

func isSameFileOrPath(a, b string) bool {
	if infoA, errA := os.Stat(a); errA == nil {
		if infoB, errB := os.Stat(b); errB == nil {
			if os.SameFile(infoA, infoB) {
				return true
			}
		}
	}
	_, realA, errA := resolveCanonicalPath(a)
	_, realB, errB := resolveCanonicalPath(b)
	return errA == nil && errB == nil && realA == realB
}

func loadCustomAgentPrompt() string {
	trustedPaths := trustedGlobalAgentPromptPaths()

	// 1. Per-project override in current working directory (e.g. ./agent_prompt.txt)
	if data, err := os.ReadFile("agent_prompt.txt"); err == nil {
		if s := strings.TrimSpace(string(data)); s != "" {
			isTrustedGlobal := false
			for _, gp := range trustedPaths {
				if isSameFileOrPath("agent_prompt.txt", gp) {
					isTrustedGlobal = true
					break
				}
			}
			if isTrustedGlobal {
				return s
			}
			fmt.Fprintf(os.Stderr, "%s⚠️  Found project-local ./agent_prompt.txt:%s\n", ansiYellow, ansiReset)
			printPreviewBlock(s, 15)
			if confirm("Load project-local agent_prompt.txt instructions?", false) {
				return s
			}
		}
	}

	// 2. Trusted global prompt next to binary or in user config dir
	for _, gp := range trustedPaths {
		if data, err := os.ReadFile(gp); err == nil {
			if s := strings.TrimSpace(string(data)); s != "" {
				return s
			}
		}
	}
	return ""
}

func turnToolSignature(tcs []ToolCall) string {
	parts := make([]string, len(tcs))
	for i, tc := range tcs {
		parts[i] = tc.Function.Name + ":" + tc.Function.Arguments
	}
	return strings.Join(parts, "|")
}

func detectLoopPattern(history []string) bool {
	n := len(history)
	if n >= 3 && history[n-1] == history[n-2] && history[n-2] == history[n-3] {
		return true
	}
	if n >= 4 && history[n-1] == history[n-3] && history[n-2] == history[n-4] {
		return true
	}
	return false
}

func cmdAgent(cfg *Config, cf CommonFlags, args []string) error {
	piped := readPipedStdin()
	if len(args) == 0 && piped == "" && cf.ResumeSession == "" {
		return fmt.Errorf("usage: termai agent [flags] <task>")
	}

	sess, err := initSession(cfg, cf, cfg.Models.Smart)
	if err != nil {
		return err
	}

	if cfg.Sentinel.Enabled {
		_ = ensureSentinelRunning(cfg)
	}

	cwd, _ := os.Getwd()
	tools := agentToolsSpec()
	state := newAgentSessionState()

	var messages []ChatMessage
	var savedSess *SavedAgentSession

	if cf.ResumeSession != "" {
		loaded, loadErr := loadAgentSession(cf.ResumeSession)
		if loadErr != nil {
			return fmt.Errorf("failed to resume session: %w", loadErr)
		}
		savedSess = loaded
		messages = loaded.Messages
		task := strings.Join(args, " ")
		if piped != "" {
			if task != "" {
				task += "\n\nPiped input:\n" + piped
			} else {
				task = piped
			}
		}
		if task != "" {
			messages = append(messages, ChatMessage{Role: "user", Content: task})
		}
		fmt.Fprintf(os.Stderr, "%sResumed session %s (%d messages)%s\n", ansiDim, savedSess.ID, len(messages), ansiReset)
	} else {
		var sysPrompt strings.Builder
		sysPrompt.WriteString("You are an autonomous terminal coding agent. Use the provided tools (list_dir, find_files, search_files, read_file, edit_file, write_file, execute_shell) to inspect, edit, and verify the user's task. Prefer list_dir, find_files, and search_files for discovery instead of execute_shell, read_file with start_line/end_line for large files, and edit_file over write_file when patching existing code. When finished, respond directly to the user with a clear summary without calling any tools.\n")
		if extra := loadCustomAgentPrompt(); extra != "" {
			sysPrompt.WriteString("\nADDITIONAL INSTRUCTIONS:\n" + extra + "\n")
		}

		task := strings.Join(args, " ")
		if piped != "" {
			if task != "" {
				task += "\n\nPiped input:\n" + piped
			} else {
				task = piped
			}
		}

		var userPrompt strings.Builder
		fmt.Fprintf(&userPrompt, "WORKING DIRECTORY: %s\nTASK:\n%s\n", cwd, task)
		if sess.Flags.AttachFiles != "" {
			userPrompt.WriteString("\nATTACHED FILES:\n")
			for rawFile := range strings.SplitSeq(sess.Flags.AttachFiles, ",") {
				f := strings.TrimSpace(rawFile)
				if f == "" {
					continue
				}
				data, readErr := os.ReadFile(f)
				if readErr != nil {
					fmt.Fprintf(os.Stderr, "Warning: could not attach %s: %v\n", f, readErr)
					continue
				}
				fmt.Fprintf(&userPrompt, "--- %s ---\n```\n%s\n```\n\n", f, truncateOutput(string(data), maxToolOutputChars))
			}
		}

		messages = []ChatMessage{
			{Role: "system", Content: sysPrompt.String()},
			{Role: "user", Content: userPrompt.String()},
		}
		savedSess = &SavedAgentSession{
			ID:        fmt.Sprintf("sess-%d", time.Now().Unix()),
			CreatedAt: time.Now(),
			CWD:       cwd,
			Provider:  sess.Endpoint.Name,
			Model:     sess.Model,
			Reasoning: sess.Reasoning,
			Messages:  messages,
		}
	}

	reasoningBadge := ""
	if sess.Reasoning != "" {
		reasoningBadge = fmt.Sprintf(" • reasoning:%s", sess.Reasoning)
	}
	if !cf.Quiet {
		fmt.Fprintf(os.Stderr, "\n%s╭──────────────────────────────────────────────────────────%s\n", ansiDim, ansiReset)
		fmt.Fprintf(os.Stderr, "%s│%s %s🤖 TermAI Agent%s  %s%s/%s%s%s\n", ansiDim, ansiReset, ansiBold, ansiReset, ansiCyan, sess.Endpoint.Name, sess.Model, reasoningBadge, ansiReset)
		fmt.Fprintf(os.Stderr, "%s│%s %s📁 %s  •  id:%s%s\n", ansiDim, ansiReset, ansiDim, cwd, savedSess.ID, ansiReset)
		fmt.Fprintf(os.Stderr, "%s╰──────────────────────────────────────────────────────────%s\n", ansiDim, ansiReset)
	}

	maxBudgetChars := defaultAgentContextChars
	if sess.ModelMaxCtx > 0 {
		maxBudgetChars = sess.ModelMaxCtx * 3
	}

	stepCap := defaultAgentMaxSteps
	if cf.MaxSteps > 0 {
		stepCap = cf.MaxSteps
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)

	var turnSignatures []string
	loopWarnings := 0

	for step := 1; ; step++ {
		if step > stepCap {
			fmt.Fprintf(os.Stderr, "\n%s⚠️  Reached step limit (%d).%s\n", ansiYellow, stepCap, ansiReset)
			if confirm("Continue for another 15 steps?", false) {
				stepCap += 15
			} else {
				savedSess.Messages = messages
				_ = saveAgentSession(savedSess)
				return nil
			}
		}

		// Compact bulky older tool outputs if approaching context budget.
		if estimateMessagesChars(messages) > maxBudgetChars {
			var before, after int
			messages, before, after = compactMessages(messages, maxBudgetChars)
			if after < before {
				fmt.Fprintf(os.Stderr, "%s🗜️  Compacted context: %d → %d chars%s\n", ansiDim, before, after, ansiReset)
			}
		}

		if !cf.Quiet {
			fmt.Fprintf(os.Stderr, "\n%s━━ Step %d ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━%s\n", ansiDim, step, ansiReset)
		}

		turnCtx, cancelTurn := context.WithCancel(context.Background())
		stopSigBridge := make(chan struct{})
		go func() {
			select {
			case <-sigCh:
				cancelTurn()
			case <-stopSigBridge:
			}
		}()

		stopSpin := startSpinner(fmt.Sprintf("Thinking (%s)", sess.Model))
		startedStream := false
		wasThinking := false
		reply, usage, err := streamAgentCompletion(
			turnCtx,
			messages,
			tools,
			sess.Model,
			sess.Reasoning,
			sess.Endpoint,
			func(chunk string) {
				if !startedStream {
					stopSpin()
					startedStream = true
				}
				if wasThinking {
					fmt.Fprint(os.Stderr, ansiReset+"\n\n")
					wasThinking = false
				}
				fmt.Print(chunk)
			},
			func(thinking string) {
				if cf.Quiet {
					return
				}
				if !startedStream {
					stopSpin()
					startedStream = true
				}
				if !wasThinking {
					fmt.Fprint(os.Stderr, ansiDim+"💭 ")
					wasThinking = true
				}
				fmt.Fprint(os.Stderr, thinking)
			},
		)
		stopSpin()
		if wasThinking {
			fmt.Fprint(os.Stderr, ansiReset+"\n")
		}
		if startedStream && strings.TrimSpace(reply.Content) != "" {
			fmt.Println()
		}
		close(stopSigBridge)
		cancelTurn()

		if err != nil {
			if errors.Is(err, context.Canceled) {
				fmt.Fprintf(os.Stderr, "\n%s⚠️  Turn interrupted by Ctrl-C.%s\n", ansiYellow, ansiReset)
			} else {
				savedSess.Messages = messages
				_ = saveAgentSession(savedSess)
				return fmt.Errorf("agent error: %w", err)
			}
		} else {
			if usage.PromptTokens > 0 || usage.CompletionTokens > 0 {
				savedSess.TotalPromptTokens += usage.PromptTokens
				savedSess.TotalCompletionTokens += usage.CompletionTokens
			} else {
				savedSess.TotalPromptTokens += estimateMessagesChars(messages) / 4
				savedSess.TotalCompletionTokens += len(reply.Content) / 4
			}
			if !cf.Quiet {
				fmt.Fprintf(os.Stderr, "%s[tokens: +%d/%d | session: %d in / %d out]%s\n",
					ansiDim, usage.PromptTokens, usage.CompletionTokens,
					savedSess.TotalPromptTokens, savedSess.TotalCompletionTokens, ansiReset)
			}

			historyMsg := ChatMessage{
				Role:      "assistant",
				Content:   reply.Content,
				ToolCalls: reply.ToolCalls,
			}
			messages = append(messages, historyMsg)
			savedSess.Messages = messages
			_ = saveAgentSession(savedSess)

			if len(reply.ToolCalls) > 0 {
				sig := turnToolSignature(reply.ToolCalls)
				turnSignatures = append(turnSignatures, sig)

				if detectLoopPattern(turnSignatures) {
					loopWarnings++
					fmt.Fprintf(os.Stderr, "\n%s⚠️  Loop guard triggered — forcing agent to change approach%s\n", ansiYellow, ansiReset)
					for _, tc := range reply.ToolCalls {
						messages = append(messages, ChatMessage{
							Role:       "tool",
							ToolCallID: tc.ID,
							Content:    "Loop detected: you are repeating the same tool calls without progress. Change approach or summarize your findings for the user.",
						})
					}
					if loopWarnings < 2 {
						continue
					}
					fmt.Fprintf(os.Stderr, "%s⚠️  Repeated loop detected — pausing for user input.%s\n", ansiYellow, ansiReset)
				} else {
					for _, tc := range reply.ToolCalls {
						toolCtx, cancelTool := context.WithCancel(context.Background())
						stopToolSig := make(chan struct{})
						go func() {
							select {
							case <-sigCh:
								cancelTool()
							case <-stopToolSig:
							}
						}()
						obs := executeAgentTool(toolCtx, cfg, tc, sess.Flags.AutoApprove, state)
						close(stopToolSig)
						cancelTool()

						messages = append(messages, ChatMessage{
							Role:       "tool",
							ToolCallID: tc.ID,
							Content:    obs,
						})
					}
					savedSess.Messages = messages
					_ = saveAgentSession(savedSess)
					continue
				}
			}
		}

		fmt.Fprintf(os.Stderr, "\n%s────────────────────────────────────────────────────────────%s\n", ansiDim, ansiReset)
		userFollowup, eof := promptInputEOF(ansiBold+"❯ Follow-up"+ansiReset+" (or Enter to finish, /compact)", "")
		if eof || userFollowup == "" || strings.ToLower(userFollowup) == "q" || strings.ToLower(userFollowup) == "exit" {
			savedSess.Messages = messages
			_ = saveAgentSession(savedSess)
			fmt.Fprintf(os.Stderr, "%s✓ Session complete (%s).%s\n", ansiGreen, savedSess.ID, ansiReset)
			return nil
		}
		if strings.EqualFold(userFollowup, "/compact") {
			var before, after int
			messages, before, after = compactMessages(messages, 0)
			fmt.Fprintf(os.Stderr, "%s🗜️  Compacted context: %d → %d chars%s\n", ansiDim, before, after, ansiReset)
			continue
		}
		turnSignatures = nil
		loopWarnings = 0
		messages = append(messages, ChatMessage{Role: "user", Content: userFollowup})
	}
}
