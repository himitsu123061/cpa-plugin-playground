package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestRegistrationAndModels(t *testing.T) {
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
	if env.Result.Metadata.Version != "2.0.0" {
		t.Fatalf("expected version 2.0.0, got %q", env.Result.Metadata.Version)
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

	// 3a. JSON array (EditThisCookie / Cookie-Editor) with domain filtering
	jsonArr := `[
		{"name":"__Secure-1PSID","value":"` + fakePSID + `","domain":".google.com"},
		{"name":"SID","value":"` + fakeSID + `","domain":"playground.google"},
		{"name":"UNRELATED","value":"dropme","domain":".example.com"}
	]`
	hdr, format, count, err = parseCookieInput(jsonArr)
	if err != nil || format != "json" || count != 2 || strings.Contains(hdr, "UNRELATED") {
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
		globalAccounts.mu.Lock()
		globalAccounts.loaded = false
		globalAccounts.accounts = nil
		globalAccounts.mu.Unlock()
	})

	// 1. management.register includes v2.0.0 routes and /panel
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

	// 3. /status and /accounts MUST NOT leak raw cookies or proxy passwords
	for _, path := range []string{
		"/v0/management/plugins/playground/status",
		"/v0/management/plugins/playground/accounts",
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
		if !strings.Contains(bodyStr, "__Secure-1PSID=...XYZ9") {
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
