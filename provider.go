package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
)

const (
	nativeModelsEndpoint = "/api/v0/models"
	modelsEndpoint       = "/v1/models"
	envServerURL         = "TERMAI_SERVER_URL"
)

type ModelInfo struct {
	ID               string `json:"id"`
	Type             string `json:"type"`
	State            string `json:"state"`
	Quantization     string `json:"quantization"`
	MaxContextLength int    `json:"max_context_length"`
}

type Endpoint struct {
	Name            string
	BaseURL         string
	APIKey          string
	DefaultModel    string
	ReasoningEffort *string
}

func endpointURL(baseURL, suffix string) string {
	clean := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(clean, "/openai") || strings.HasSuffix(clean, "/v1") {
		suffix = strings.TrimPrefix(suffix, "/v1")
	}
	return clean + suffix
}

func allProvidersMap(cfg *Config) map[string]ProviderConfig {
	merged := builtinProviders()
	if cfg != nil {
		for k, v := range cfg.Providers {
			merged[strings.ToLower(k)] = v
		}
	}
	return merged
}

func canonicalProviderName(cfg *Config, name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	if cfg != nil {
		if _, exists := cfg.Providers[lower]; exists {
			return lower
		}
	}
	switch lower {
	case "claude":
		return "anthropic"
	case "gemini":
		return "google"
	default:
		return lower
	}
}

func supportsReasoningEffort(ep Endpoint) bool {
	u, err := url.Parse(ep.BaseURL)
	if err != nil {
		return true
	}
	return !strings.EqualFold(u.Hostname(), "api.anthropic.com")
}

func isLMStudioEndpoint(ep Endpoint) bool {
	if strings.EqualFold(ep.Name, "lmstudio") {
		return true
	}
	u, err := url.Parse(ep.BaseURL)
	if err != nil {
		return false
	}
	return u.Port() == "1234"
}

func sortedProviderNames(providers map[string]ProviderConfig) []string {
	names := make([]string, 0, len(providers))
	for k := range providers {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

func formatProviderStatus(p ProviderConfig, missingLabel string) string {
	if p.APIKeyEnv == "" {
		return ansiGreen + "local" + ansiReset
	}
	if strings.TrimSpace(os.Getenv(p.APIKeyEnv)) != "" {
		return fmt.Sprintf("%s%s set%s", ansiGreen, p.APIKeyEnv, ansiReset)
	}
	return fmt.Sprintf("%s%s %s%s", ansiYellow, missingLabel, p.APIKeyEnv, ansiReset)
}

func formatProviderModel(cfg *Config, p ProviderConfig) string {
	if m := strings.TrimSpace(p.DefaultModel); m != "" {
		return m
	}
	if cfg != nil {
		light := strings.TrimSpace(cfg.Models.Light)
		smart := strings.TrimSpace(cfg.Models.Smart)
		if light != "" && smart != "" && light != smart {
			return fmt.Sprintf("light:%s / smart:%s", light, smart)
		}
		if light != "" {
			return light
		}
		if smart != "" {
			return smart
		}
	}
	return "auto"
}

func printProviders(cfg *Config) {
	providers := allProvidersMap(cfg)
	names := sortedProviderNames(providers)

	defaultName := canonicalProviderName(cfg, cfg.DefaultProvider)
	if defaultName == "" {
		defaultName = "lmstudio"
	}

	fmt.Fprintln(os.Stderr, "Available providers:")
	for _, name := range names {
		p := providers[name]
		marker := "  "
		if name == defaultName {
			marker = "➤ "
		}
		fmt.Fprintf(os.Stderr, "  %s%-12s %s (%s)\n", marker, name, formatProviderModel(cfg, p), formatProviderStatus(p, "needs"))
	}
}

func interactiveSelectProvider(cfg *Config) string {
	providers := allProvidersMap(cfg)
	names := sortedProviderNames(providers)

	defaultName := canonicalProviderName(cfg, cfg.DefaultProvider)
	if defaultName == "" {
		defaultName = "lmstudio"
	}

	fmt.Fprintln(os.Stderr, "\nSelect provider:")
	for idx, name := range names {
		p := providers[name]
		marker := "  "
		if name == defaultName {
			marker = "➤ "
		}
		fmt.Fprintf(os.Stderr, "  %d. %s%-12s [%s] (%s)\n", idx+1, marker, name, formatProviderStatus(p, "missing"), formatProviderModel(cfg, p))
	}

	for {
		choice, eof := promptInputEOF(fmt.Sprintf("Enter number (1-%d or Enter for %s)", len(names), defaultName), "")
		if eof || choice == "" {
			return defaultName
		}
		idx, err := parseChoice(choice)
		if err != nil || idx < 1 || idx > len(names) {
			fmt.Fprintf(os.Stderr, "Please enter a number between 1 and %d\n", len(names))
			continue
		}
		return names[idx-1]
	}
}

func adHocAPIKey(rawURL string) string {
	if k := strings.TrimSpace(os.Getenv("TERMAI_API_KEY")); k != "" {
		return k
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme == "https" || host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	}
	return ""
}

func resolveEndpoint(cfg *Config, cf CommonFlags) (Endpoint, error) {
	if envURL := strings.TrimSpace(os.Getenv(envServerURL)); envURL != "" && cf.Provider == "" && !cf.InteractiveProvider {
		cleanURL := strings.TrimRight(envURL, "/")
		return Endpoint{
			Name:    "env",
			BaseURL: cleanURL,
			APIKey:  adHocAPIKey(cleanURL),
		}, nil
	}

	name := strings.TrimSpace(cf.Provider)
	if cf.InteractiveProvider {
		name = interactiveSelectProvider(cfg)
	}
	if name == "" {
		name = cfg.DefaultProvider
	}
	if name == "" {
		name = "lmstudio"
	}

	providers := allProvidersMap(cfg)
	canonical := canonicalProviderName(cfg, name)
	p, ok := providers[canonical]
	if !ok {
		if strings.HasPrefix(name, "http://") || strings.HasPrefix(name, "https://") {
			cleanURL := strings.TrimRight(name, "/")
			return Endpoint{
				Name:    name,
				BaseURL: cleanURL,
				APIKey:  adHocAPIKey(cleanURL),
			}, nil
		}
		fmt.Fprintf(os.Stderr, "Unknown provider %q.\n", name)
		printProviders(cfg)
		return Endpoint{}, fmt.Errorf("invalid provider %q", name)
	}
	name = canonical

	apiKey := ""
	if p.APIKeyEnv != "" {
		apiKey = strings.TrimSpace(os.Getenv(p.APIKeyEnv))
		if apiKey == "" {
			return Endpoint{}, fmt.Errorf("provider %q requires environment variable %s to be set", name, p.APIKeyEnv)
		}
	}

	baseURL := strings.TrimRight(p.BaseURL, "/")
	if p.FallbackURL != "" && !serverReachable(baseURL, apiKey) && serverReachable(p.FallbackURL, apiKey) {
		baseURL = strings.TrimRight(p.FallbackURL, "/")
	}

	return Endpoint{
		Name:            name,
		BaseURL:         baseURL,
		APIKey:          apiKey,
		DefaultModel:    p.DefaultModel,
		ReasoningEffort: p.ReasoningEffort,
	}, nil
}

func resolveEndpointWithFallback(cfg *Config, cf CommonFlags) (Endpoint, error) {
	ep, err := resolveEndpoint(cfg, cf)
	if err == nil && serverReachable(ep.BaseURL, ep.APIKey) {
		return ep, nil
	}
	if err != nil && strings.HasPrefix(err.Error(), "invalid provider") {
		return Endpoint{}, err
	}

	primaryErr := err
	if primaryErr == nil {
		primaryErr = fmt.Errorf("provider %q (%s) is not reachable", ep.Name, ep.BaseURL)
	}

	lastErr := primaryErr
	usingDefault := cf.Provider == "" && !cf.InteractiveProvider && strings.TrimSpace(os.Getenv(envServerURL)) == ""
	if usingDefault && cfg != nil {
		fbName := canonicalProviderName(cfg, cfg.FallbackProvider)
		if fbName != "" && !strings.EqualFold(fbName, ep.Name) {
			if !cf.Quiet {
				fmt.Fprintf(os.Stderr, "%s⚠️  %v — falling back to %q%s\n", ansiYellow, primaryErr, fbName, ansiReset)
			}
			fbEP, fbErr := resolveEndpoint(cfg, CommonFlags{Provider: fbName})
			if fbErr == nil && serverReachable(fbEP.BaseURL, fbEP.APIKey) {
				return fbEP, nil
			}
			if fbErr == nil {
				fbErr = fmt.Errorf("fallback provider %q (%s) is not reachable", fbEP.Name, fbEP.BaseURL)
			}
			lastErr = fmt.Errorf("%v; %v", primaryErr, fbErr)
		}
	}

	if !canPromptInteractively(cf) {
		return Endpoint{}, lastErr
	}

	fmt.Fprintf(os.Stderr, "%s⚠️  %v%s\n", ansiYellow, lastErr, ansiReset)
	for {
		if !confirm("Would you like to choose another provider?", false) {
			return Endpoint{}, lastErr
		}
		chosen := interactiveSelectProvider(cfg)
		chosenEP, chosenErr := resolveEndpoint(cfg, CommonFlags{Provider: chosen})
		if chosenErr != nil {
			fmt.Fprintf(os.Stderr, "%s⚠️  %v%s\n", ansiYellow, chosenErr, ansiReset)
			lastErr = chosenErr
			continue
		}
		if serverReachable(chosenEP.BaseURL, chosenEP.APIKey) {
			return chosenEP, nil
		}
		lastErr = fmt.Errorf("provider %q (%s) is not reachable", chosenEP.Name, chosenEP.BaseURL)
		fmt.Fprintf(os.Stderr, "%s⚠️  %v%s\n", ansiYellow, lastErr, ansiReset)
	}
}

func serverReachable(baseURL, apiKey string) bool {
	req, err := newAuthRequest(context.Background(), "GET", endpointURL(baseURL, modelsEndpoint), nil, apiKey)
	if err != nil {
		return false
	}
	if u, uErr := url.Parse(baseURL); uErr == nil && strings.EqualFold(u.Hostname(), "api.anthropic.com") {
		req.Header.Set("anthropic-version", "2023-06-01")
	}
	resp, err := probeHTTPClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func getAvailableModels(ep Endpoint) []ModelInfo {
	if isLMStudioEndpoint(ep) {
		if req, err := newAuthRequest(context.Background(), "GET", ep.BaseURL+nativeModelsEndpoint, nil, ep.APIKey); err == nil {
			if resp, err := metaHTTPClient.Do(req); err == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					var payload struct {
						Data []ModelInfo `json:"data"`
					}
					if err := json.NewDecoder(resp.Body).Decode(&payload); err == nil && len(payload.Data) > 0 {
						filtered := make([]ModelInfo, 0, len(payload.Data))
						for _, m := range payload.Data {
							if m.ID == "" || m.Type == "embeddings" || strings.Contains(strings.ToLower(m.ID), "embedding") {
								continue
							}
							filtered = append(filtered, m)
						}
						sort.SliceStable(filtered, func(i, j int) bool {
							return filtered[i].State == "loaded" && filtered[j].State != "loaded"
						})
						return filtered
					}
				}
			}
		}
	}

	req, err := newAuthRequest(context.Background(), "GET", endpointURL(ep.BaseURL, modelsEndpoint), nil, ep.APIKey)
	if err != nil {
		return nil
	}
	if u, uErr := url.Parse(ep.BaseURL); uErr == nil && strings.EqualFold(u.Hostname(), "api.anthropic.com") {
		req.Header.Set("anthropic-version", "2023-06-01")
	}

	resp, err := metaHTTPClient.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not fetch models from %s: %v\n", ep.Name, err)
		return nil
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "Warning: %s returned status %d when listing models\n", ep.Name, resp.StatusCode)
		return nil
	}

	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return nil
	}

	models := make([]ModelInfo, 0, len(payload.Data))
	for _, m := range payload.Data {
		lower := strings.ToLower(m.ID)
		if m.ID == "" || strings.Contains(lower, "embedding") || strings.Contains(lower, "embed") ||
			strings.Contains(lower, "voxtral") || strings.Contains(lower, "whisper") || strings.Contains(lower, "tts") {
			continue
		}
		models = append(models, ModelInfo{ID: m.ID})
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models
}

func promptReasoningEffort(current string) string {
	hint := "none/minimal/low/medium/high/xhigh/max or Enter to skip"
	if current != "" {
		hint = fmt.Sprintf("none/minimal/low/medium/high/xhigh/max or Enter for %s", current)
	}
	for {
		val, eof := promptInputEOF(fmt.Sprintf("Reasoning effort (%s)", hint), current)
		if eof {
			return current
		}
		clean, err := validateReasoningEffort(val)
		if err == nil {
			return clean
		}
		fmt.Fprintln(os.Stderr, "Valid options: none, minimal, low, medium, high, xhigh, max (or Enter to skip)")
	}
}

func resolveModel(cfg *Config, cfgModel string, ep Endpoint, cf CommonFlags) (string, string, int, error) {
	reasoning := strings.TrimSpace(cf.ReasoningEffort)
	if reasoning == "" {
		if ep.ReasoningEffort != nil {
			reasoning = strings.TrimSpace(*ep.ReasoningEffort)
		} else if cfg != nil {
			reasoning = strings.TrimSpace(cfg.ReasoningEffort)
		}
	}
	var err error
	reasoning, err = validateReasoningEffort(reasoning)
	if err != nil {
		return "", "", 0, err
	}
	if !supportsReasoningEffort(ep) {
		reasoning = ""
	}

	if cf.ModelOverride != "" {
		return cf.ModelOverride, reasoning, 0, nil
	}

	preferred := cfgModel
	if ep.DefaultModel != "" {
		preferred = ep.DefaultModel
	}

	if !cf.InteractiveModel && preferred != "" {
		return preferred, reasoning, 0, nil
	}

	models := getAvailableModels(ep)
	if len(models) == 0 {
		if preferred != "" {
			return preferred, reasoning, 0, nil
		}
		return "", reasoning, 0, fmt.Errorf("no chat models found on provider %q", ep.Name)
	}

	if cf.InteractiveModel {
		chosenModel, maxCtx := interactiveSelectModel(models, preferred, ep.Name)
		if cf.ReasoningEffort == "" && supportsReasoningEffort(ep) {
			reasoning = promptReasoningEffort(reasoning)
		}
		return chosenModel, reasoning, maxCtx, nil
	}

	for _, m := range models {
		if m.ID == preferred {
			return m.ID, reasoning, m.MaxContextLength, nil
		}
	}

	fallback := models[0].ID
	if preferred != "" {
		fmt.Fprintf(os.Stderr, "Warning: model %q not found on %s. Using %q.\n", preferred, ep.Name, fallback)
	}
	return fallback, reasoning, models[0].MaxContextLength, nil
}

func interactiveSelectModel(models []ModelInfo, currentModel, label string) (string, int) {
	filtered := models
	if len(models) > 25 {
		filter, _ := promptInputEOF(fmt.Sprintf("%d models available on %s — filter text (or Enter to list all)", len(models), label), "")
		if filter != "" {
			var subset []ModelInfo
			q := strings.ToLower(filter)
			for _, m := range models {
				if strings.Contains(strings.ToLower(m.ID), q) {
					subset = append(subset, m)
				}
			}
			if len(subset) > 0 {
				filtered = subset
			} else {
				fmt.Fprintln(os.Stderr, "No matches for filter, showing full list.")
			}
		}
	}

	hasCurrent := false
	fmt.Fprintf(os.Stderr, "\nSelect %s model:\n", label)
	for idx, m := range filtered {
		marker := "  "
		if m.ID == currentModel {
			marker = "➤ "
			hasCurrent = true
		}

		var badges []string
		if m.State == "loaded" {
			badges = append(badges, ansiGreen+"LOADED"+ansiReset)
		}
		if m.Quantization != "" {
			badges = append(badges, m.Quantization)
		}
		if m.MaxContextLength > 0 {
			badges = append(badges, fmt.Sprintf("%dk ctx", m.MaxContextLength/1024))
		}

		meta := ""
		if len(badges) > 0 {
			meta = fmt.Sprintf(" [%s]", strings.Join(badges, " | "))
		}
		fmt.Fprintf(os.Stderr, "  %d. %s%s%s\n", idx+1, marker, m.ID, meta)
	}

	defaultModel := filtered[0].ID
	defaultMaxCtx := filtered[0].MaxContextLength
	defaultHint := ""
	if hasCurrent {
		defaultModel = currentModel
		for _, m := range filtered {
			if m.ID == currentModel {
				defaultMaxCtx = m.MaxContextLength
				break
			}
		}
		defaultHint = " or Enter for default"
	} else if len(filtered) > 0 {
		defaultHint = " or Enter for first"
	}

	for {
		choice, eof := promptInputEOF(fmt.Sprintf("Enter number (1-%d%s)", len(filtered), defaultHint), "")
		if eof || choice == "" {
			return defaultModel, defaultMaxCtx
		}
		idx, err := parseChoice(choice)
		if err != nil || idx < 1 || idx > len(filtered) {
			fmt.Fprintf(os.Stderr, "Please enter a number between 1 and %d\n", len(filtered))
			continue
		}
		return filtered[idx-1].ID, filtered[idx-1].MaxContextLength
	}
}
