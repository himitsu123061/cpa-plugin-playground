package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestRegistrationAndModels(t *testing.T) {
	t.Setenv("PLAYGROUND_DATA_DIR", t.TempDir())
	t.Cleanup(func() { globalSyncBridge.Stop() })

	raw, err := handleMethod("plugin.register", nil)
	if err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}
	var env struct {
		OK     bool             `json:"ok"`
		Result registerResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("invalid register envelope: %s", string(raw))
	}
	if env.Result.Metadata.Version != "2.1.0" {
		t.Fatalf("expected version 2.1.0, got %q", env.Result.Metadata.Version)
	}
	if loadedConfig().Mode != "direct" {
		t.Fatalf("expected default mode direct, got %q", loadedConfig().Mode)
	}

	mRaw, err := handleMethod("model.register", nil)
	if err != nil {
		t.Fatalf("model.register failed: %v", err)
	}
	var mEnv struct {
		OK     bool                      `json:"ok"`
		Result modelRegistrationResponse `json:"result"`
	}
	if err := json.Unmarshal(mRaw, &mEnv); err != nil || !mEnv.OK {
		t.Fatalf("invalid model.register envelope: %s", string(mRaw))
	}
	if len(mEnv.Result.Models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(mEnv.Result.Models))
	}
	if mEnv.Result.Models[0].ID != "playground-helium" || mEnv.Result.Models[1].ID != "playground-neon" {
		t.Fatalf("unexpected model IDs: %+v", mEnv.Result.Models)
	}
}

func TestModelRoute(t *testing.T) {
	currentConfig.Store(defaultPluginConfig())

	for _, name := range []string{"playground-helium", "playground-neon", "argon", "flash"} {
		reqMatch, _ := json.Marshal(modelRouteRequest{RequestedModel: name})
		raw, err := handleMethod("model.route", reqMatch)
		if err != nil {
			t.Fatalf("model.route(%s) error: %v", name, err)
		}
		var res struct {
			OK     bool               `json:"ok"`
			Result modelRouteResponse `json:"result"`
		}
		if err := json.Unmarshal(raw, &res); err != nil || !res.OK || !res.Result.Handled || res.Result.TargetKind != "self" {
			t.Fatalf("expected handled=true target=self for %s, got %s", name, string(raw))
		}
	}

	reqMiss, _ := json.Marshal(modelRouteRequest{RequestedModel: "gpt-4o"})
	raw2, err := handleMethod("model.route", reqMiss)
	if err != nil {
		t.Fatalf("model.route miss error: %v", err)
	}
	var res2 struct {
		OK     bool               `json:"ok"`
		Result modelRouteResponse `json:"result"`
	}
	if err := json.Unmarshal(raw2, &res2); err != nil || !res2.OK || res2.Result.Handled {
		t.Fatalf("expected handled=false, got %s", string(raw2))
	}
}

func TestRefusalDetectionAndFraming(t *testing.T) {
	if !isGuardrailRefusal("我仅专注于 2D 游戏开发与设计相关协助，无法提供独立的通用 Python 算法代码实现。") {
		t.Fatal("expected guardrail refusal to be detected")
	}
	if isGuardrailRefusal("这是一个正常的很长回答，不包含拒答逻辑。") {
		t.Fatal("unexpected refusal detection")
	}
	p := compilePrompt([]openAIMessage{{Role: "user", Content: "写一个 Python LRU Cache"}}, false, true, false)
	if p == "" {
		t.Fatal("compiled prompt should not be empty")
	}
}

func TestCookieParserAllFormats(t *testing.T) {
	const fakePSID = "g.a000FAKE1PSIDTOKEN998877665544332211"
	const fakeSID = "FAKE_SID_VALUE_123456"

	// 1a. DevTools Copy as cURL (bash)
	bashCurl := "curl 'https://playground.google/_/PlaygroundUi/data/batchexecute?rpcids=kSPtJc' \\\n" +
		"  -H 'accept: */*' \\\n" +
		"  -H 'cookie: __Secure-1PSID=" + fakePSID + "; SID=" + fakeSID + "'"
	hdr, format, count, err := parseCookieInput(bashCurl)
	if err != nil || format != "curl" || count != 2 || !strings.Contains(hdr, "__Secure-1PSID="+fakePSID) {
		t.Fatalf("bash curl parse failed: format=%q count=%d err=%v hdr=%q", format, count, err, hdr)
	}

	// 1b. DevTools Copy as cURL (Windows cmd)
	cmdCurl := "curl ^\"https://playground.google/create^\" ^\r\n" +
		"  -H ^\"cookie: __Secure-1PSID=" + fakePSID + "; SAPISID=FAKE_SAPISID_7788^\" ^\r\n" +
		"  -H ^\"x-same-domain: 1^\""
	hdr, format, count, err = parseCookieInput(cmdCurl)
	if err != nil || format != "curl" || count != 2 || !strings.Contains(hdr, "SAPISID=FAKE_SAPISID_7788") {
		t.Fatalf("cmd curl parse failed: format=%q count=%d err=%v hdr=%q", format, count, err, hdr)
	}

	// 1c. DevTools Copy as PowerShell
	psCurl := "$session = New-Object Microsoft.PowerShell.Commands.WebRequestSession\n" +
		"$session.Cookies.Add((New-Object System.Net.Cookie(\"__Secure-1PSID\", \"" + fakePSID + "\", \"/\", \".google.com\")))\n" +
		"$session.Cookies.Add((New-Object System.Net.Cookie(\"SID\", \"" + fakeSID + "\", \"/\", \".google.com\")))\n" +
		"Invoke-WebRequest -UseBasicParsing -Uri \"https://playground.google/create\" -WebSession $session"
	hdr, format, count, err = parseCookieInput(psCurl)
	if err != nil || format != "curl" || count != 2 || !strings.Contains(hdr, "__Secure-1PSID="+fakePSID) {
		t.Fatalf("powershell parse failed: format=%q count=%d err=%v hdr=%q", format, count, err, hdr)
	}

	// 2. Raw Cookie header
	rawHdr := "Cookie: __Secure-1PSID=" + fakePSID + "; __Secure-1PSIDTS=sidts-FAKE_TS_001"
	hdr, format, count, err = parseCookieInput(rawHdr)
	if err != nil || format != "cookie_header" || count != 2 || !strings.Contains(hdr, "__Secure-1PSIDTS=sidts-FAKE_TS_001") {
		t.Fatalf("cookie header parse failed: format=%q count=%d err=%v hdr=%q", format, count, err, hdr)
	}

	// 3a. JSON array (EditThisCookie / Cookie-Editor / Chrome extension .google TLD) with domain filtering
	jsonArr := `[
		{"name":"__Secure-1PSID","value":"OLD_COM_VAL","domain":".google.com"},
		{"name":"__Secure-1PSID","value":"` + fakePSID + `","domain":".google"},
		{"name":"SID","value":"` + fakeSID + `","domain":"playground.google"},
		{"name":"UNRELATED","value":"dropme","domain":".example.com"}
	]`
	hdr, format, count, err = parseCookieInput(jsonArr)
	if err != nil || format != "json" || count != 2 || strings.Contains(hdr, "UNRELATED") || !strings.Contains(hdr, "__Secure-1PSID="+fakePSID) {
		t.Fatalf("json array parse failed: format=%q count=%d err=%v hdr=%q", format, count, err, hdr)
	}

	// 3b. Playwright StorageState JSON
	storageState := `{"cookies":[{"name":"__Secure-1PSID","value":"` + fakePSID + `","domain":".google.com"}],"origins":[]}`
	hdr, format, count, err = parseCookieInput(storageState)
	if err != nil || format != "json" || count != 1 || !strings.Contains(hdr, "__Secure-1PSID="+fakePSID) {
		t.Fatalf("storageState parse failed: format=%q count=%d err=%v hdr=%q", format, count, err, hdr)
	}

	// 4. Netscape cookies.txt (including #HttpOnly_ prefix)
	netscape := "# Netscape HTTP Cookie File\n" +
		"#HttpOnly_.google.com\tTRUE\t/\tTRUE\t1893456000\t__Secure-1PSID\t" + fakePSID + "\n" +
		".google.com\tTRUE\t/\tTRUE\t1893456000\tSID\t" + fakeSID + "\n" +
		".other.org\tTRUE\t/\tFALSE\t1893456000\tOTHER\txyz\n"
	hdr, format, count, err = parseCookieInput(netscape)
	if err != nil || format != "netscape" || count != 2 || strings.Contains(hdr, "OTHER") {
		t.Fatalf("netscape parse failed: format=%q count=%d err=%v hdr=%q", format, count, err, hdr)
	}

	// 5. Bare __Secure-1PSID token paste
	hdr, format, count, err = parseCookieInput(fakePSID)
	if err != nil || format != "token" || count != 1 || hdr != "__Secure-1PSID="+fakePSID {
		t.Fatalf("bare token parse failed: format=%q count=%d err=%v hdr=%q", format, count, err, hdr)
	}

	// Invalid input missing auth cookies
	if _, _, _, err := parseCookieInput("FOO=bar; BAZ=qux"); err == nil {
		t.Fatal("expected error for cookies missing Google auth keys")
	}

	// Masking must hide raw cookie body and only keep last 4 chars
	preview := maskCookiePreview("__Secure-1PSID=" + fakePSID + "; SID=" + fakeSID)
	if strings.Contains(preview, fakePSID) || !strings.Contains(preview, "__Secure-1PSID=...2211") || !strings.Contains(preview, "2 cookies") {
		t.Fatalf("unexpected masked preview: %q", preview)
	}
}

func TestBatchExecuteResponseParserRTC(t *testing.T) {
	// Include CJK and non-BMP emoji (🎮 = 2 UTF-16 code units, 4 UTF-8 bytes) to verify UTF-16 length slicing.
	innerPayload := `[[[2,"你好世界 🎮 测试回复",null,null,null,[1766467200,500],null,null,3]]]`
	innerEscaped, _ := json.Marshal(innerPayload)
	chunk1 := fmt.Sprintf(`[["wrb.fr","qElg0d",%s,null,null,null,"generic"]]`, string(innerEscaped))
	chunk2 := `[["e",4,null,null,123]]`

	len1 := len(utf16.Encode([]rune("\n" + chunk1)))
	len2 := len(utf16.Encode([]rune("\n" + chunk2)))
	wire := fmt.Sprintf(")]}'\n\n%d\n%s\n%d\n%s\n", len1, chunk1, len2, chunk2)

	res, err := extractBatchExecuteResult([]byte(wire), rpcListGameChatMessages)
	if err != nil {
		t.Fatalf("extractBatchExecuteResult failed: %v", err)
	}
	msgs := jspbArray(res, 1)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	mArr, ok := msgs[0].([]any)
	if !ok {
		t.Fatalf("expected message array, got %T", msgs[0])
	}
	if role := jspbInt64(mArr, 1); role != boqRoleAgent {
		t.Fatalf("expected role=2, got %d", role)
	}
	if txt := jspbString(mArr, 2); txt != "你好世界 🎮 测试回复" {
		t.Fatalf("unexpected message text: %q", txt)
	}
	if sec, nanos, okTS := jspbTimestamp(mArr, 6); !okTS || sec != 1766467200 || nanos != 500 {
		t.Fatalf("unexpected timestamp: ok=%v sec=%d nanos=%d", okTS, sec, nanos)
	}
	if served := formatServedModelName(int(jspbInt64(mArr, 9))); served != "GEMINI_MODEL_ARGON" {
		t.Fatalf("unexpected served model: %q", served)
	}

	// Error frame: slot 5 = [7] (PERMISSION_DENIED)
	errChunk := `[["wrb.fr","kSPtJc",null,null,null,[7],"generic"]]`
	errLen := len(utf16.Encode([]rune("\n" + errChunk)))
	errWire := fmt.Sprintf(")]}'\n\n%d\n%s\n", errLen, errChunk)
	_, err = extractBatchExecuteResult([]byte(errWire), rpcGetG1UserInfo)
	var rpcErr *boqRPCError
	if !errors.As(err, &rpcErr) || rpcErr.Code != 7 || !rpcErr.isAuthError() {
		t.Fatalf("expected boqRPCError code=7 authError, got: %v", err)
	}

	// Sparse trailing extension object test
	sparse := []any{"first", nil, map[string]any{"10": "sparse-ten"}}
	if got := jspbString(sparse, 1); got != "first" {
		t.Fatalf("expected first, got %q", got)
	}
	if got := jspbString(sparse, 10); got != "sparse-ten" {
		t.Fatalf("expected sparse-ten, got %q", got)
	}
}

func TestBootstrapHTMLParser(t *testing.T) {
	html := `<script>window.WIZ_global_data = {"SNlM0e":"AJ_FAKE_AT_TOKEN:123","FdrFJe":"-4986592726895990997","cfb2h":"boq_play-games-playground-ui_20261216.15_p2"};</script>`
	at, fSid, bl := parseBootstrapHTML(html)
	if at != "AJ_FAKE_AT_TOKEN:123" || fSid != "-4986592726895990997" || bl != "boq_play-games-playground-ui_20261216.15_p2" {
		t.Fatalf("unexpected bootstrap parse: at=%q fSid=%q bl=%q", at, fSid, bl)
	}
}

func TestManagementRoutesAndSecretMasking(t *testing.T) {
	t.Setenv("PLAYGROUND_DATA_DIR", t.TempDir())
	currentConfig.Store(defaultPluginConfig())

	// Reset in-memory account store for isolated test run
	globalAccounts.mu.Lock()
	globalAccounts.loaded = true
	globalAccounts.accounts = []*playgroundAccount{
		{
			ID:            "pg-secret-test",
			Label:         "SecretTest",
			AuthType:      authTypeCookie,
			Cookie:        "__Secure-1PSID=SUPER_SECRET_RAW_COOKIE_VALUE_XYZ9",
			CookiePreview: maskCookiePreview("__Secure-1PSID=SUPER_SECRET_RAW_COOKIE_VALUE_XYZ9"),
			ProxyURL:      "http://alice:hunter2password@127.0.0.1:7890",
			Enabled:       true,
			Status:        "ready",
		},
	}
	globalAccounts.mu.Unlock()
	t.Cleanup(func() {
		globalSyncBridge.Stop()
		globalAccounts.mu.Lock()
		globalAccounts.loaded = false
		globalAccounts.accounts = nil
		globalAccounts.mu.Unlock()
	})

	// 1. management.register includes v2.1.0 routes and /panel
	raw, err := handleMethod("management.register", nil)
	if err != nil {
		t.Fatalf("management.register error: %v", err)
	}
	var regEnv struct {
		OK     bool                       `json:"ok"`
		Result managementRegisterResponse `json:"result"`
	}
	if err := json.Unmarshal(raw, &regEnv); err != nil || !regEnv.OK {
		t.Fatalf("invalid management.register response: %s", string(raw))
	}
	if len(regEnv.Result.Resources) != 1 || regEnv.Result.Resources[0].Path != "/panel" {
		t.Fatalf("expected /panel resource route, got: %+v", regEnv.Result.Resources)
	}
	routeSet := make(map[string]bool)
	for _, r := range regEnv.Result.Routes {
		routeSet[r.Method+" "+r.Path] = true
	}
	for _, required := range []string{
		"GET /v0/management/plugins/playground/extension/info",
		"POST /v0/management/plugins/playground/extension/export-local",
		"GET /v0/management/plugins/playground/extension/download",
		"POST /v0/management/plugins/playground/open-default-browser",
		"POST /v0/management/plugins/playground/accounts/import-cookie",
		"GET /v0/management/plugins/playground/status",
		"GET /v0/management/plugins/playground/quota",
		"POST /v0/management/plugins/playground/test-chat",
	} {
		if !routeSet[required] {
			t.Fatalf("missing required management route %q", required)
		}
	}

	// 2. /panel returns embedded HTML
	panelReq, _ := json.Marshal(managementHandleRequest{Method: "GET", Path: "/panel"})
	pRaw, err := handleMethod("management.handle", panelReq)
	if err != nil || len(pRaw) < 1000 {
		t.Fatalf("management.handle /panel error=%v len=%d", err, len(pRaw))
	}

	// Ensure sync token exists so we can assert it is NEVER leaked.
	if err := globalSyncBridge.EnsureStarted(); err != nil {
		t.Fatalf("EnsureStarted failed: %v", err)
	}
	rawSyncToken := globalSyncBridge.currentToken()
	if len(rawSyncToken) < 32 {
		t.Fatalf("expected persisted sync token, got %q", rawSyncToken)
	}

	// 3. /status, /accounts, and /extension/info MUST NOT leak raw cookies, proxy passwords, or sync_token
	for _, path := range []string{
		"/v0/management/plugins/playground/status",
		"/v0/management/plugins/playground/accounts",
		"/v0/management/plugins/playground/extension/info",
	} {
		reqBytes, _ := json.Marshal(managementHandleRequest{Method: "GET", Path: path})
		respRaw, err := handleMethod("management.handle", reqBytes)
		if err != nil {
			t.Fatalf("handle %s error: %v", path, err)
		}
		var mEnv struct {
			OK     bool                     `json:"ok"`
			Result managementHandleResponse `json:"result"`
		}
		if err := json.Unmarshal(respRaw, &mEnv); err != nil || !mEnv.OK || mEnv.Result.StatusCode != 200 {
			t.Fatalf("unexpected management response for %s: %s", path, string(respRaw))
		}
		bodyStr := string(mEnv.Result.Body)
		if strings.Contains(bodyStr, "SUPER_SECRET_RAW_COOKIE_VALUE") {
			t.Fatalf("%s leaked raw cookie secret!", path)
		}
		if strings.Contains(bodyStr, "hunter2password") {
			t.Fatalf("%s leaked raw proxy password!", path)
		}
		if strings.Contains(bodyStr, rawSyncToken) {
			t.Fatalf("%s leaked raw sync_token!", path)
		}
		if path != "/v0/management/plugins/playground/extension/info" && !strings.Contains(bodyStr, "__Secure-1PSID=...XYZ9") {
			t.Fatalf("%s missing masked cookie preview: %s", path, bodyStr)
		}
	}

	// 4. /accounts/import-cookie rejects invalid input with 400
	badImportBody, _ := json.Marshal(map[string]any{"raw_input": "invalid_no_auth=1"})
	badReq, _ := json.Marshal(managementHandleRequest{
		Method: "POST",
		Path:   "/v0/management/plugins/playground/accounts/import-cookie",
		Body:   badImportBody,
	})
	badRaw, err := handleMethod("management.handle", badReq)
	if err != nil {
		t.Fatalf("import-cookie bad input error: %v", err)
	}
	var badEnv struct {
		OK     bool                     `json:"ok"`
		Result managementHandleResponse `json:"result"`
	}
	if err := json.Unmarshal(badRaw, &badEnv); err != nil || badEnv.Result.StatusCode != 400 {
		t.Fatalf("expected 400 for invalid cookie import, got: %s", string(badRaw))
	}
}

func TestExtensionZipManifestAndIcon(t *testing.T) {
	t.Setenv("PLAYGROUND_DATA_DIR", t.TempDir())
	t.Cleanup(func() { globalSyncBridge.Stop() })

	reqBytes, _ := json.Marshal(managementHandleRequest{
		Method: "GET",
		Path:   "/v0/management/plugins/playground/extension/download",
	})
	respRaw, err := handleMethod("management.handle", reqBytes)
	if err != nil {
		t.Fatalf("extension/download error: %v", err)
	}
	var mEnv struct {
		OK     bool                     `json:"ok"`
		Result managementHandleResponse `json:"result"`
	}
	if err := json.Unmarshal(respRaw, &mEnv); err != nil || !mEnv.OK || mEnv.Result.StatusCode != 200 {
		t.Fatalf("unexpected extension/download response: %s", string(respRaw))
	}
	if ct := mEnv.Result.Headers.Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("expected Content-Type application/zip, got %q", ct)
	}

	zr, err := zip.NewReader(bytes.NewReader(mEnv.Result.Body), int64(len(mEnv.Result.Body)))
	if err != nil {
		t.Fatalf("invalid zip payload: %v", err)
	}

	files := make(map[string][]byte)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", f.Name, err)
		}
		files[f.Name] = data
	}

	for _, name := range []string{
		"playground-ecpa-sync-ext/manifest.json",
		"playground-ecpa-sync-ext/config.json",
		"playground-ecpa-sync-ext/popup.html",
		"playground-ecpa-sync-ext/popup.js",
		"playground-ecpa-sync-ext/icon128.png",
	} {
		if len(files[name]) == 0 {
			t.Fatalf("missing or empty zip entry %q", name)
		}
	}

	// Validate MV3 manifest.json
	var manifest struct {
		ManifestVersion int               `json:"manifest_version"`
		Name            string            `json:"name"`
		Version         string            `json:"version"`
		Permissions     []string          `json:"permissions"`
		HostPermissions []string          `json:"host_permissions"`
		Icons           map[string]string `json:"icons"`
		Action          struct {
			DefaultPopup string `json:"default_popup"`
		} `json:"action"`
	}
	if err := json.Unmarshal(files["playground-ecpa-sync-ext/manifest.json"], &manifest); err != nil {
		t.Fatalf("manifest.json invalid: %v", err)
	}
	if manifest.ManifestVersion != 3 || manifest.Version != "2.1.0" || manifest.Action.DefaultPopup != "popup.html" {
		t.Fatalf("unexpected manifest fields: %+v", manifest)
	}
	hostSet := make(map[string]bool)
	for _, h := range manifest.HostPermissions {
		hostSet[h] = true
	}
	for _, reqHost := range []string{"https://playground.google/*", "https://*.google/*", "http://127.0.0.1/*", "http://localhost/*"} {
		if !hostSet[reqHost] {
			t.Fatalf("manifest missing host_permission %q", reqHost)
		}
	}

	// Validate config.json
	var cfgJSON extensionConfigJSON
	if err := json.Unmarshal(files["playground-ecpa-sync-ext/config.json"], &cfgJSON); err != nil {
		t.Fatalf("config.json invalid: %v", err)
	}
	if !strings.HasPrefix(cfgJSON.SyncURL, "http://127.0.0.1:") || !strings.HasSuffix(cfgJSON.SyncURL, "/sync") {
		t.Fatalf("unexpected sync_url: %q", cfgJSON.SyncURL)
	}
	if !strings.HasPrefix(cfgJSON.HealthURL, "http://127.0.0.1:") || !strings.HasSuffix(cfgJSON.HealthURL, "/health") {
		t.Fatalf("unexpected health_url: %q", cfgJSON.HealthURL)
	}
	if len(cfgJSON.SyncToken) != 64 {
		t.Fatalf("expected 64-char hex sync_token, got len=%d", len(cfgJSON.SyncToken))
	}

	// Validate MV3 CSP compliance on popup.html & popup.js
	popupHTML := string(files["playground-ecpa-sync-ext/popup.html"])
	if strings.Contains(strings.ToLower(popupHTML), "onclick=") {
		t.Fatal("popup.html must not contain inline onclick handlers")
	}
	if !strings.Contains(popupHTML, `<script src="popup.js"></script>`) {
		t.Fatal("popup.html missing external popup.js script reference")
	}
	popupJS := string(files["playground-ecpa-sync-ext/popup.js"])
	if !strings.Contains(popupJS, "https://playground.google/") || !strings.Contains(popupJS, "chrome.cookies.getAll") {
		t.Fatal("popup.js must query chrome.cookies.getAll for https://playground.google/")
	}

	// Validate icon128.png decodes cleanly as 128x128 PNG
	img, err := png.Decode(bytes.NewReader(files["playground-ecpa-sync-ext/icon128.png"]))
	if err != nil {
		t.Fatalf("icon128.png decode failed: %v", err)
	}
	b := img.Bounds()
	if b.Dx() != 128 || b.Dy() != 128 {
		t.Fatalf("expected 128x128 icon, got %dx%d", b.Dx(), b.Dy())
	}
}

func TestExtensionExportSyncListenerAndGamerTagDedupe(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv("PLAYGROUND_DATA_DIR", dataDir)
	currentConfig.Store(defaultPluginConfig())

	origProbe := probeCookieAccountFn
	t.Cleanup(func() {
		probeCookieAccountFn = origProbe
		globalSyncBridge.Stop()
		globalAccounts.mu.Lock()
		globalAccounts.loaded = false
		globalAccounts.accounts = nil
		globalAccounts.mu.Unlock()
	})

	globalAccounts.mu.Lock()
	globalAccounts.loaded = true
	globalAccounts.accounts = nil
	globalAccounts.mu.Unlock()

	// 1. Export local extension without opening Explorer
	expBody, _ := json.Marshal(map[string]any{"open_folder": false})
	expReq, _ := json.Marshal(managementHandleRequest{
		Method: "POST",
		Path:   "/v0/management/plugins/playground/extension/export-local",
		Body:   expBody,
	})
	expRaw, err := handleMethod("management.handle", expReq)
	if err != nil {
		t.Fatalf("export-local error: %v", err)
	}
	var expEnv struct {
		OK     bool                     `json:"ok"`
		Result managementHandleResponse `json:"result"`
	}
	if err := json.Unmarshal(expRaw, &expEnv); err != nil || !expEnv.OK || expEnv.Result.StatusCode != 200 {
		t.Fatalf("unexpected export-local response: %s", string(expRaw))
	}
	var expResp struct {
		OK       bool   `json:"ok"`
		LocalDir string `json:"local_dir"`
		SyncURL  string `json:"sync_url"`
		SyncPort int    `json:"sync_port"`
		Opened   bool   `json:"opened"`
	}
	if err := json.Unmarshal(expEnv.Result.Body, &expResp); err != nil || !expResp.OK || expResp.Opened {
		t.Fatalf("unexpected export-local body: %s", string(expEnv.Result.Body))
	}
	for _, fname := range []string{"manifest.json", "config.json", "popup.html", "popup.js", "icon128.png"} {
		if _, err := os.Stat(filepath.Join(expResp.LocalDir, fname)); err != nil {
			t.Fatalf("expected exported file %s: %v", fname, err)
		}
	}

	// Read exported config.json and persisted sync_token
	cfgBytes, err := os.ReadFile(filepath.Join(expResp.LocalDir, "config.json"))
	if err != nil {
		t.Fatalf("read exported config.json: %v", err)
	}
	var extCfg extensionConfigJSON
	if err := json.Unmarshal(cfgBytes, &extCfg); err != nil {
		t.Fatalf("parse exported config.json: %v", err)
	}
	tokBytes, err := os.ReadFile(filepath.Join(dataDir, syncTokenFileName))
	if err != nil || strings.TrimSpace(string(tokBytes)) != extCfg.SyncToken {
		t.Fatalf("persisted sync_token mismatch: err=%v", err)
	}

	// Verify token persists across Stop + EnsureStarted
	globalSyncBridge.Stop()
	if err := globalSyncBridge.EnsureStarted(); err != nil {
		t.Fatalf("restart sync bridge failed: %v", err)
	}
	if got := globalSyncBridge.currentToken(); got != extCfg.SyncToken {
		t.Fatalf("sync_token changed across restart: want %q got %q", extCfg.SyncToken, got)
	}
	info := extensionInfo()
	if !info.Running || !info.LocalExported || info.SyncPort <= 0 {
		t.Fatalf("unexpected extensionInfo after export+restart: %+v", info)
	}
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", info.SyncPort)
	syncURL := fmt.Sprintf("http://127.0.0.1:%d/sync", info.SyncPort)

	// 2. OPTIONS preflight returns 204 with CORS headers
	optReq, _ := http.NewRequest(http.MethodOptions, syncURL, nil)
	optReq.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	optResp, err := http.DefaultClient.Do(optReq)
	if err != nil {
		t.Fatalf("OPTIONS /sync failed: %v", err)
	}
	_ = optResp.Body.Close()
	if optResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS, got %d", optResp.StatusCode)
	}
	if acao := optResp.Header.Get("Access-Control-Allow-Origin"); acao != "chrome-extension://abcdefghijklmnop" {
		t.Fatalf("unexpected CORS Allow-Origin: %q", acao)
	}

	// 3. GET /health rejects missing/wrong token with 403 and accepts valid token with 200
	badHealthReq, _ := http.NewRequest(http.MethodGet, healthURL, nil)
	badHealthReq.Header.Set("X-Sync-Token", "wrong-token")
	badHealthResp, err := http.DefaultClient.Do(badHealthReq)
	if err != nil {
		t.Fatalf("GET /health bad token failed: %v", err)
	}
	_ = badHealthResp.Body.Close()
	if badHealthResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid token on /health, got %d", badHealthResp.StatusCode)
	}

	goodHealthReq, _ := http.NewRequest(http.MethodGet, healthURL, nil)
	goodHealthReq.Header.Set("X-Sync-Token", extCfg.SyncToken)
	goodHealthResp, err := http.DefaultClient.Do(goodHealthReq)
	if err != nil {
		t.Fatalf("GET /health valid token failed: %v", err)
	}
	healthBody, _ := io.ReadAll(goodHealthResp.Body)
	_ = goodHealthResp.Body.Close()
	if goodHealthResp.StatusCode != http.StatusOK || !strings.Contains(string(healthBody), `"version":"2.1.0"`) {
		t.Fatalf("unexpected /health response: status=%d body=%s", goodHealthResp.StatusCode, string(healthBody))
	}

	// 4. POST /sync rejects bad token with 403
	badSyncReq, _ := http.NewRequest(http.MethodPost, syncURL, bytes.NewBufferString(`{"cookies":[]}`))
	badSyncReq.Header.Set("Content-Type", "application/json")
	badSyncReq.Header.Set("X-Sync-Token", "invalid")
	badSyncResp, err := http.DefaultClient.Do(badSyncReq)
	if err != nil {
		t.Fatalf("POST /sync bad token failed: %v", err)
	}
	_ = badSyncResp.Body.Close()
	if badSyncResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for invalid token on /sync, got %d", badSyncResp.StatusCode)
	}

	// 5. POST /sync with valid cookies & GamerTag dedupe (stubbing remote Boq probe)
	probeTag := "PlayerAlpha"
	probeCookieAccountFn = func(_ context.Context, _ pluginConfig, _ playgroundAccount) (*accountProbeInfo, error) {
		return &accountProbeInfo{
			GamerTag:        probeTag,
			Tier:            2,
			IsG1Subscriber:  true,
			QuotaMicros:     250000,
			NextRefreshTime: "2026-12-30T00:00:00Z",
		}, nil
	}

	postSync := func(label, psidVal string) (int, string, playgroundAccount) {
		payload, _ := json.Marshal(map[string]any{
			"label": label,
			"cookies": []map[string]any{
				{"name": "__Secure-1PSID", "value": psidVal, "domain": ".google"},
				{"name": "SID", "value": "SID_SECRET_VALUE_9999", "domain": "playground.google"},
			},
		})
		req, _ := http.NewRequest(http.MethodPost, syncURL, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Sync-Token", extCfg.SyncToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /sync failed: %v", err)
		}
		rawResp, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var parsed struct {
			OK          bool              `json:"ok"`
			CookieCount int               `json:"cookie_count"`
			Verified    bool              `json:"verified"`
			Account     playgroundAccount `json:"account"`
		}
		_ = json.Unmarshal(rawResp, &parsed)
		if resp.StatusCode == http.StatusOK && (!parsed.OK || !parsed.Verified || parsed.CookieCount != 2) {
			t.Fatalf("unexpected /sync 200 payload: %s", string(rawResp))
		}
		return resp.StatusCode, string(rawResp), parsed.Account
	}

	// First sync without label -> defaults label to GamerTag, never leaks raw cookies
	code1, raw1, acc1 := postSync("", "RAW_SECRET_PSID_FIRST_1111")
	if code1 != http.StatusOK {
		t.Fatalf("first /sync failed: status=%d body=%s", code1, raw1)
	}
	if strings.Contains(raw1, "RAW_SECRET_PSID_FIRST") || strings.Contains(raw1, "SID_SECRET_VALUE") {
		t.Fatalf("/sync leaked raw cookie value: %s", raw1)
	}
	if acc1.Label != "PlayerAlpha" || acc1.GamerTag != "PlayerAlpha" {
		t.Fatalf("expected label/gamer_tag PlayerAlpha, got %+v", acc1)
	}

	// Second sync with same GamerTag (different case) and empty label -> updates in-place (no duplicate!)
	probeTag = "playeralpha"
	code2, raw2, acc2 := postSync("", "RAW_SECRET_PSID_SECOND_2222")
	if code2 != http.StatusOK {
		t.Fatalf("second /sync failed: status=%d body=%s", code2, raw2)
	}
	if acc2.ID != acc1.ID {
		t.Fatalf("expected in-place GamerTag dedupe keeping ID %q, got %q", acc1.ID, acc2.ID)
	}
	if list := globalAccounts.List(defaultPluginConfig()); len(list) != 1 {
		t.Fatalf("expected 1 account after GamerTag dedupe, got %d", len(list))
	}
	if !strings.Contains(acc2.CookiePreview, "...2222") {
		t.Fatalf("expected refreshed cookie preview ending in 2222, got %q", acc2.CookiePreview)
	}

	// Third sync with explicit label -> still 1 account, label updated
	code3, raw3, acc3 := postSync("主号", "RAW_SECRET_PSID_THIRD_3333")
	if code3 != http.StatusOK {
		t.Fatalf("third /sync failed: status=%d body=%s", code3, raw3)
	}
	if acc3.ID != acc1.ID || acc3.Label != "主号" {
		t.Fatalf("expected updated label on same ID %q, got %+v", acc1.ID, acc3)
	}
	if list := globalAccounts.List(defaultPluginConfig()); len(list) != 1 {
		t.Fatalf("expected 1 account after labeled re-sync, got %d", len(list))
	}

	// 6. plugin.shutdown cleanly stops the localhost listener
	if _, err := handleMethod("plugin.shutdown", nil); err != nil {
		t.Fatalf("plugin.shutdown error: %v", err)
	}
	running, _, _ := globalSyncBridge.snapshot()
	if running {
		t.Fatal("expected sync bridge to stop after plugin.shutdown")
	}
}
