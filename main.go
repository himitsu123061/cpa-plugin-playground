package main

/*
#include <stdint.h>
#include <stdlib.h>

typedef struct {
	void* ptr;
	size_t len;
} cliproxy_buffer;

typedef int (*cliproxy_host_call_fn)(void*, const char*, const uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_host_free_fn)(void*, size_t);

typedef struct {
	uint32_t abi_version;
	void* host_ctx;
	cliproxy_host_call_fn call;
	cliproxy_host_free_fn free_buffer;
} cliproxy_host_api;

typedef int (*cliproxy_plugin_call_fn)(char*, uint8_t*, size_t, cliproxy_buffer*);
typedef void (*cliproxy_plugin_free_fn)(void*, size_t);
typedef void (*cliproxy_plugin_shutdown_fn)(void);

typedef struct {
	uint32_t abi_version;
	cliproxy_plugin_call_fn call;
	cliproxy_plugin_free_fn free_buffer;
	cliproxy_plugin_shutdown_fn shutdown;
} cliproxy_plugin_api;

extern int cliproxyPluginCall(char*, uint8_t*, size_t, cliproxy_buffer*);
extern void cliproxyPluginFree(void*, size_t);
extern void cliproxyPluginShutdown(void);

static const cliproxy_host_api* stored_host;

static void store_host_api(const cliproxy_host_api* host) {
	stored_host = host;
}

static int call_host_api(const char* method, const uint8_t* request, size_t request_len, cliproxy_buffer* response) {
	if (stored_host == NULL || stored_host->call == NULL) {
		return 1;
	}
	return stored_host->call(stored_host->host_ctx, method, request, request_len, response);
}

static void free_host_buffer(void* ptr, size_t len) {
	if (stored_host != NULL && stored_host->free_buffer != NULL && ptr != NULL) {
		stored_host->free_buffer(ptr, len);
	}
}
*/
import "C"

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"gopkg.in/yaml.v3"
)

//go:embed webui.html
var webUIHTML string

const (
	abiVersion       uint32 = 1
	schemaVersion    uint32 = 1
	pluginIdentifier        = "playground"
)

var pluginVersion = "2.2.0"

// ---------------------------------------------------------------------------
// Wire envelopes & CPA plugin ABI structs
// ---------------------------------------------------------------------------

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

type envelopeError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"http_status,omitempty"`
}

type statusError struct {
	Code   string
	Msg    string
	Status int
}

func (e *statusError) Error() string   { return e.Msg }
func (e *statusError) StatusCode() int { return e.Status }

type lifecycleRequest struct {
	ConfigYAML []byte `json:"config_yaml"`
}

type configField struct {
	Name        string   `json:"Name"`
	Type        string   `json:"Type"`
	EnumValues  []string `json:"EnumValues,omitempty"`
	Description string   `json:"Description,omitempty"`
}

type pluginMetadata struct {
	Name             string        `json:"Name"`
	Version          string        `json:"Version"`
	Author           string        `json:"Author"`
	GitHubRepository string        `json:"GitHubRepository"`
	Logo             string        `json:"Logo,omitempty"`
	ConfigFields     []configField `json:"ConfigFields"`
}

type pluginCapabilities struct {
	ModelRegistrar        bool     `json:"model_registrar"`
	ModelProvider         bool     `json:"model_provider"`
	ModelRouter           bool     `json:"model_router"`
	Executor              bool     `json:"executor"`
	ExecutorModelScope    string   `json:"executor_model_scope"`
	ExecutorInputFormats  []string `json:"executor_input_formats"`
	ExecutorOutputFormats []string `json:"executor_output_formats"`
	ManagementAPI         bool     `json:"management_api"`
}

type registerResponse struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginMetadata     `json:"metadata"`
	Capabilities  pluginCapabilities `json:"capabilities"`
}

type modelInfo struct {
	ID                         string   `json:"ID"`
	Object                     string   `json:"Object"`
	OwnedBy                    string   `json:"OwnedBy"`
	DisplayName                string   `json:"DisplayName"`
	SupportedGenerationMethods []string `json:"SupportedGenerationMethods"`
	ContextLength              int      `json:"ContextLength"`
	MaxCompletionTokens        int      `json:"MaxCompletionTokens"`
	UserDefined                bool     `json:"UserDefined"`
}

type modelRegistrationResponse struct {
	Provider string      `json:"Provider"`
	Models   []modelInfo `json:"Models"`
}

type modelRouteRequest struct {
	PluginID       string `json:"PluginID"`
	SourceFormat   string `json:"SourceFormat"`
	RequestedModel string `json:"RequestedModel"`
	Stream         bool   `json:"Stream"`
}

type modelRouteResponse struct {
	Handled    bool   `json:"Handled"`
	TargetKind string `json:"TargetKind,omitempty"`
	Target     string `json:"Target,omitempty"`
	Reason     string `json:"Reason,omitempty"`
}

type executorRequest struct {
	AuthID          string              `json:"AuthID"`
	AuthProvider    string              `json:"AuthProvider"`
	Model           string              `json:"Model"`
	Format          string              `json:"Format"`
	Stream          bool                `json:"Stream"`
	Headers         http.Header         `json:"Headers"`
	Query           map[string][]string `json:"Query"`
	OriginalRequest []byte              `json:"OriginalRequest"`
	SourceFormat    string              `json:"SourceFormat"`
	Payload         []byte              `json:"Payload"`
}

type executorResponse struct {
	Payload  []byte         `json:"Payload"`
	Headers  http.Header    `json:"Headers,omitempty"`
	Metadata map[string]any `json:"Metadata,omitempty"`
}

type executorStreamChunk struct {
	Payload []byte `json:"Payload"`
}

type executorStreamResponse struct {
	Headers http.Header           `json:"headers,omitempty"`
	Chunks  []executorStreamChunk `json:"chunks"`
}

type managementRoute struct {
	Method      string `json:"Method"`
	Path        string `json:"Path"`
	Description string `json:"Description,omitempty"`
}

type resourceRoute struct {
	Path        string `json:"Path"`
	Menu        string `json:"Menu"`
	Description string `json:"Description,omitempty"`
}

type managementRegisterResponse struct {
	Routes    []managementRoute `json:"routes"`
	Resources []resourceRoute   `json:"resources,omitempty"`
}

type managementHandleRequest struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Headers http.Header         `json:"headers"`
	Query   map[string][]string `json:"query"`
	Body    []byte              `json:"body"`
}

type managementHandleResponse struct {
	StatusCode int         `json:"status_code"`
	Headers    http.Header `json:"headers,omitempty"`
	Body       []byte      `json:"body,omitempty"`
}

// ---------------------------------------------------------------------------
// Plugin configuration
// ---------------------------------------------------------------------------

type pluginConfig struct {
	Enabled           bool   `yaml:"enabled"`
	Mode              string `yaml:"mode"`               // "direct" (default), "cdp", or "http"
	ProxyURL          string `yaml:"proxy_url"`          // optional default HTTP/SOCKS5 proxy for direct HTTP mode
	CDPURL            string `yaml:"cdp_url"`            // default: http://127.0.0.1:9222 (used in cdp mode)
	UpstreamURL       string `yaml:"upstream_url"`       // default: http://127.0.0.1:8765 (used in http mode)
	UpstreamAPIKey    string `yaml:"upstream_api_key"`   // optional Bearer key for http mode
	AutoGameFraming   bool   `yaml:"auto_game_framing"`  // default: true
	AutoRetryRefusal  bool   `yaml:"auto_retry_refusal"` // default: true
	ReuseSingleGameID bool   `yaml:"reuse_single_game_id"`
	TimeoutSeconds    int    `yaml:"timeout_seconds"` // default: 180
}

var currentConfig atomic.Value

func defaultPluginConfig() pluginConfig {
	return pluginConfig{
		Enabled:          true,
		Mode:             "direct",
		CDPURL:           "http://127.0.0.1:9222",
		UpstreamURL:      "http://127.0.0.1:8765",
		AutoGameFraming:  true,
		AutoRetryRefusal: true,
		TimeoutSeconds:   180,
	}
}

func loadedConfig() pluginConfig {
	if raw := currentConfig.Load(); raw != nil {
		if cfg, ok := raw.(pluginConfig); ok {
			return cfg
		}
	}
	return defaultPluginConfig()
}

func configureFromRaw(request []byte) error {
	cfg := defaultPluginConfig()
	if len(request) > 0 {
		var req lifecycleRequest
		if err := json.Unmarshal(request, &req); err == nil && len(req.ConfigYAML) > 0 {
			if err := yaml.Unmarshal(req.ConfigYAML, &cfg); err != nil {
				return fmt.Errorf("parse config_yaml: %w", err)
			}
		}
	}
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if cfg.Mode != "direct" && cfg.Mode != "cdp" && cfg.Mode != "http" {
		cfg.Mode = "direct"
	}
	cfg.ProxyURL = strings.TrimSpace(cfg.ProxyURL)
	cfg.CDPURL = strings.TrimRight(strings.TrimSpace(cfg.CDPURL), "/")
	if cfg.CDPURL == "" {
		cfg.CDPURL = "http://127.0.0.1:9222"
	}
	cfg.UpstreamURL = strings.TrimRight(strings.TrimSpace(cfg.UpstreamURL), "/")
	if cfg.UpstreamURL == "" {
		cfg.UpstreamURL = "http://127.0.0.1:8765"
	}
	if cfg.TimeoutSeconds <= 0 {
		cfg.TimeoutSeconds = 180
	}
	currentConfig.Store(cfg)
	return nil
}

// ---------------------------------------------------------------------------
// C ABI Exports
// ---------------------------------------------------------------------------

func main() {}

//export cliproxy_plugin_init
func cliproxy_plugin_init(host *C.cliproxy_host_api, plugin *C.cliproxy_plugin_api) C.int {
	if plugin == nil {
		return 1
	}
	C.store_host_api(host)
	plugin.abi_version = C.uint32_t(abiVersion)
	plugin.call = C.cliproxy_plugin_call_fn(C.cliproxyPluginCall)
	plugin.free_buffer = C.cliproxy_plugin_free_fn(C.cliproxyPluginFree)
	plugin.shutdown = C.cliproxy_plugin_shutdown_fn(C.cliproxyPluginShutdown)
	currentConfig.Store(defaultPluginConfig())
	_ = globalSyncBridge.EnsureStarted()
	return 0
}

//export cliproxyPluginCall
func cliproxyPluginCall(method *C.char, request *C.uint8_t, requestLen C.size_t, response *C.cliproxy_buffer) C.int {
	if response != nil {
		response.ptr = nil
		response.len = 0
	}
	if method == nil {
		writeResponse(response, errorEnvelope("invalid_method", "method is required", 400))
		return 1
	}
	var reqBytes []byte
	if request != nil && requestLen > 0 {
		reqBytes = C.GoBytes(unsafe.Pointer(request), C.int(requestLen))
	}
	raw, err := handleMethod(C.GoString(method), reqBytes)
	if err != nil {
		code := "plugin_error"
		status := 500
		var se *statusError
		if errors.As(err, &se) {
			if se.Code != "" {
				code = se.Code
			}
			if se.Status > 0 {
				status = se.Status
			}
		}
		writeResponse(response, errorEnvelope(code, err.Error(), status))
		return 1
	}
	writeResponse(response, raw)
	return 0
}

//export cliproxyPluginFree
func cliproxyPluginFree(ptr unsafe.Pointer, _ C.size_t) {
	if ptr != nil {
		C.free(ptr)
	}
}

//export cliproxyPluginShutdown
func cliproxyPluginShutdown() {
	globalSyncBridge.Stop()
	globalEngine.Reset()
	globalBoqEngine.Reset()
}

// ---------------------------------------------------------------------------
// Method Dispatch
// ---------------------------------------------------------------------------

func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case "plugin.register", "plugin.reconfigure":
		if err := configureFromRaw(request); err != nil {
			return nil, &statusError{Code: "invalid_config", Msg: err.Error(), Status: 400}
		}
		_ = globalSyncBridge.EnsureStarted()
		return okEnvelope(buildRegistration())
	case "plugin.shutdown":
		globalSyncBridge.Stop()
		globalEngine.Reset()
		globalBoqEngine.Reset()
		return okEnvelope(map[string]bool{"ok": true})
	case "model.register", "model.static":
		return okEnvelope(buildModelList())
	case "model.for_auth":
		return okEnvelope(buildModelList())
	case "model.route":
		return handleModelRoute(request)
	case "executor.identifier":
		return okEnvelope(map[string]string{"identifier": pluginIdentifier})
	case "executor.execute":
		return handleExecute(request, false)
	case "executor.execute_stream":
		return handleExecute(request, true)
	case "executor.count_tokens":
		return okEnvelope(executorResponse{
			Payload: []byte(`{"total_tokens":0}`),
			Headers: http.Header{"Content-Type": []string{"application/json"}},
		})
	case "management.register":
		return okEnvelope(managementRegisterResponse{
			Routes: []managementRoute{
				{Method: "GET", Path: "/v0/management/plugins/playground/status", Description: "Show Playground bridge status, config, extension info, and accounts."},
				{Method: "GET", Path: "/v0/management/plugins/playground/extension/info", Description: "Show local Chrome 1-Click Sync extension bridge status and export directory."},
				{Method: "POST", Path: "/v0/management/plugins/playground/extension/export-local", Description: "Generate or update the unpacked Chrome MV3 sync extension locally and optionally open its folder."},
				{Method: "GET", Path: "/v0/management/plugins/playground/extension/download", Description: "Download the pre-configured Chrome MV3 sync extension as a ZIP archive."},
				{Method: "GET", Path: "/v0/management/plugins/playground/quota", Description: "Query live Google Playground weekly quota usage."},
				{Method: "GET", Path: "/v0/management/plugins/playground/accounts", Description: "List configured Playground accounts (cookies masked)."},
				{Method: "POST", Path: "/v0/management/plugins/playground/open-default-browser", Description: "Open https://playground.google/create?engine=playground in OS default browser."},
				{Method: "POST", Path: "/v0/management/plugins/playground/accounts/import-cookie", Description: "Import and verify Google cookies (cURL/Header/JSON/StorageState/Netscape/Token)."},
				{Method: "POST", Path: "/v0/management/plugins/playground/accounts/login-browser", Description: "Launch isolated Chrome window to sign in to Google Playground (legacy CDP)."},
				{Method: "POST", Path: "/v0/management/plugins/playground/accounts/relaunch", Description: "Relaunch a managed persistent Chrome profile window (legacy CDP)."},
				{Method: "POST", Path: "/v0/management/plugins/playground/accounts/add", Description: "Add an existing Chrome CDP URL manually (legacy CDP)."},
				{Method: "POST", Path: "/v0/management/plugins/playground/accounts/refresh", Description: "Probe login status and weekly quota for accounts."},
				{Method: "POST", Path: "/v0/management/plugins/playground/accounts/toggle", Description: "Enable or disable a Playground account."},
				{Method: "POST", Path: "/v0/management/plugins/playground/accounts/delete", Description: "Remove a Playground account."},
				{Method: "POST", Path: "/v0/management/plugins/playground/test-chat", Description: "Run a quick end-to-end Playground model test."},
			},
			Resources: []resourceRoute{
				{
					Path:        "/panel",
					Menu:        "Google Playground",
					Description: "Google Playground 纯 HTTP 协议直连、默认 Chrome 一键同步扩展、多账号轮询与实时周配额面板",
				},
			},
		})
	case "management.handle":
		return handleManagement(request)
	default:
		return nil, &statusError{Code: "unknown_method", Msg: "unknown method: " + method, Status: 404}
	}
}

func buildRegistration() registerResponse {
	return registerResponse{
		SchemaVersion: schemaVersion,
		Metadata: pluginMetadata{
			Name:             "Google Playground Provider",
			Version:          pluginVersion,
			Author:           "himitsu123061",
			GitHubRepository: "https://github.com/himitsu123061/cpa-plugin-playground",
			ConfigFields: []configField{
				{
					Name:        "mode",
					Type:        "enum",
					EnumValues:  []string{"direct", "cdp", "http"},
					Description: "Execution mode: 'direct' (default) uses pure Go HTTP batchexecute with imported cookies (no browser needed); 'cdp' connects to Chrome CDP; 'http' forwards to an upstream playground2api server.",
				},
				{
					Name:        "proxy_url",
					Type:        "string",
					Description: "Optional default HTTP/SOCKS5 proxy URL for direct HTTP mode (e.g. http://127.0.0.1:7890).",
				},
				{
					Name:        "cdp_url",
					Type:        "string",
					Description: "Chrome remote debugging URL for legacy cdp mode (default: http://127.0.0.1:9222).",
				},
				{
					Name:        "upstream_url",
					Type:        "string",
					Description: "Upstream playground2api base URL for http mode (default: http://127.0.0.1:8765).",
				},
				{
					Name:        "upstream_api_key",
					Type:        "string",
					Description: "Optional Bearer API key when using http mode.",
				},
				{
					Name:        "auto_game_framing",
					Type:        "boolean",
					Description: "Wrap general prompts in adaptive 2D-game/Visual-Novel framing to avoid Playground domain refusals (default: true).",
				},
				{
					Name:        "auto_retry_refusal",
					Type:        "boolean",
					Description: "Automatically detect 2D-game guardrail refusals and 'flagged as potentially unsafe' processing errors, and silently retry with clean de-risked framing (default: true).",
				},
				{
					Name:        "reuse_single_game_id",
					Type:        "boolean",
					Description: "Reuse one shared Playground draft gameId across unrelated chats (default: false).",
				},
				{
					Name:        "timeout_seconds",
					Type:        "number",
					Description: "Per-request timeout in seconds (default: 180).",
				},
			},
		},
		Capabilities: pluginCapabilities{
			ModelRegistrar:        true,
			ModelProvider:         true,
			ModelRouter:           true,
			Executor:              true,
			ExecutorModelScope:    "static",
			ExecutorInputFormats:  []string{"chat-completions"},
			ExecutorOutputFormats: []string{"chat-completions"},
			ManagementAPI:         true,
		},
	}
}

func buildModelList() modelRegistrationResponse {
	return modelRegistrationResponse{
		Provider: pluginIdentifier,
		Models: []modelInfo{
			{
				ID:                         "playground-helium",
				Object:                     "model",
				OwnedBy:                    pluginIdentifier,
				DisplayName:                "Playground Helium (1M)",
				SupportedGenerationMethods: []string{"chat"},
				ContextLength:              1000000,
				MaxCompletionTokens:        65536,
				UserDefined:                true,
			},
			{
				ID:                         "playground-neon",
				Object:                     "model",
				OwnedBy:                    pluginIdentifier,
				DisplayName:                "Playground Neon (1M)",
				SupportedGenerationMethods: []string{"chat"},
				ContextLength:              1000000,
				MaxCompletionTokens:        65536,
				UserDefined:                true,
			},
		},
	}
}

func resolveModelEnum(model string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "playground-helium", "helium", "gemini-helium", "playground-flash", "gemini-flash", "flash":
		return 1, true
	case "playground-pro", "gemini-pro", "pro":
		return 2, true
	case "playground-neon", "neon", "gemini-4-neon", "playground-argon", "gemini-4-argon", "argon":
		return 3, true
	default:
		return 0, false
	}
}

func handleModelRoute(request []byte) ([]byte, error) {
	cfg := loadedConfig()
	if !cfg.Enabled {
		return okEnvelope(modelRouteResponse{Handled: false})
	}
	var req modelRouteRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return okEnvelope(modelRouteResponse{Handled: false})
	}
	if _, ok := resolveModelEnum(req.RequestedModel); !ok {
		return okEnvelope(modelRouteResponse{Handled: false})
	}
	return okEnvelope(modelRouteResponse{
		Handled:    true,
		TargetKind: "self",
		Reason:     "matched_playground_model",
	})
}

func handleExecute(request []byte, stream bool) ([]byte, error) {
	var req executorRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, &statusError{Code: "invalid_request", Msg: "decode executor request: " + err.Error(), Status: 400}
	}

	rawBody := req.Payload
	if len(rawBody) == 0 {
		rawBody = req.OriginalRequest
	}
	if len(rawBody) == 0 {
		return nil, &statusError{Code: "invalid_request", Msg: "empty request payload", Status: 400}
	}

	cfg := loadedConfig()
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()

	modelName := strings.TrimSpace(req.Model)
	if modelName == "" {
		var probe struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(rawBody, &probe)
		modelName = strings.TrimSpace(probe.Model)
	}
	if modelName == "" {
		modelName = "playground-helium"
	}

	if cfg.Mode == "http" {
		return executeViaHTTP(ctx, cfg, modelName, rawBody, stream)
	}
	return executeUnified(ctx, cfg, modelName, rawBody, stream)
}

func dispatchChatUnified(ctx context.Context, cfg pluginConfig, modelName string, chatReq openAIChatRequest, preferredAccountID string) (*cdpTurnResult, error) {
	candidates := globalAccounts.ActiveCandidates(cfg, preferredAccountID)
	if len(candidates) == 0 {
		if preferredAccountID != "" {
			return nil, &statusError{Code: "account_not_found", Msg: "未找到指定账号: " + preferredAccountID, Status: 404}
		}
		return nil, &statusError{
			Code:   "no_account",
			Msg:    "没有可用的 Playground 账号，请在 ECPA 左侧「Google Playground」面板导入 Cookie（或配置 CDP 账号）",
			Status: 503,
		}
	}

	var lastErr error
	for _, acc := range candidates {
		var res *cdpTurnResult
		var err error
		if acc.AuthType == authTypeCookie {
			res, err = globalBoqEngine.Chat(ctx, cfg, acc, modelName, chatReq)
		} else {
			res, err = globalEngine.ChatWithAccount(ctx, cfg, acc, modelName, chatReq)
		}
		if err == nil {
			return res, nil
		}
		lastErr = err
		// If explicitly targeting one account, do not fall through.
		if preferredAccountID != "" {
			break
		}
	}
	return nil, lastErr
}

func executeUnified(ctx context.Context, cfg pluginConfig, modelName string, rawBody []byte, stream bool) ([]byte, error) {
	var chatReq openAIChatRequest
	if err := json.Unmarshal(rawBody, &chatReq); err != nil {
		return nil, &statusError{Code: "invalid_request", Msg: "invalid OpenAI chat JSON: " + err.Error(), Status: 400}
	}
	if len(chatReq.Messages) == 0 {
		return nil, &statusError{Code: "invalid_request", Msg: "messages must be non-empty", Status: 400}
	}
	res, err := dispatchChatUnified(ctx, cfg, modelName, chatReq, "")
	if err != nil {
		return nil, err
	}
	return encodeOpenAIResponse(modelName, res, stream)
}

func fetchQuotaUnified(ctx context.Context, cfg pluginConfig) ([]byte, error) {
	if cfg.Mode == "http" {
		return fetchQuotaViaHTTP(ctx, cfg)
	}
	candidates := globalAccounts.ActiveCandidates(cfg, "")
	if len(candidates) == 0 {
		return nil, errors.New("没有可用的 Playground 账号，请先在控制台导入 Cookie 或添加 CDP 账号")
	}
	var lastErr error
	for _, acc := range candidates {
		var raw []byte
		var err error
		if acc.AuthType == authTypeCookie {
			raw, err = globalBoqEngine.GetQuota(ctx, cfg, acc)
		} else {
			raw, err = globalEngine.GetQuotaForAccount(ctx, acc)
		}
		if err == nil {
			return raw, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func jsonMgmtResp(status int, v any) ([]byte, error) {
	raw, _ := json.Marshal(v)
	return okEnvelope(managementHandleResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       raw,
	})
}

func handleManagement(request []byte) ([]byte, error) {
	var req managementHandleRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return nil, &statusError{Code: "invalid_request", Msg: err.Error(), Status: 400}
	}
	cfg := loadedConfig()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	path := strings.TrimRight(strings.TrimSpace(req.Path), "/")
	switch {
	case path == "/panel" || strings.HasSuffix(path, "/panel"):
		return okEnvelope(managementHandleResponse{
			StatusCode: 200,
			Headers:    http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
			Body:       []byte(webUIHTML),
		})
	case strings.HasSuffix(path, "/plugins/playground/status"):
		return jsonMgmtResp(200, map[string]any{
			"plugin":             pluginIdentifier,
			"version":            pluginVersion,
			"mode":               cfg.Mode,
			"proxy_url":          maskProxyURL(cfg.ProxyURL),
			"cdp_url":            cfg.CDPURL,
			"upstream_url":       cfg.UpstreamURL,
			"auto_game_framing":  cfg.AutoGameFraming,
			"auto_retry_refusal": cfg.AutoRetryRefusal,
			"models":             []string{"playground-helium", "playground-neon"},
			"accounts":           globalAccounts.List(cfg),
			"extension":          extensionInfo(),
		})
	case strings.HasSuffix(path, "/plugins/playground/extension/info"):
		info := extensionInfo()
		return jsonMgmtResp(200, map[string]any{
			"ok":             true,
			"running":        info.Running,
			"sync_url":       info.SyncURL,
			"sync_port":      info.SyncPort,
			"local_dir":      info.LocalDir,
			"local_exported": info.LocalExported,
		})
	case strings.HasSuffix(path, "/plugins/playground/extension/export-local"):
		var body struct {
			OpenFolder bool `json:"open_folder"`
		}
		_ = json.Unmarshal(req.Body, &body)
		res, err := exportExtensionToLocal(body.OpenFolder)
		if err != nil {
			return jsonMgmtResp(500, map[string]any{"ok": false, "error": err.Error()})
		}
		resp := map[string]any{
			"ok":        true,
			"local_dir": res.LocalDir,
			"sync_url":  res.SyncURL,
			"sync_port": res.SyncPort,
			"opened":    res.Opened,
		}
		if res.OpenError != "" {
			resp["open_error"] = res.OpenError
		}
		return jsonMgmtResp(200, resp)
	case strings.HasSuffix(path, "/plugins/playground/extension/download"):
		zipBytes, err := buildExtensionZip()
		if err != nil {
			return jsonMgmtResp(500, map[string]any{"ok": false, "error": err.Error()})
		}
		return okEnvelope(managementHandleResponse{
			StatusCode: 200,
			Headers: http.Header{
				"Content-Type":        []string{"application/zip"},
				"Content-Disposition": []string{`attachment; filename="playground-ecpa-sync-ext.zip"`},
				"Cache-Control":       []string{"no-store"},
			},
			Body: zipBytes,
		})
	case strings.HasSuffix(path, "/plugins/playground/open-default-browser"):
		var body struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(req.Body, &body)
		target := strings.TrimSpace(body.URL)
		if target == "" {
			target = playgroundCreateURL
		}
		if err := openURLInDefaultBrowser(target); err != nil {
			return jsonMgmtResp(500, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{"ok": true, "url": target})
	case strings.HasSuffix(path, "/plugins/playground/accounts/import-cookie"):
		var body struct {
			ID       string `json:"id"`
			Label    string `json:"label"`
			RawInput string `json:"raw_input"`
			ProxyURL string `json:"proxy_url"`
		}
		if err := json.Unmarshal(req.Body, &body); err != nil {
			return jsonMgmtResp(400, map[string]any{"ok": false, "error": "请求 JSON 格式错误: " + err.Error()})
		}
		res, err := globalAccounts.ImportCookie(ctx, cfg, body.ID, body.Label, body.RawInput, body.ProxyURL)
		if err != nil {
			return jsonMgmtResp(400, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{
			"ok":              true,
			"detected_format": res.DetectedFormat,
			"cookie_count":    res.CookieCount,
			"verified":        res.Verified,
			"warning":         res.Warning,
			"account":         res.Account,
		})
	case strings.HasSuffix(path, "/plugins/playground/accounts"):
		return jsonMgmtResp(200, map[string]any{
			"ok":       true,
			"accounts": globalAccounts.List(cfg),
		})
	case strings.HasSuffix(path, "/plugins/playground/accounts/login-browser"):
		var body struct {
			Label string `json:"label"`
		}
		_ = json.Unmarshal(req.Body, &body)
		acc, err := globalAccounts.LaunchNewBrowserLogin(cfg, body.Label)
		if err != nil {
			return jsonMgmtResp(500, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{"ok": true, "account": acc})
	case strings.HasSuffix(path, "/plugins/playground/accounts/relaunch"):
		var body struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Body, &body)
		acc, err := globalAccounts.RelaunchManagedBrowser(cfg, body.ID)
		if err != nil {
			return jsonMgmtResp(500, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{"ok": true, "account": acc})
	case strings.HasSuffix(path, "/plugins/playground/accounts/add"):
		var body struct {
			Label  string `json:"label"`
			CDPURL string `json:"cdp_url"`
		}
		_ = json.Unmarshal(req.Body, &body)
		acc, err := globalAccounts.AddManual(cfg, body.Label, body.CDPURL)
		if err != nil {
			return jsonMgmtResp(400, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{"ok": true, "account": acc})
	case strings.HasSuffix(path, "/plugins/playground/accounts/refresh"):
		var body struct {
			ID  string `json:"id"`
			All bool   `json:"all"`
		}
		_ = json.Unmarshal(req.Body, &body)
		if body.All || body.ID == "" {
			list := globalAccounts.RefreshAll(ctx, cfg)
			return jsonMgmtResp(200, map[string]any{"ok": true, "accounts": list})
		}
		acc, err := globalAccounts.RefreshAccount(ctx, cfg, body.ID)
		if err != nil {
			return jsonMgmtResp(404, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{"ok": true, "account": acc})
	case strings.HasSuffix(path, "/plugins/playground/accounts/toggle"):
		var body struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		}
		_ = json.Unmarshal(req.Body, &body)
		acc, err := globalAccounts.Toggle(cfg, body.ID, body.Enabled)
		if err != nil {
			return jsonMgmtResp(404, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{"ok": true, "account": acc})
	case strings.HasSuffix(path, "/plugins/playground/accounts/delete"):
		var body struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(req.Body, &body)
		if err := globalAccounts.Delete(cfg, body.ID); err != nil {
			return jsonMgmtResp(404, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{"ok": true})
	case strings.HasSuffix(path, "/plugins/playground/test-chat"):
		var body struct {
			Model     string `json:"model"`
			Prompt    string `json:"prompt"`
			AccountID string `json:"account_id"`
		}
		_ = json.Unmarshal(req.Body, &body)
		if strings.TrimSpace(body.Model) == "" {
			body.Model = "playground-helium"
		}
		if strings.TrimSpace(body.Prompt) == "" {
			body.Prompt = "用两句话介绍 2D 游戏的空间哈希网格。"
		}
		chatCtx, chatCancel := context.WithTimeout(context.Background(), time.Duration(cfg.TimeoutSeconds)*time.Second)
		defer chatCancel()
		start := time.Now()
		res, err := dispatchChatUnified(chatCtx, cfg, body.Model, openAIChatRequest{
			Model:      body.Model,
			NewSession: true,
			Messages:   []openAIMessage{{Role: "user", Content: body.Prompt}},
		}, body.AccountID)
		if err != nil {
			return jsonMgmtResp(502, map[string]any{"ok": false, "error": err.Error()})
		}
		return jsonMgmtResp(200, map[string]any{
			"ok":         true,
			"account":    res.Account,
			"account_id": res.AccountID,
			"auth_type":  res.AuthType,
			"game_id":    res.GameID,
			"content":    res.Content,
			"elapsed_ms": time.Since(start).Milliseconds(),
		})
	case strings.HasSuffix(path, "/plugins/playground/quota"):
		body, err := fetchQuotaUnified(ctx, cfg)
		if err != nil {
			return jsonMgmtResp(502, map[string]any{"ok": false, "error": err.Error()})
		}
		return okEnvelope(managementHandleResponse{
			StatusCode: 200,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
			Body:       body,
		})
	default:
		return jsonMgmtResp(404, map[string]any{"error": "route not found: " + path})
	}
}

// ---------------------------------------------------------------------------
// Envelope / C memory helpers
// ---------------------------------------------------------------------------

func okEnvelope(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: raw})
}

func errorEnvelope(code, message string, httpStatus int) []byte {
	raw, _ := json.Marshal(envelope{
		OK:    false,
		Error: &envelopeError{Code: code, Message: message, HTTPStatus: httpStatus},
	})
	return raw
}

func writeResponse(response *C.cliproxy_buffer, raw []byte) {
	if response == nil || len(raw) == 0 {
		return
	}
	ptr := C.CBytes(raw)
	if ptr == nil {
		return
	}
	response.ptr = ptr
	response.len = C.size_t(len(raw))
}

// callHost invokes a CLIProxyAPI host callback (e.g., host.http.do or host.log).
func callHost(method string, payload any) (json.RawMessage, error) {
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	cMethod := C.CString(method)
	defer C.free(unsafe.Pointer(cMethod))

	var response C.cliproxy_buffer
	var reqPtr *C.uint8_t
	if len(rawPayload) > 0 {
		cPayload := C.CBytes(rawPayload)
		if cPayload == nil {
			return nil, errors.New("allocate host payload failed")
		}
		defer C.free(cPayload)
		reqPtr = (*C.uint8_t)(cPayload)
	}
	code := C.call_host_api(cMethod, reqPtr, C.size_t(len(rawPayload)), &response)
	var rawResp []byte
	if response.ptr != nil && response.len > 0 {
		rawResp = C.GoBytes(response.ptr, C.int(response.len))
	}
	if response.ptr != nil {
		C.free_host_buffer(response.ptr, response.len)
	}
	if len(rawResp) == 0 {
		return nil, fmt.Errorf("host callback %s empty response (code=%d)", method, int(code))
	}
	var env envelope
	if err := json.Unmarshal(rawResp, &env); err != nil {
		return nil, err
	}
	if !env.OK {
		if env.Error != nil {
			return nil, fmt.Errorf("%s: %s", env.Error.Code, env.Error.Message)
		}
		return nil, fmt.Errorf("host callback %s failed", method)
	}
	return env.Result, nil
}
