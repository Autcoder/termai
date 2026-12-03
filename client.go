package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

const chatEndpoint = "/v1/chat/completions"

var (
	sharedTransport = &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 120 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	probeHTTPClient    = &http.Client{Timeout: 2 * time.Second, Transport: sharedTransport}
	metaHTTPClient     = &http.Client{Timeout: 8 * time.Second, Transport: sharedTransport}
	sentinelHTTPClient = &http.Client{Timeout: 2 * time.Second, Transport: sharedTransport}
	streamHTTPClient   = &http.Client{Timeout: 0, Transport: sharedTransport}
)

type ToolCall struct {
	ID           string          `json:"id"`
	Type         string          `json:"type"`
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
	Function     struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type ChatMessage struct {
	Role             string     `json:"role"`
	Content          string     `json:"content"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
}

type UsageStats struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

func newAuthRequest(ctx context.Context, method, rawURL string, body io.Reader, apiKey string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	return req, nil
}

func buildChatPayload(messages []ChatMessage, tools []map[string]any, model, reasoningEffort string, ep Endpoint, stream bool) map[string]any {
	payload := map[string]any{
		"model":    model,
		"messages": messages,
		"stream":   stream,
	}
	if len(tools) > 0 {
		payload["tools"] = tools
	}
	if eff := strings.TrimSpace(reasoningEffort); eff != "" && supportsReasoningEffort(ep) {
		payload["reasoning_effort"] = eff
	}
	return payload
}

type sseErrorEnvelope struct {
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

func checkSSEError(line string) error {
	var errEnv sseErrorEnvelope
	if json.Unmarshal([]byte(line), &errEnv) == nil && errEnv.Error != nil && errEnv.Error.Message != "" {
		return fmt.Errorf("API error: %s", errEnv.Error.Message)
	}
	return nil
}

func parseSSEDataLine(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, ":") ||
		strings.HasPrefix(trimmed, "event:") ||
		strings.HasPrefix(trimmed, "id:") ||
		strings.HasPrefix(trimmed, "retry:") {
		return "", false
	}
	if strings.HasPrefix(trimmed, "data:") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
	}
	return trimmed, trimmed != ""
}

func streamChat(ctx context.Context, messages []ChatMessage, model, reasoningEffort string, ep Endpoint, onContent func(string), onReasoning func(string)) (UsageStats, error) {
	var usage UsageStats
	payload := buildChatPayload(messages, nil, model, reasoningEffort, ep, true)
	body, err := json.Marshal(payload)
	if err != nil {
		return usage, err
	}

	req, err := newAuthRequest(ctx, "POST", endpointURL(ep.BaseURL, chatEndpoint), bytes.NewReader(body), ep.APIKey)
	if err != nil {
		return usage, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := streamHTTPClient.Do(req)
	if err != nil {
		return usage, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(resp.Body)
		return usage, fmt.Errorf("%s returned %d: %s", ep.Name, resp.StatusCode, strings.TrimSpace(string(data)))
	}

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "application/json") {
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return usage, err
		}
		var single struct {
			Choices []struct {
				Message struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
				} `json:"message"`
			} `json:"choices"`
			Usage UsageStats `json:"usage"`
		}
		if err := json.Unmarshal(raw, &single); err != nil {
			return usage, err
		}
		if len(single.Choices) > 0 {
			m := single.Choices[0].Message
			thinking := m.ReasoningContent
			if thinking == "" {
				thinking = m.Reasoning
			}
			if thinking != "" && onReasoning != nil {
				onReasoning(thinking)
			}
			if m.Content != "" && onContent != nil {
				onContent(m.Content)
			}
		}
		return single.Usage, nil
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line, ok := parseSSEDataLine(scanner.Text())
		if !ok {
			continue
		}
		if line == "[DONE]" {
			break
		}
		if apiErr := checkSSEError(line); apiErr != nil {
			return usage, apiErr
		}
		var event struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					Text             string `json:"text"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
				} `json:"delta"`
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
			Usage *UsageStats `json:"usage"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		if event.Usage != nil && (event.Usage.TotalTokens > 0 || event.Usage.PromptTokens > 0 || event.Usage.CompletionTokens > 0) {
			usage = *event.Usage
		}
		for _, choice := range event.Choices {
			thinking := choice.Delta.ReasoningContent
			if thinking == "" {
				thinking = choice.Delta.Reasoning
			}
			if thinking != "" && onReasoning != nil {
				onReasoning(thinking)
			}
			chunk := choice.Delta.Content
			if chunk == "" {
				chunk = choice.Delta.Text
			}
			if chunk == "" {
				chunk = choice.Message.Content
			}
			if chunk != "" && onContent != nil {
				onContent(chunk)
			}
		}
	}
	return usage, scanner.Err()
}

func streamWithThinking(ctx context.Context, prompt, model, reasoningEffort string, ep Endpoint, quiet bool) (string, UsageStats, error) {
	var contentBuf strings.Builder
	wasThinking := false
	var onReasoning func(string)
	if !quiet {
		onReasoning = func(thinking string) {
			if !wasThinking {
				fmt.Fprint(os.Stderr, ansiDim)
				wasThinking = true
			}
			fmt.Fprint(os.Stderr, thinking)
		}
	}
	usage, err := streamChat(
		ctx,
		[]ChatMessage{{Role: "user", Content: prompt}},
		model,
		reasoningEffort,
		ep,
		func(chunk string) {
			if wasThinking {
				fmt.Fprint(os.Stderr, ansiReset+"\n\n")
				wasThinking = false
			}
			fmt.Print(chunk)
			contentBuf.WriteString(chunk)
		},
		onReasoning,
	)
	if wasThinking {
		fmt.Fprint(os.Stderr, ansiReset)
	}
	return contentBuf.String(), usage, err
}

func streamAgentCompletion(ctx context.Context, messages []ChatMessage, tools []map[string]any, model, reasoningEffort string, ep Endpoint, onContent func(string), onReasoning func(string)) (ChatMessage, UsageStats, error) {
	var usage UsageStats
	payload := buildChatPayload(messages, tools, model, reasoningEffort, ep, true)
	body, err := json.Marshal(payload)
	if err != nil {
		return ChatMessage{}, usage, err
	}

	req, err := newAuthRequest(ctx, "POST", endpointURL(ep.BaseURL, chatEndpoint), bytes.NewReader(body), ep.APIKey)
	if err != nil {
		return ChatMessage{}, usage, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := streamHTTPClient.Do(req)
	if err != nil {
		return ChatMessage{}, usage, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		rawResp, _ := io.ReadAll(resp.Body)
		return ChatMessage{}, usage, fmt.Errorf("%s returned %d: %s", ep.Name, resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}

	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "application/json") {
		rawResp, err := io.ReadAll(resp.Body)
		if err != nil {
			return ChatMessage{}, usage, err
		}
		var parsed struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Message      struct {
					Role             string     `json:"role"`
					Content          string     `json:"content"`
					ReasoningContent string     `json:"reasoning_content"`
					Reasoning        string     `json:"reasoning"`
					ToolCalls        []ToolCall `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
			Usage UsageStats `json:"usage"`
		}
		if err := json.Unmarshal(rawResp, &parsed); err != nil {
			return ChatMessage{}, usage, err
		}
		if len(parsed.Choices) == 0 {
			return ChatMessage{}, usage, fmt.Errorf("empty choices from %s", ep.Name)
		}
		m := parsed.Choices[0].Message
		thinking := m.ReasoningContent
		if thinking == "" {
			thinking = m.Reasoning
		}
		if thinking != "" && onReasoning != nil {
			onReasoning(thinking)
		}
		if m.Content != "" && onContent != nil {
			onContent(m.Content)
		}
		if parsed.Choices[0].FinishReason == "length" {
			fmt.Fprintln(os.Stderr, ansiYellow+"Warning: model output truncated due to max token length"+ansiReset)
		}
		return ChatMessage{
			Role:             "assistant",
			Content:          m.Content,
			ReasoningContent: thinking,
			ToolCalls:        m.ToolCalls,
		}, parsed.Usage, nil
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	var contentBuf strings.Builder
	var reasoningBuf strings.Builder
	type toolCallAcc struct {
		ID           string
		Type         string
		ExtraContent json.RawMessage
		Name         strings.Builder
		Arguments    strings.Builder
	}
	var toolAccs []*toolCallAcc
	finishReason := ""

	for scanner.Scan() {
		line, ok := parseSSEDataLine(scanner.Text())
		if !ok {
			continue
		}
		if line == "[DONE]" {
			break
		}
		if apiErr := checkSSEError(line); apiErr != nil {
			return ChatMessage{}, usage, apiErr
		}

		var event struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string `json:"content"`
					Text             string `json:"text"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
					ToolCalls        []struct {
						Index        int             `json:"index"`
						ID           string          `json:"id"`
						Type         string          `json:"type"`
						ExtraContent json.RawMessage `json:"extra_content"`
						Function     struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				Message struct {
					Content   string     `json:"content"`
					ToolCalls []ToolCall `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
			Usage *UsageStats `json:"usage"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		if event.Usage != nil && (event.Usage.TotalTokens > 0 || event.Usage.PromptTokens > 0 || event.Usage.CompletionTokens > 0) {
			usage = *event.Usage
		}
		for _, choice := range event.Choices {
			if choice.FinishReason != "" {
				finishReason = choice.FinishReason
			}
			thinking := choice.Delta.ReasoningContent
			if thinking == "" {
				thinking = choice.Delta.Reasoning
			}
			if thinking != "" {
				reasoningBuf.WriteString(thinking)
				if onReasoning != nil {
					onReasoning(thinking)
				}
			}

			chunk := choice.Delta.Content
			if chunk == "" {
				chunk = choice.Delta.Text
			}
			if chunk == "" {
				chunk = choice.Message.Content
			}
			if chunk != "" {
				contentBuf.WriteString(chunk)
				if onContent != nil {
					onContent(chunk)
				}
			}

			for _, tcDelta := range choice.Delta.ToolCalls {
				idx := tcDelta.Index
				if idx < 0 {
					idx = 0
				}
				for len(toolAccs) <= idx {
					toolAccs = append(toolAccs, &toolCallAcc{Type: "function"})
				}
				acc := toolAccs[idx]
				if tcDelta.ID != "" {
					acc.ID = tcDelta.ID
				}
				if tcDelta.Type != "" {
					acc.Type = tcDelta.Type
				}
				if len(tcDelta.ExtraContent) > 0 {
					acc.ExtraContent = tcDelta.ExtraContent
				}
				if tcDelta.Function.Name != "" {
					acc.Name.WriteString(tcDelta.Function.Name)
				}
				if tcDelta.Function.Arguments != "" {
					acc.Arguments.WriteString(tcDelta.Function.Arguments)
				}
			}
			if len(choice.Delta.ToolCalls) == 0 && len(choice.Message.ToolCalls) > 0 {
				for i, tc := range choice.Message.ToolCalls {
					for len(toolAccs) <= i {
						toolAccs = append(toolAccs, &toolCallAcc{Type: "function"})
					}
					acc := toolAccs[i]
					if tc.ID != "" {
						acc.ID = tc.ID
					}
					if tc.Type != "" {
						acc.Type = tc.Type
					}
					if len(tc.ExtraContent) > 0 {
						acc.ExtraContent = tc.ExtraContent
					}
					acc.Name.WriteString(tc.Function.Name)
					acc.Arguments.WriteString(tc.Function.Arguments)
				}
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return ChatMessage{}, usage, err
	}
	if finishReason == "length" {
		fmt.Fprintln(os.Stderr, ansiYellow+"Warning: model output truncated due to max token length"+ansiReset)
	}

	var toolCalls []ToolCall
	for i, acc := range toolAccs {
		name := acc.Name.String()
		if name == "" && acc.Arguments.Len() == 0 {
			continue
		}
		id := acc.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", i+1)
		}
		typ := acc.Type
		if typ == "" {
			typ = "function"
		}
		var tc ToolCall
		tc.ID = id
		tc.Type = typ
		tc.ExtraContent = acc.ExtraContent
		tc.Function.Name = name
		tc.Function.Arguments = acc.Arguments.String()
		toolCalls = append(toolCalls, tc)
	}

	return ChatMessage{
		Role:             "assistant",
		Content:          contentBuf.String(),
		ReasoningContent: reasoningBuf.String(),
		ToolCalls:        toolCalls,
	}, usage, nil
}
