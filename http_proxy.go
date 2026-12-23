package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func executeViaHTTP(ctx context.Context, cfg pluginConfig, modelName string, rawBody []byte, stream bool) ([]byte, error) {
	// Ensure stream flag and model match executor request
	var bodyMap map[string]any
	if err := json.Unmarshal(rawBody, &bodyMap); err == nil {
		bodyMap["model"] = modelName
		bodyMap["stream"] = false
		if patched, err := json.Marshal(bodyMap); err == nil {
			rawBody = patched
		}
	}

	endpoint := strings.TrimRight(cfg.UpstreamURL, "/")
	if !strings.HasSuffix(endpoint, "/v1/chat/completions") {
		if strings.HasSuffix(endpoint, "/v1") {
			endpoint += "/chat/completions"
		} else {
			endpoint += "/v1/chat/completions"
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if cfg.UpstreamAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.UpstreamAPIKey)
	}

	client := &http.Client{Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &statusError{Code: "upstream_error", Msg: fmt.Sprintf("post %s: %v", endpoint, err), Status: 502}
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &statusError{Code: "upstream_error", Msg: err.Error(), Status: 502}
	}
	if resp.StatusCode >= 400 {
		return nil, &statusError{
			Code:   "upstream_http_error",
			Msg:    fmt.Sprintf("upstream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes))),
			Status: resp.StatusCode,
		}
	}

	if !stream {
		return okEnvelope(executorResponse{
			Payload: respBytes,
			Headers: http.Header{"Content-Type": []string{"application/json"}},
		})
	}

	// Convert non-stream completion JSON cleanly into OpenAI SSE chunks for CPA stream bridge
	var parsed struct {
		ID      string `json:"id"`
		Created int64  `json:"created"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || len(parsed.Choices) == 0 {
		return nil, &statusError{Code: "upstream_invalid_json", Msg: "unexpected upstream response", Status: 502}
	}
	cmplID := parsed.ID
	if cmplID == "" {
		cmplID = randomCompletionID()
	}
	created := parsed.Created
	if created == 0 {
		created = time.Now().Unix()
	}

	var chunks []executorStreamChunk
	pushDelta := func(delta map[string]any, finish any) {
		b, _ := json.Marshal(map[string]any{
			"id":      cmplID,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   modelName,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         delta,
				"finish_reason": finish,
			}},
		})
		chunks = append(chunks, executorStreamChunk{Payload: []byte("data: " + string(b) + "\n\n")})
	}

	pushDelta(map[string]any{"role": "assistant"}, nil)
	if parsed.Choices[0].Message.ReasoningContent != "" {
		pushDelta(map[string]any{"reasoning_content": parsed.Choices[0].Message.ReasoningContent}, nil)
	}
	pushDelta(map[string]any{"content": parsed.Choices[0].Message.Content}, nil)
	pushDelta(map[string]any{}, "stop")
	chunks = append(chunks, executorStreamChunk{Payload: []byte("data: [DONE]\n\n")})

	return okEnvelope(executorStreamResponse{
		Headers: http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
		Chunks:  chunks,
	})
}

func fetchQuotaViaHTTP(ctx context.Context, cfg pluginConfig) ([]byte, error) {
	base := strings.TrimRight(cfg.UpstreamURL, "/")
	base = strings.TrimSuffix(base, "/v1/chat/completions")
	base = strings.TrimSuffix(base, "/v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/playground/quota", nil)
	if err != nil {
		return nil, err
	}
	if cfg.UpstreamAPIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.UpstreamAPIKey)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}
