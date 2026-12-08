package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultSentinelAutoApproveThreshold = 0.15
	defaultSentinelWarnThreshold        = 0.35
	defaultSentinelBlockThreshold       = 0.75
	defaultReasoningEffort              = "medium"
)

var validReasoningEfforts = map[string]bool{
	"":        true,
	"none":    true,
	"minimal": true,
	"low":     true,
	"medium":  true,
	"high":    true,
	"xhigh":   true,
	"max":     true,
}

func validateReasoningEffort(val string) (string, error) {
	clean := strings.ToLower(strings.TrimSpace(val))
	if !validReasoningEfforts[clean] {
		return "", fmt.Errorf("invalid reasoning_effort %q (valid options: none, minimal, low, medium, high, xhigh, max)", val)
	}
	return clean, nil
}

func float64Ptr(v float64) *float64 { return &v }
func stringPtr(v string) *string    { return &v }

type SentinelConfig struct {
	Enabled              bool     `json:"enabled"`
	URL                  string   `json:"url"`
	SentinelDir          string   `json:"sentinel_dir,omitempty"`
	PythonBin            string   `json:"python_bin,omitempty"`
	AutoApproveThreshold *float64 `json:"auto_approve_threshold"`
	WarnThreshold        *float64 `json:"warn_threshold"`
	BlockThreshold       *float64 `json:"block_threshold"`
}

func (s *SentinelConfig) applyDefaults() {
	if s.AutoApproveThreshold == nil {
		s.AutoApproveThreshold = float64Ptr(defaultSentinelAutoApproveThreshold)
	}
	if s.WarnThreshold == nil {
		s.WarnThreshold = float64Ptr(defaultSentinelWarnThreshold)
	}
	if s.BlockThreshold == nil {
		s.BlockThreshold = float64Ptr(defaultSentinelBlockThreshold)
	}
}

func (s SentinelConfig) autoApproveThreshold() float64 {
	if s.AutoApproveThreshold != nil {
		return *s.AutoApproveThreshold
	}
	return defaultSentinelAutoApproveThreshold
}

func (s SentinelConfig) warnThreshold() float64 {
	if s.WarnThreshold != nil {
		return *s.WarnThreshold
	}
	return defaultSentinelWarnThreshold
}

func (s SentinelConfig) blockThreshold() float64 {
	if s.BlockThreshold != nil {
		return *s.BlockThreshold
	}
	return defaultSentinelBlockThreshold
}

type ProviderConfig struct {
	BaseURL         string  `json:"base_url"`
	FallbackURL     string  `json:"fallback_url,omitempty"`
	APIKeyEnv       string  `json:"api_key_env,omitempty"`
	DefaultModel    string  `json:"default_model,omitempty"`
	ReasoningEffort *string `json:"reasoning_effort,omitempty"`
}

type Config struct {
	ConfigPath       string                    `json:"-"`
	DefaultProvider  string                    `json:"default_provider,omitempty"`
	FallbackProvider string                    `json:"fallback_provider,omitempty"`
	ReasoningEffort  string                    `json:"reasoning_effort,omitempty"`
	Sentinel        SentinelConfig            `json:"sentinel,omitempty"`
	Providers       map[string]ProviderConfig `json:"providers,omitempty"`
	Models          Models                    `json:"models"`
	Prompts         Prompts                   `json:"prompts"`
}

type Models struct {
	Light string `json:"light"`
	Smart string `json:"smart"`
}

type Prompts struct {
	Explain string `json:"explain"`
	Query   string `json:"query"`
	Run     string `json:"run"`
	Edit    string `json:"edit"`
	Attach  string `json:"attach"`
}

func builtinProviders() map[string]ProviderConfig {
	return map[string]ProviderConfig{
		"lmstudio": {
			BaseURL: "http://127.0.0.1:1234",
		},
		"ollama": {
			BaseURL:      "http://127.0.0.1:11434",
			DefaultModel: "qwen2.5-coder:7b",
		},
		"litellm": {
			BaseURL:   "http://127.0.0.1:4000",
			APIKeyEnv: "LITELLM_API_KEY",
		},
		"openai": {
			BaseURL:      "https://api.openai.com",
			APIKeyEnv:    "OPENAI_API_KEY",
			DefaultModel: "gpt-6.1-terra",
		},
		"anthropic": {
			BaseURL:      "https://api.anthropic.com/v1",
			APIKeyEnv:    "ANTHROPIC_API_KEY",
			DefaultModel: "claude-sonnet-5-5",
		},
		"google": {
			BaseURL:      "https://generativelanguage.googleapis.com/v1beta/openai",
			APIKeyEnv:    "GEMINI_API_KEY",
			DefaultModel: "gemini-3.5-flash-lite",
		},
		"mistral": {
			BaseURL:      "https://api.mistral.ai",
			APIKeyEnv:    "MISTRAL_API_KEY",
			DefaultModel: "mistral-small-latest",
		},
		"openrouter": {
			BaseURL:      "https://openrouter.ai/api",
			APIKeyEnv:    "OPENROUTER_API_KEY",
			DefaultModel: "z-ai/glm-5.3-flash",
		},
		"deepseek": {
			BaseURL:      "https://api.deepseek.com",
			APIKeyEnv:    "DEEPSEEK_API_KEY",
			DefaultModel: "deepseek-flash",
		},
		"groq": {
			BaseURL:      "https://api.groq.com/openai/v1",
			APIKeyEnv:    "GROQ_API_KEY",
			DefaultModel: "openai/gpt-oss-120b",
		},
		"xai": {
			BaseURL:      "https://api.x.ai",
			APIKeyEnv:    "XAI_API_KEY",
			DefaultModel: "grok-4.3",
		},
	}
}

func defaultPrompts() Prompts {
	return Prompts{
		Explain: "Explain the output of command: {command}\n{prompt}",
		Query:   "{prompt_text}",
		Run:     "Write a single command to: {user_prompt}\nReturn exactly one command enclosed in code fences:",
		Edit:    "Edit the following code based on the instruction. Only return the updated file content as valid code blocks.\nInstruction: {instruction}\nContent: {content}",
		Attach:  "{query}\nAttached file content:\n{content}",
	}
}

func defaultConfig() *Config {
	return &Config{
		DefaultProvider: "lmstudio",
		ReasoningEffort: defaultReasoningEffort,
		Sentinel: SentinelConfig{
			Enabled:              true,
			URL:                  "http://127.0.0.1:8765/check",
			SentinelDir:          strings.TrimSpace(os.Getenv("TERMAI_SENTINEL_DIR")),
			AutoApproveThreshold: float64Ptr(defaultSentinelAutoApproveThreshold),
			WarnThreshold:        float64Ptr(defaultSentinelWarnThreshold),
			BlockThreshold:       float64Ptr(defaultSentinelBlockThreshold),
		},
		Providers: builtinProviders(),
		Models: Models{
			Light: "qwen2.5-coder-1.5b-instruct-mlx",
			Smart: "minicpm5-2b",
		},
		Prompts: defaultPrompts(),
	}
}

func getConfigPath(explicitPath string) string {
	if p := strings.TrimSpace(explicitPath); p != "" {
		return p
	}
	if envPath := strings.TrimSpace(os.Getenv("TERMAI_CONFIG")); envPath != "" {
		return envPath
	}
	if exe, err := os.Executable(); err == nil {
		exeConfig := filepath.Join(filepath.Dir(exe), "termai_config.json")
		if _, err := os.Stat(exeConfig); err == nil {
			return exeConfig
		}
		if realExe, err := filepath.EvalSymlinks(exe); err == nil && filepath.Dir(realExe) != filepath.Dir(exe) {
			realExeConfig := filepath.Join(filepath.Dir(realExe), "termai_config.json")
			if _, err := os.Stat(realExeConfig); err == nil {
				return realExeConfig
			}
		}
	}
	if cfgDir, err := os.UserConfigDir(); err == nil {
		return filepath.Join(cfgDir, "termai", "termai_config.json")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".config", "termai", "termai_config.json")
	}
	return filepath.Join(os.TempDir(), "termai", "termai_config.json")
}

func loadOrInitConfig(path string) (*Config, error) {
	absPath, absErr := filepath.Abs(path)
	if absErr != nil {
		absPath = path
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg := defaultConfig()
			cfg.ConfigPath = absPath
			_ = os.MkdirAll(filepath.Dir(path), 0o700)
			_ = saveConfig(path, cfg)
			return cfg, nil
		}
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	cfg.Sentinel.applyDefaults()
	cfg.FallbackProvider = strings.TrimSpace(cfg.FallbackProvider)
	effort, err := validateReasoningEffort(cfg.ReasoningEffort)
	if err != nil {
		return nil, err
	}
	cfg.ReasoningEffort = effort

	for name, p := range cfg.Providers {
		if p.ReasoningEffort != nil {
			pe, pErr := validateReasoningEffort(*p.ReasoningEffort)
			if pErr != nil {
				return nil, fmt.Errorf("provider %q: %w", name, pErr)
			}
			p.ReasoningEffort = stringPtr(pe)
			cfg.Providers[name] = p
		}
	}

	dp := defaultPrompts()
	if strings.TrimSpace(cfg.Prompts.Explain) == "" {
		cfg.Prompts.Explain = dp.Explain
	}
	if strings.TrimSpace(cfg.Prompts.Query) == "" {
		cfg.Prompts.Query = dp.Query
	}
	if strings.TrimSpace(cfg.Prompts.Run) == "" {
		cfg.Prompts.Run = dp.Run
	}
	if strings.TrimSpace(cfg.Prompts.Edit) == "" {
		cfg.Prompts.Edit = dp.Edit
	}
	if strings.TrimSpace(cfg.Prompts.Attach) == "" {
		cfg.Prompts.Attach = dp.Attach
	}
	if strings.TrimSpace(cfg.Models.Light) == "" {
		cfg.Models.Light = "qwen2.5-coder-1.5b-instruct-mlx"
	}
	if strings.TrimSpace(cfg.Models.Smart) == "" {
		cfg.Models.Smart = "minicpm5-2b"
	}

	cfg.ConfigPath = absPath
	return &cfg, nil
}

func saveConfig(path string, cfg *Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	output, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, output, 0o600)
}
