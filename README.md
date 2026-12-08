# termai

A fast, zero-dependency Go CLI for terminal AI workflows — from quick questions, command explanations, shell command generation, and file edits to a Sentinel-guarded autonomous coding agent.

## Features

- **Zero third-party Go dependencies** — built purely on the Go 1.24 standard library.
- **11 built-in providers + ad-hoc URLs** — works with local servers (`lmstudio`, `ollama`, `litellm`) and cloud APIs (`openai`, `anthropic`/`claude`, `google`/`gemini`, `mistral`, `openrouter`, `deepseek`, `groq`, `xai`), plus any OpenAI-compatible URL. Supports automatic `fallback_provider` failover and interactive provider re-selection in TTY sessions when an endpoint is unreachable.
- **Flags anywhere** — pass `-p`, `-m`, `-r`, `-y`, `-q`, `--config`, etc. before, between, or after the subcommand and arguments (use `--` to stop flag parsing).
- **Per-provider `reasoning_effort`** — supports `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, and `max` globally or per provider (automatically omitted for `api.anthropic.com` or when set to `""`).
- **Unix-pipe friendly** — banners, spinners, diffs, thinking tokens, and prompts go to `stderr`; model output goes to `stdout`. Respects `NO_COLOR` and `-q` / `--quiet` / `--raw`.
- **Autonomous coding agent** — streams responses, supports `Ctrl-C` turn interruption, session persistence (`--resume`), context compaction (`/compact`), token telemetry, loop detection, and 7 built-in tools.
- **Security-first guardrails** — integrates with **AgentSentinel** for risk scoring & auto-booting, enforces canonical/symlink-resolved sensitive-path blocking, workspace & `.git` boundary checks, shell API-key scrubbing, and project-local `agent_prompt.txt` confirmation.

---

## Installation & Building

**Prerequisites:** Go 1.24+

**Optional (recommended):** AgentSentinel ([Repository](https://github.com/Autcoder/AgentSentinel))

### Clone & build

First clone the repository locally:

```bash
git clone https://github.com/Autcoder/termai.git && cd termai
```

Then compile the program for your machine:

```bash
# Standard build
go build -o termai .

# Stripped release build (smaller binary)
go build -ldflags="-s -w" -o termai .
```

### Accessibility

**Normal Folder (Recommended):**

Add it as an alias into your shell config:

```bash
alias termai='~/path/to/termai'
```

That way, you can easily just paste your termai_config.json right next to the binary.

**Into the system bin folder:**

You can optionally install it onto your `PATH`:

```bash
cp termai /usr/local/bin/termai
# or ~/bin/termai, ~/.local/bin/termai, etc.
```

Just make sure to set the TERMAI_CONFIG environment variable, in order for the binary to find your config.

**Testing:**

Run the unit test suite

```bash
go vet ./...
go test -v ./...
```

---

## Quick Start & Commands

```text
Usage: termai [flags] <command> [flags] [arguments]
```

| Command                      | Description                                                       |
| :--------------------------- | :---------------------------------------------------------------- |
| `explain <command> [prompt]` | Explain a command and its output (supports piped `stdin`)         |
| `query <text>`               | Ask a free-form question (supports piped `stdin`)                 |
| `run <task description>`     | Ask the model for a shell command, confirm, and run it            |
| `edit <file> <instruction>`  | Edit a file with unified diff preview and confirmation            |
| `attach <file> <query>`      | Attach a file's contents to a query                               |
| `agent <task>`               | Run the autonomous coding agent (supports piped `stdin`)          |
| `set-model [flags]`          | Configure default `light`/`smart` models and `reasoning_effort`   |
| `providers`                  | List built-in & configured providers and API key status           |
| `doctor`                     | Inspect config, active endpoint reachability, and Sentinel health |
| `completion <bash\|zsh>`     | Output shell completion script                                    |
| `help [command]`             | Show general or command-specific help                             |

### Common Flags

Flags can be placed **before, between, or after** the subcommand and positional arguments:

| Flag                            | Description                                                                  |
| :------------------------------ | :--------------------------------------------------------------------------- |
| `-p`, `--provider [name\|url]`  | Select provider (omit value for interactive picker)                          |
| `-ip`, `--interactive-provider` | Interactively pick a provider                                                |
| `-m`, `--model [model-id]`      | Select model (omit value for interactive picker)                             |
| `-im`, `--interactive-model`    | Interactively pick a model                                                   |
| `-r`, `--reasoning <effort>`    | Reasoning effort: `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max` |
| `-f`, `--files <f1,f2>`         | Pre-attach comma-separated files into `agent` context                        |
| `-y`                            | Auto-approve low-risk actions                                                |
| `-q`, `--quiet`, `--raw`        | Suppress banners/thinking; raw output on `stdout`                            |
| `--resume [last\|id]`           | Resume a saved `agent` session (defaults to `last`)                          |
| `--max-steps <N>`               | Maximum `agent` steps before pausing (default `30`)                          |
| `--config <path>`               | Explicit config file path (or set `TERMAI_CONFIG`)                           |
| `--`                            | Stop flag parsing (pass remaining flags to target command)                   |

### Examples

```bash
# Interactive provider + model selection before the subcommand
termai -p -m run "rename all .zip files in this folder to .osk"

# Pipe git diff into query with a specific provider & reasoning effort
git diff | termai -p openrouter -r low query "summarize these changes"

# Explain a command that itself uses flags
termai explain -- git commit -m "fix"

# Edit a file using the smart model
termai edit main.go "add graceful shutdown handling"

# Run the autonomous agent with pre-attached context or piped test failures
termai agent -f config.go,provider.go "add validation for timeout values"
go test ./... 2>&1 | termai agent "diagnose and fix the failing test"

# Resume the most recent agent session
termai agent --resume
```

---

## Supported Providers

| Provider     | Aliases  | Default Base URL                                          | API Key Env Var      | Default Model                   |
| :----------- | :------- | :-------------------------------------------------------- | :------------------- | :------------------------------ |
| `lmstudio`   | —        | `http://127.0.0.1:1234`                                   | _(local)_            | _(uses `models.light`/`smart`)_ |
| `ollama`     | —        | `http://127.0.0.1:11434`                                  | _(local)_            | `qwen2.5-coder:7b`              |
| `litellm`    | —        | `http://127.0.0.1:4000`                                   | `LITELLM_API_KEY`    | _(uses `models.light`/`smart`)_ |
| `openai`     | —        | `https://api.openai.com`                                  | `OPENAI_API_KEY`     | `gpt-6.1-terra`                 |
| `anthropic`  | `claude` | `https://api.anthropic.com/v1`                            | `ANTHROPIC_API_KEY`  | `claude-sonnet-5-5`             |
| `google`     | `gemini` | `https://generativelanguage.googleapis.com/v1beta/openai` | `GEMINI_API_KEY`     | `gemini-3.5-flash-lite`         |
| `mistral`    | —        | `https://api.mistral.ai`                                  | `MISTRAL_API_KEY`    | `mistral-small-latest`          |
| `openrouter` | —        | `https://openrouter.ai/api`                               | `OPENROUTER_API_KEY` | `z-ai/glm-5.3-flash`            |
| `deepseek`   | —        | `https://api.deepseek.com`                                | `DEEPSEEK_API_KEY`   | `deepseek-flash`                |
| `groq`       | —        | `https://api.groq.com/openai/v1`                          | `GROQ_API_KEY`       | `openai/gpt-oss-120b`           |
| `xai`        | —        | `https://api.x.ai`                                        | `XAI_API_KEY`        | `grok-4.3`                      |

- **Ad-hoc endpoints:** Pass any OpenAI-compatible URL with `-p https://...` or set `TERMAI_SERVER_URL`. For ad-hoc endpoints, `TERMAI_API_KEY` is used if set, or `OPENAI_API_KEY` when targeting `https://` or loopback hosts (`127.0.0.1`, `localhost`, `::1`).
- **Anthropic compatibility:** `reasoning_effort` is automatically omitted when targeting `api.anthropic.com`, and `anthropic-version: 2023-06-01` is sent when listing `/models`.
- **LM Studio fallback & model listing:** Supports `fallback_url` in provider config and probes LM Studio's `/api/v0/models` endpoint to show loaded state, quantization, and context length.

---

## Configuration (`termai_config.json`)

### Config Lookup Precedence

For security, `termai` **never** auto-loads `./termai_config.json` from the current working directory. It checks in this order:

1. `--config <path>` CLI flag
2. `TERMAI_CONFIG` environment variable
3. `termai_config.json` next to the `termai` binary (including symlink-resolved binary path)
4. User config directory (`os.UserConfigDir()/termai/termai_config.json`, e.g. `~/Library/Application Support/termai/termai_config.json` on macOS or `~/.config/termai/termai_config.json` on Linux)

If no config file exists at the resolved location, `termai` initializes one with defaults (`0600` file permissions).

### Example `termai_config.json`

```json
{
  "default_provider": "lmstudio",
  "fallback_provider": "openrouter",
  "reasoning_effort": "medium",
  "sentinel": {
    "enabled": true,
    "url": "http://127.0.0.1:8765/check",
    "sentinel_dir": "$HOME/AgentSentinel",
    "auto_approve_threshold": 0.15,
    "warn_threshold": 0.35,
    "block_threshold": 0.75
  },
  "providers": {
    "lmstudio": {
      "base_url": "http://127.0.0.1:1234",
      "fallback_url": "http://10.18.177.55:1234"
    },
    "openrouter": {
      "base_url": "https://openrouter.ai/api",
      "api_key_env": "OPENROUTER_API_KEY",
      "default_model": "z-ai/glm-5.3-flash",
      "reasoning_effort": "low"
    },
    "google": {
      "base_url": "https://generativelanguage.googleapis.com/v1beta/openai",
      "api_key_env": "GEMTERM",
      "default_model": "models/gemini-4-hydrogen"
    }
  },
  "models": {
    "light": "qwen2.5-coder-1.5b-instruct-mlx",
    "smart": "minicpm5-2b"
  },
  "prompts": {
    "explain": "Explain the output of command: {command}\n{prompt}",
    "query": "{prompt_text}",
    "run": "Write a single command to: {user_prompt}\nReturn exactly one command enclosed in code fences:",
    "edit": "Edit the following code based on the instruction. Only return the updated file content as valid code blocks.\nInstruction: {instruction}\nContent: {content}",
    "attach": "{query}\nAttached file content:\n{content}"
  }
}
```

### Reasoning Effort Precedence

1. CLI `-r <effort>` / `--reasoning <effort>`
2. Provider-specific `providers.<name>.reasoning_effort` (set `"reasoning_effort": ""` on a provider to omit it on requests even when a global default is set)
3. Global `reasoning_effort`

### Configuring via `set-model`

```bash
# Set global models and global reasoning effort (works offline)
termai set-model --light qwen2.5-coder-1.5b-instruct-mlx --smart qwen2.5-coder-32b -r medium

# Set per-provider reasoning effort without changing the global default
termai set-model -p openrouter -r low

# Interactive setup against a provider
termai set-model -i -p lmstudio
```

---

## Autonomous Agent & Guardrails

### Built-in Agent Tools

| Tool            | Purpose                                                                                   |
| :-------------- | :---------------------------------------------------------------------------------------- |
| `list_dir`      | Read-only directory tree listing (skips `.git`, `node_modules`, `.venv`, sensitive files) |
| `find_files`    | Glob-based file search                                                                    |
| `search_files`  | Text/regex content search with `file:line:text` output                                    |
| `read_file`     | Read full files or 1-indexed line ranges (`start_line`, `end_line`)                       |
| `edit_file`     | Unique exact-snippet replacement with unified diff preview                                |
| `write_file`    | Create or overwrite files with diff/content preview                                       |
| `execute_shell` | Run shell commands with a 120s timeout and process-group cleanup                          |

### Interactive Controls & Session Features

- **Approvals:** Prompts support `[y]es / [n]o / [a]lways (session) / [f]eedback` (or `f: <message>` / `n: <message>` to steer the agent on rejection).
- **Interrupts:** Pressing `Ctrl-C` cancels the active LLM turn or shell command and returns to the `❯ Follow-up` prompt without losing session state.
- **Sessions & Context:** Sessions auto-save to `os.UserCacheDir()/termai/sessions/` and can be resumed with `termai agent --resume`. Context is automatically compacted when approaching the model budget, or manually via `/compact` at the follow-up prompt.
- **Loop Guard & Telemetry:** Prints per-step/session token counts and interrupts repeated or alternating tool-call loops.

### Security Guardrails

- **AgentSentinel Integration:** Optionally scores `shell`, `read_file`, `write_file`, and `edit_file` calls against a local Sentinel server, auto-booting it if configured (`sentinel_dir` supports `$HOME` and `~/` expansion; `TERMAI_SENTINEL_DIR` is also supported).
  - `score < auto_approve_threshold` → auto-approved (set `auto_approve_threshold: 0` in config to disable auto-approval)
  - `score >= warn_threshold` → forces manual confirmation
  - `score >= block_threshold` → blocked
  - If Sentinel is offline, `smartConfirm` and `read_file` fail safe to manual confirmation.
- **Path & Boundary Protection:** Resolves symlinks and canonical paths to block access to `.env*` secrets (while allowing `.env.example`/`.sample`/`.template`/`.dist`), SSH/AWS/GPG/kube/keychain credentials, private keys, the active `termai_config.json`, and `sentinel_dir`. Writes outside the workspace or into `.git/hooks/` / `.git/config` always require manual approval.
- **Environment Scrubbing:** `execute_shell` strips known provider and API key environment variables from child processes.
- **Project-local `agent_prompt.txt`:** Prompts for explicit user confirmation with a content preview before loading a project-local `./agent_prompt.txt`.

---

## Shell Completions & Diagnostics

```bash
# Zsh (add to ~/.zshrc)
source <(termai completion zsh)

# Bash (add to ~/.bashrc)
source <(termai completion bash)

# Check config, active endpoint reachability, API keys, and Sentinel status
termai doctor
```

## AI Usage Disclaimer

This program was originally written by myself in python. As python is quite a bad language for always available scripts, I used AI to port and stabilize and improve it in go.
