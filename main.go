package main

import (
	"errors"
	"fmt"
	"os"
)

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return fmt.Sprintf("exited with status %d", e.code)
}

func main() {
	explicitConfig, restArgs, err := extractConfigFlag(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	configPath := getConfigPath(explicitConfig)
	config, err := loadOrInitConfig(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load config: %v\n", err)
		os.Exit(1)
	}

	command, cf, args, helpRequested, err := parseCLI(config, restArgs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n\n", err)
		printUsage()
		os.Exit(1)
	}
	initTerminalStyling(cf.Quiet)

	if helpRequested {
		if command == "" || command == "help" {
			printUsage()
		} else {
			printCommandUsage(command)
		}
		os.Exit(0)
	}

	if command == "" {
		printUsage()
		os.Exit(0)
	}

	var cmdErr error
	switch command {
	case "explain":
		cmdErr = cmdExplain(config, cf, args)
	case "query":
		cmdErr = cmdQuery(config, cf, args)
	case "run":
		cmdErr = cmdRun(config, cf, args)
	case "edit":
		cmdErr = cmdEdit(config, cf, args)
	case "attach":
		cmdErr = cmdAttach(config, cf, args)
	case "agent":
		cmdErr = cmdAgent(config, cf, args)
	case "set-model":
		cmdErr = cmdSetModel(config, configPath, cf, args)
	case "providers":
		printProviders(config)
	case "doctor":
		cmdErr = cmdDoctor(config, cf, configPath)
	case "completion":
		cmdErr = cmdCompletion(args)
	case "help":
		if len(args) > 0 {
			printCommandUsage(args[0])
		} else {
			printUsage()
		}
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", command)
		printUsage()
		os.Exit(1)
	}

	if cmdErr != nil {
		var ee *exitError
		if errors.As(cmdErr, &ee) {
			if ee.err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", ee.err)
			}
			os.Exit(ee.code)
		}
		fmt.Fprintf(os.Stderr, "Error: %v\n", cmdErr)
		os.Exit(1)
	}
}

func printCommandUsage(cmd string) {
	switch cmd {
	case "explain":
		fmt.Println("Usage: termai explain [flags] <command> [prompt]")
	case "query":
		fmt.Println("Usage: termai query [flags] <text>")
	case "run":
		fmt.Println("Usage: termai run [flags] <task description>")
	case "edit":
		fmt.Println("Usage: termai edit [flags] <file> <instruction>")
	case "attach":
		fmt.Println("Usage: termai attach [flags] <file> <query>")
	case "agent":
		fmt.Println("Usage: termai agent [flags] <task>")
		fmt.Println("  --resume [last|id]   Resume a previous agent session")
		fmt.Println("  --max-steps <N>      Maximum autonomous steps before pausing (default 30)")
	case "set-model":
		fmt.Println("Usage: termai set-model [--light <id>] [--smart <id>] [-r <effort>] [-i]")
	case "doctor":
		fmt.Println("Usage: termai doctor [-p provider]")
	case "completion":
		fmt.Println("Usage: termai completion <bash|zsh>")
	default:
		printUsage()
	}
}

func printUsage() {
	fmt.Println("Usage: termai [flags] <command> [flags] [arguments]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  explain <command> [prompt]      Explain a command and its output")
	fmt.Println("  query <text>                    Ask a free-form question (supports stdin pipes)")
	fmt.Println("  run <task description>          Ask the model for a shell command")
	fmt.Println("  edit <file> <instruction>       Edit a file based on instruction")
	fmt.Println("  attach <file> <query>           Attach a file to a query")
	fmt.Println("  agent <task>                    Run autonomous coding agent (Sentinel-guarded)")
	fmt.Println("  providers                       List available providers & API key status")
	fmt.Println("  set-model [flags]               Set default AI models and reasoning effort")
	fmt.Println("  doctor                          Check config, provider reachability, and Sentinel")
	fmt.Println("  completion <bash|zsh>           Output shell completion script")
	fmt.Println("  help [command]                  Show this help message")
	fmt.Println()
	fmt.Println("Flags (usable before, between, or after arguments; use -- to stop flag parsing):")
	fmt.Println("  -p,  --provider [name|url]      Pick provider (omit name to choose interactively)")
	fmt.Println("  -ip, --interactive-provider     Interactively pick a provider")
	fmt.Println("  -m,  --model [model-id]         Pick model (omit ID to choose interactively)")
	fmt.Println("  -im, --interactive-model        Interactively pick a model")
	fmt.Println("  -r,  --reasoning <effort>       Reasoning effort (none/minimal/low/medium/high/xhigh/max)")
	fmt.Println("  -f,  --files <f1,f2>            Pre-attach files into agent context")
	fmt.Println("  -y                              Auto-approve low-risk actions")
	fmt.Println("  -q,  --quiet, --raw             Suppress banners/thinking; raw output on stdout")
	fmt.Println("  --resume [last|id]              Resume a saved agent session")
	fmt.Println("  --max-steps <N>                 Max steps per run for agent (default 30)")
	fmt.Println("  --config <path>                 Explicit config path (or set TERMAI_CONFIG)")
}
