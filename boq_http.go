package main

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
)

// ---------------------------------------------------------------------------
// Verified Google Playground Boq batchexecute RPC IDs & Constants
// (Cross-checked against PlaygroundUi mAdAdd JS bundle & live wire capture)
// ---------------------------------------------------------------------------

const (
	boqOrigin           = "https://playground.google"
	boqBatchExecuteURL  = "https://playground.google/_/PlaygroundUi/data/batchexecute"
	boqBootstrapURL     = "https://playground.google/create?engine=playground"
	boqUserAgent        = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/136.0.0.0 Safari/537.36"
	boqDefaultBuildLbl  = "boq_play-games-playground-ui_20261216.15_p2"
	boqModeHTMLAgency   = 5 // GAME_DESIGN_MODE_UI_HTML_BEYOND_AGENCY
	boqRoleUser         = 1
	boqRoleAgent        = 2
	boqPollInterval     = 2 * time.Second
	boqBootstrapTTL     = 25 * time.Minute

	rpcGetG1UserInfo        = "kSPtJc"
	rpcCreateGame           = "RqkZSb"
	rpcDeleteGame           = "HCXSRb"
	rpcCallAgent            = "m0P7Dd"
	rpcListGameChatMessages = "qElg0d"
	rpcListCreatedGames     = "cS8TWd"
	rpcGetGamerProfile      = "siktbb"
)

var (
	errCookieExpired = errors.New("Google 登录态已失效或 Cookie 已过期，请重新导入 Cookie")

	reWIZSNlM0e = regexp.MustCompile(`"SNlM0e"\s*:\s*"([^"]+)"`)
	reWIZFdrFJe = regexp.MustCompile(`"FdrFJe"\s*:\s*"([^"]+)"`)
	reWIZcfb2h  = regexp.MustCompile(`"cfb2h"\s*:\s*"([^"]+)"`)
)

// boqRPCError represents an application-level or transport-level Boq RPC error frame.
type boqRPCError struct {
	RPCID   string
	Code    int
	Message string
}

func (e *boqRPCError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("boq rpc %s error (code=%d): %s", e.RPCID, e.Code, e.Message)
	}
	return fmt.Sprintf("boq rpc %s error (code=%d)", e.RPCID, e.Code)
}

func (e *boqRPCError) isAuthError() bool {
	// gRPC 7 = PERMISSION_DENIED (live-verified on unauth kSPtJc), 16 = UNAUTHENTICATED, 3 = INVALID_ARGUMENT (stale CSRF)
	return e.Code == 7 || e.Code == 16
}

// ---------------------------------------------------------------------------
// Closure jspb JSON-Array Readers (1-based protobuf fieldNum -> 0-based index,
// with trailing sparse extension object {"<fieldNum>": val} support)
// ---------------------------------------------------------------------------

func jspbGet(arr []any, fieldNum int) any {
	if len(arr) == 0 || fieldNum <= 0 {
		return nil
	}
	idx := fieldNum - 1
	lastIdx := len(arr) - 1
	if ext, ok := arr[lastIdx].(map[string]any); ok {
		if idx < lastIdx {
			return arr[idx]
		}
		if v, exists := ext[strconv.Itoa(fieldNum)]; exists {
			return v
		}
		return nil
	}
	if idx < len(arr) {
		return arr[idx]
	}
	return nil
}

func jspbArray(arr []any, fieldNum int) []any {
	v := jspbGet(arr, fieldNum)
	if v == nil {
		return nil
	}
	if sub, ok := v.([]any); ok {
		return sub
	}
	return nil
}

func jspbString(arr []any, fieldNum int) string {
	v := jspbGet(arr, fieldNum)
	if v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return ""
	}
}

func jspbBool(arr []any, fieldNum int) bool {
	v := jspbGet(arr, fieldNum)
	if v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case json.Number:
		n, _ := t.Int64()
		return n != 0
	default:
		return false
	}
}

func jspbInt64(arr []any, fieldNum int) int64 {
	v := jspbGet(arr, fieldNum)
	if v == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n
		}
		if f, err := t.Float64(); err == nil {
			return int64(f)
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64); err == nil {
			return n
		}
	}
	return 0
}

func jspbTimestamp(arr []any, fieldNum int) (int64, int64, bool) {
	ts := jspbArray(arr, fieldNum)
	if len(ts) == 0 {
		return 0, 0, false
	}
	sec := jspbInt64(ts, 1)
	nanos := jspbInt64(ts, 2)
	if sec == 0 && nanos == 0 {
		return 0, 0, false
	}
	return sec, nanos, true
}

func formatServedModelName(code int) string {
	switch code {
	case 1:
		return "GEMINI_MODEL_FLASH"
	case 2:
		return "GEMINI_MODEL_PRO"
	case 3:
		return "GEMINI_MODEL_ARGON"
	default:
		if code == 0 {
			return ""
		}
		return strconv.Itoa(code)
	}
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// ---------------------------------------------------------------------------
// rt=c Chunked Batchexecute Response Parser (UTF-16 code unit length framing)
// ---------------------------------------------------------------------------

func parseBatchExecuteFrames(body []byte) ([][]any, error) {
	s := string(body)
	// Strip XSSI prefix ")]}'\n\n"
	if strings.HasPrefix(s, ")]}'") {
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			s = s[nl+1:]
		}
	}
	s = strings.TrimLeft(s, "\r\n")
	if strings.TrimSpace(s) == "" {
		return nil, errors.New("empty batchexecute response")
	}

	var allFrames [][]any
	parseChunkJSON := func(chunk string) bool {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" || !strings.HasPrefix(chunk, "[") {
			return false
		}
		dec := json.NewDecoder(strings.NewReader(chunk))
		dec.UseNumber()
		var frames [][]any
		if err := dec.Decode(&frames); err != nil {
			return false
		}
		allFrames = append(allFrames, frames...)
		return true
	}

	// Primary path: rt=c UTF-16 code-unit length-prefixed chunks (matches Closure _.lpa).
	u16 := utf16.Encode([]rune(s))
	pos := 0
	for pos < len(u16) {
		for pos < len(u16) && (u16[pos] == '\r' || u16[pos] == '\n' || u16[pos] == ' ' || u16[pos] == '\t') {
			pos++
		}
		if pos >= len(u16) {
			break
		}
		// If chunk begins with '[', this response is unframed JSON (non-rt=c).
		if u16[pos] == '[' {
			rest := string(utf16.Decode(u16[pos:]))
			if parseChunkJSON(rest) {
				break
			}
		}
		// Read decimal length up to '\n'
		numStart := pos
		for pos < len(u16) && u16[pos] >= '0' && u16[pos] <= '9' {
			pos++
		}
		if pos == numStart {
			// Skip unrecognized line and try next
			for pos < len(u16) && u16[pos] != '\n' {
				pos++
			}
			continue
		}
		lenStr := string(utf16.Decode(u16[numStart:pos]))
		chunkLen, err := strconv.Atoi(lenStr)
		if err != nil || chunkLen <= 0 {
			for pos < len(u16) && u16[pos] != '\n' {
				pos++
			}
			continue
		}
		// Advance to '\n' (handle optional '\r' before '\n')
		if pos < len(u16) && u16[pos] == '\r' {
			pos++
		}
		if pos >= len(u16) || u16[pos] != '\n' {
			continue
		}
		// Per Google Boq spec: chunkLen includes the '\n' at pos.
		end := pos + chunkLen
		if end > len(u16) {
			end = len(u16)
		}
		chunkStr := string(utf16.Decode(u16[pos:end]))
		if parseChunkJSON(chunkStr) {
			pos = end
			continue
		}
		// Fallback: read until end of current line in case CRLF/proxy shifted UTF-16 count by 1-2 units.
		lineStart := pos + 1
		lineEnd := lineStart
		for lineEnd < len(u16) && u16[lineEnd] != '\n' {
			lineEnd++
		}
		if lineEnd > lineStart {
			_ = parseChunkJSON(string(utf16.Decode(u16[lineStart:lineEnd])))
		}
		pos = lineEnd
	}

	// Secondary line-based fallback if UTF-16 framing produced nothing.
	if len(allFrames) == 0 {
		for _, line := range strings.Split(s, "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "[") {
				_ = parseChunkJSON(trimmed)
			}
		}
	}

	if len(allFrames) == 0 {
		return nil, errors.New("no valid batchexecute frames decoded")
	}
	return allFrames, nil
}

func extractBatchExecuteResult(body []byte, targetRPCID string) ([]any, error) {
	frames, err := parseBatchExecuteFrames(body)
	if err != nil {
		return nil, err
	}

	var transportErr *boqRPCError
	for _, frame := range frames {
		if len(frame) < 2 {
			continue
		}
		tag, _ := frame[0].(string)
		if tag == "er" {
			code := 0
			if len(frame) > 5 {
				code = extractBoqErrorCode(frame[5])
			}
			if code == 0 && len(frame) > 2 {
				code = extractBoqErrorCode(frame[2])
			}
			transportErr = &boqRPCError{RPCID: targetRPCID, Code: code, Message: "batchexecute transport error frame"}
			continue
		}
		if tag != "wrb.fr" {
			continue
		}
		rpcID, _ := frame[1].(string)
		if rpcID != targetRPCID {
			continue
		}
		// Check slot 5 for Boq RPC error proto array (e.g. [7] = PERMISSION_DENIED)
		if len(frame) > 5 && frame[5] != nil {
			code := extractBoqErrorCode(frame[5])
			rawErr, _ := json.Marshal(frame[5])
			return nil, &boqRPCError{
				RPCID:   targetRPCID,
				Code:    code,
				Message: string(rawErr),
			}
		}
		if len(frame) <= 2 || frame[2] == nil {
			return []any{}, nil
		}
		payloadStr, ok := frame[2].(string)
		if !ok {
			if arr, okArr := frame[2].([]any); okArr {
				return arr, nil
			}
			return nil, fmt.Errorf("unexpected wrb.fr payload type for %s", targetRPCID)
		}
		payloadStr = strings.TrimSpace(payloadStr)
		if payloadStr == "" || payloadStr == "null" {
			return []any{}, nil
		}
		dec := json.NewDecoder(strings.NewReader(payloadStr))
		dec.UseNumber()
		var parsed []any
		if err := dec.Decode(&parsed); err != nil {
			return nil, fmt.Errorf("decode %s jspb payload: %w", targetRPCID, err)
		}
		return parsed, nil
	}

	if transportErr != nil {
		return nil, transportErr
	}
	return nil, fmt.Errorf("rpc %s frame not found in batchexecute response", targetRPCID)
}

func extractBoqErrorCode(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case json.Number:
		n, _ := t.Int64()
		return int(n)
	case []any:
		if len(t) > 0 {
			return extractBoqErrorCode(t[0])
		}
	}
	return 0
}

// ---------------------------------------------------------------------------
// Per-Account Pure Go HTTP Boq Client
// ---------------------------------------------------------------------------

type boqClient struct {
	accountID   string
	cookie      string
	proxyURL    string
	httpClient  *http.Client
	bootstrapMu sync.Mutex

	stateMu        sync.RWMutex
	at             string // SNlM0e
	fSid           string // FdrFJe
	bl             string // cfb2h
	bootstrappedAt time.Time

	reqSeq atomic.Int64
}

func newBoqClient(accountID, cookie, proxyURL string) (*boqClient, error) {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	if strings.TrimSpace(proxyURL) != "" {
		u, err := url.Parse(strings.TrimSpace(proxyURL))
		if err != nil {
			return nil, fmt.Errorf("invalid proxy_url: %w", err)
		}
		tr.Proxy = http.ProxyURL(u)
	}

	hc := &http.Client{
		Transport: tr,
		Timeout:   45 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			host := strings.ToLower(req.URL.Host)
			if strings.Contains(host, "accounts.google.") || strings.Contains(req.URL.Path, "ServiceLogin") {
				return errCookieExpired
			}
			if len(via) >= 6 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}

	var seedBytes [4]byte
	_, _ = rand.Read(seedBytes[:])
	seed := int64(binary.LittleEndian.Uint32(seedBytes[:])%89000) + 10000

	c := &boqClient{
		accountID:  accountID,
		cookie:     cookie,
		proxyURL:   strings.TrimSpace(proxyURL),
		httpClient: hc,
	}
	c.reqSeq.Store(seed)
	return c, nil
}

func (c *boqClient) nextReqID() int64 {
	return c.reqSeq.Add(100000)
}

func (c *boqClient) getSessionState() (at, fSid, bl string, fresh bool) {
	c.stateMu.RLock()
	defer c.stateMu.RUnlock()
	fresh = c.at != "" && time.Since(c.bootstrappedAt) < boqBootstrapTTL
	return c.at, c.fSid, c.bl, fresh
}

func parseBootstrapHTML(html string) (at, fSid, bl string) {
	if m := reWIZSNlM0e.FindStringSubmatch(html); len(m) >= 2 {
		at = m[1]
	}
	if m := reWIZFdrFJe.FindStringSubmatch(html); len(m) >= 2 {
		fSid = m[1]
	}
	if m := reWIZcfb2h.FindStringSubmatch(html); len(m) >= 2 {
		bl = m[1]
	}
	return at, fSid, bl
}

func (c *boqClient) bootstrap(ctx context.Context, force bool) error {
	if !force {
		if _, _, _, fresh := c.getSessionState(); fresh {
			return nil
		}
	}

	c.bootstrapMu.Lock()
	defer c.bootstrapMu.Unlock()

	if !force {
		if _, _, _, fresh := c.getSessionState(); fresh {
			return nil
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, boqBootstrapURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", boqUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9,zh-CN;q=0.8")
	req.Header.Set("Cookie", c.cookie)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, errCookieExpired) {
			return errCookieExpired
		}
		return fmt.Errorf("GET playground bootstrap failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.Request != nil && resp.Request.URL != nil {
		finalHost := strings.ToLower(resp.Request.URL.Host)
		if strings.Contains(finalHost, "accounts.google.") || strings.Contains(resp.Request.URL.Path, "ServiceLogin") {
			return errCookieExpired
		}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errCookieExpired
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("bootstrap HTTP %d", resp.StatusCode)
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return fmt.Errorf("read bootstrap HTML: %w", err)
	}
	at, fSid, bl := parseBootstrapHTML(string(bodyBytes))
	if at == "" {
		return errCookieExpired
	}
	if bl == "" {
		bl = boqDefaultBuildLbl
	}

	c.stateMu.Lock()
	c.at = at
	c.fSid = fSid
	c.bl = bl
	c.bootstrappedAt = time.Now()
	c.stateMu.Unlock()
	return nil
}

func (c *boqClient) doRPCOnce(ctx context.Context, rpcID string, payload any) ([]any, int, error) {
	at, fSid, bl, _ := c.getSessionState()
	if bl == "" {
		bl = boqDefaultBuildLbl
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, fmt.Errorf("marshal %s payload: %w", rpcID, err)
	}
	outerReq := [][][]any{{
		{rpcID, string(payloadBytes), nil, "generic"},
	}}
	fReqBytes, err := json.Marshal(outerReq)
	if err != nil {
		return nil, 0, err
	}

	q := url.Values{}
	q.Set("rpcids", rpcID)
	q.Set("source-path", "/create")
	if fSid != "" {
		q.Set("f.sid", fSid)
	}
	q.Set("bl", bl)
	q.Set("hl", "en")
	q.Set("soc-app", "1")
	q.Set("soc-platform", "1")
	q.Set("soc-device", "1")
	q.Set("_reqid", strconv.FormatInt(c.nextReqID(), 10))
	q.Set("rt", "c")

	form := url.Values{}
	form.Set("f.req", string(fReqBytes))
	if at != "" {
		form.Set("at", at)
	}

	endpoint := boqBatchExecuteURL + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	req.Header.Set("X-Same-Domain", "1")
	req.Header.Set("Origin", boqOrigin)
	req.Header.Set("Referer", boqBootstrapURL)
	req.Header.Set("User-Agent", boqUserAgent)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9,zh-CN;q=0.8")
	req.Header.Set("Cookie", c.cookie)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if errors.Is(err, errCookieExpired) {
			return nil, 401, errCookieExpired
		}
		return nil, 0, fmt.Errorf("POST batchexecute %s: %w", rpcID, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 8*1024*1024))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read batchexecute %s response: %w", rpcID, err)
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, fmt.Errorf("batchexecute %s HTTP %d", rpcID, resp.StatusCode)
	}

	arr, err := extractBatchExecuteResult(respBody, rpcID)
	return arr, resp.StatusCode, err
}

// Call executes a single batchexecute RPC, automatically bootstrapping CSRF tokens
// and retrying once on HTTP 400/401/403 or Boq auth/token errors.
func (c *boqClient) Call(ctx context.Context, rpcID string, payload any) ([]any, error) {
	if err := c.bootstrap(ctx, false); err != nil {
		return nil, err
	}

	arr, status, err := c.doRPCOnce(ctx, rpcID, payload)
	if err == nil {
		return arr, nil
	}

	shouldRetry := status == http.StatusBadRequest ||
		status == http.StatusUnauthorized ||
		status == http.StatusForbidden
	var rpcErr *boqRPCError
	if errors.As(err, &rpcErr) && (rpcErr.isAuthError() || rpcErr.Code == 3 || rpcErr.Code == 0) {
		shouldRetry = true
	}
	if !shouldRetry {
		return nil, err
	}

	// Force-refresh SNlM0e / f.sid / bl and retry once.
	if bErr := c.bootstrap(ctx, true); bErr != nil {
		return nil, bErr
	}
	arr2, status2, err2 := c.doRPCOnce(ctx, rpcID, payload)
	if err2 == nil {
		return arr2, nil
	}
	if status2 == http.StatusUnauthorized || status2 == http.StatusForbidden {
		return nil, fmt.Errorf("%w (%v)", errCookieExpired, err2)
	}
	var rpcErr2 *boqRPCError
	if errors.As(err2, &rpcErr2) && rpcErr2.isAuthError() {
		return nil, fmt.Errorf("%w (%v)", errCookieExpired, err2)
	}
	return nil, err2
}

// ---------------------------------------------------------------------------
// High-Level Playground RPC Wrappers
// ---------------------------------------------------------------------------

type g1UserInfoParsed struct {
	IsG1Subscriber           bool
	Tier                     int
	QuotaMicros              int64
	NextRefreshTime          string
	IsEligibleForUpgrade     bool
	IsG1Outage               bool
	IsQuotaPromotionEnabled  bool
}

func (c *boqClient) GetG1UserInfo(ctx context.Context) (*g1UserInfoParsed, error) {
	resp, err := c.Call(ctx, rpcGetG1UserInfo, []any{})
	if err != nil {
		return nil, err
	}
	ui := jspbArray(resp, 1)
	qs := jspbArray(ui, 3)

	nextRefresh := ""
	if sec, nanos, ok := jspbTimestamp(qs, 3); ok {
		nextRefresh = time.Unix(sec, nanos).UTC().Format(time.RFC3339)
	}
	return &g1UserInfoParsed{
		IsG1Subscriber:          jspbBool(ui, 1),
		Tier:                    int(jspbInt64(ui, 2)),
		QuotaMicros:             jspbInt64(qs, 1),
		NextRefreshTime:         nextRefresh,
		IsEligibleForUpgrade:    jspbBool(ui, 4),
		IsG1Outage:              jspbBool(ui, 5),
		IsQuotaPromotionEnabled: jspbBool(ui, 6),
	}, nil
}

func (c *boqClient) GetGamerTag(ctx context.Context) string {
	// Primary RPC: GetGamerProfileUi (siktbb) -> [0]=gamer_profile -> [0]=gamer_tag
	if resp, err := c.Call(ctx, rpcGetGamerProfile, []any{}); err == nil {
		profile := jspbArray(resp, 1)
		if tag := strings.TrimSpace(jspbString(profile, 1)); tag != "" {
			return tag
		}
	}
	// Fallback RPC: ListCreatedGamesUi (cS8TWd) -> [3]=author_info -> [0]=gamer_tag
	if resp, err := c.Call(ctx, rpcListCreatedGames, []any{1}); err == nil {
		authorInfo := jspbArray(resp, 4)
		if tag := strings.TrimSpace(jspbString(authorInfo, 1)); tag != "" {
			return tag
		}
		// Or inspect first game's author_info (#14)
		games := jspbArray(resp, 1)
		if len(games) > 0 {
			if cg, ok := games[0].([]any); ok {
				game := jspbArray(cg, 1)
				ga := jspbArray(game, 14)
				if tag := strings.TrimSpace(jspbString(ga, 1)); tag != "" {
					return tag
				}
			}
		}
	}
	return ""
}

func (c *boqClient) CreateGame(ctx context.Context, seedPrompt, templateName string) (string, error) {
	if strings.TrimSpace(templateName) == "" {
		templateName = "casual"
	}
	seed := strings.TrimSpace(seedPrompt)
	if seed == "" {
		seed = defaultCreateGameSeed
	}
	reqPayload := []any{
		boqModeHTMLAgency,
		truncateRunes(seed, 512),
		[]any{templateName},
	}
	resp, err := c.Call(ctx, rpcCreateGame, reqPayload)
	if err != nil {
		return "", err
	}
	gameID := strings.TrimSpace(jspbString(resp, 1))
	if gameID == "" {
		return "", errors.New("CreateGameUi returned empty game_id")
	}
	return gameID, nil
}

func (c *boqClient) DeleteGame(ctx context.Context, gameID string) error {
	gid := strings.TrimSpace(gameID)
	if gid == "" {
		return nil
	}
	_, err := c.Call(ctx, rpcDeleteGame, []any{gid})
	return err
}

type callAgentResult struct {
	RequestID               string
	InsufficientQuota       bool
	QuotaServiceUnavailable bool
}

func (c *boqClient) CallAgent(
	ctx context.Context,
	gameID, userPrompt, templateName string,
	modelEnum int,
	buildConfirmed, skipBrainstorm bool,
) (*callAgentResult, error) {
	if strings.TrimSpace(templateName) == "" {
		templateName = "casual"
	}
	var buildConfirmedVal any
	if buildConfirmed {
		buildConfirmedVal = true
	}
	reqPayload := []any{
		gameID,            // #1 game_id
		userPrompt,        // #2 user_prompt
		[]string{},        // #3 user_asset_ids
		"",                // #4 selected_agent_asset_id
		nil,               // #5 unused
		templateName,      // #6 template_name
		modelEnum,         // #7 gemini_model (1=Flash/Helium, 2=Pro, 3=Argon/Neon)
		nil,               // #8 gdd
		buildConfirmedVal, // #9 build_confirmed
		"en",              // #10 ui_locale
	}
	if skipBrainstorm {
		reqPayload = append(reqPayload, true) // #11 skip_brainstorm
	}

	resp, err := c.Call(ctx, rpcCallAgent, reqPayload)
	if err != nil {
		return nil, err
	}
	return &callAgentResult{
		RequestID:               jspbString(resp, 1),
		InsufficientQuota:       jspbGet(resp, 3) != nil,
		QuotaServiceUnavailable: jspbGet(resp, 4) != nil,
	}, nil
}

type boqChatMessage struct {
	Role        int
	Text        string
	GDD         string
	CreatedKey  string
	ServedModel string
}

func (c *boqClient) ListGameChatMessages(ctx context.Context, gameID string, pageSize int) ([]boqChatMessage, error) {
	if pageSize <= 0 {
		pageSize = 50
	}
	resp, err := c.Call(ctx, rpcListGameChatMessages, []any{gameID, pageSize})
	if err != nil {
		return nil, err
	}
	rawList := jspbArray(resp, 1)
	out := make([]boqChatMessage, 0, len(rawList))
	for _, item := range rawList {
		mArr, ok := item.([]any)
		if !ok {
			continue
		}
		sec, nanos, hasTS := jspbTimestamp(mArr, 6)
		tsKey := ""
		if hasTS {
			tsKey = fmt.Sprintf("%d:%d", sec, nanos)
		}
		out = append(out, boqChatMessage{
			Role:        int(jspbInt64(mArr, 1)),
			Text:        strings.TrimSpace(jspbString(mArr, 2)),
			GDD:         strings.TrimSpace(jspbString(mArr, 4)),
			CreatedKey:  tsKey,
			ServedModel: formatServedModelName(int(jspbInt64(mArr, 9))),
		})
	}
	return out, nil
}

func formatBoqChatReply(msg boqChatMessage) string {
	var parts []string
	if msg.Text != "" {
		parts = append(parts, msg.Text)
	}
	if msg.GDD != "" {
		parts = append(parts, "### Game Design Document\n"+msg.GDD)
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

// ---------------------------------------------------------------------------
// Pure Go HTTP Boq Engine (manages per-account clients & conversation reuse)
// ---------------------------------------------------------------------------

type boqEngine struct {
	mu           sync.Mutex
	clients      map[string]*boqClient
	sessionMap   map[string]string // accountID:prefixHash -> gameID
	sharedGameID map[string]string // accountID -> shared gameID
}

var globalBoqEngine = &boqEngine{
	clients:      make(map[string]*boqClient),
	sessionMap:   make(map[string]string),
	sharedGameID: make(map[string]string),
}

func (e *boqEngine) Reset() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.clients = make(map[string]*boqClient)
	e.sessionMap = make(map[string]string)
	e.sharedGameID = make(map[string]string)
}

func (e *boqEngine) DropAccount(accountID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.clients, accountID)
	delete(e.sharedGameID, accountID)
	prefix := accountID + ":"
	for k := range e.sessionMap {
		if strings.HasPrefix(k, prefix) {
			delete(e.sessionMap, k)
		}
	}
}

func (e *boqEngine) clientFor(cfg pluginConfig, acc playgroundAccount) (*boqClient, error) {
	if strings.TrimSpace(acc.Cookie) == "" {
		return nil, errors.New("账号缺少 Cookie 凭证")
	}
	effectiveProxy := strings.TrimSpace(acc.ProxyURL)
	if effectiveProxy == "" {
		effectiveProxy = strings.TrimSpace(cfg.ProxyURL)
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if existing, ok := e.clients[acc.ID]; ok {
		if existing.cookie == acc.Cookie && existing.proxyURL == effectiveProxy {
			return existing, nil
		}
	}
	cli, err := newBoqClient(acc.ID, acc.Cookie, effectiveProxy)
	if err != nil {
		return nil, err
	}
	e.clients[acc.ID] = cli
	return cli, nil
}

func (e *boqEngine) ProbeAccount(ctx context.Context, cfg pluginConfig, acc playgroundAccount) (*accountProbeInfo, error) {
	cli, err := e.clientFor(cfg, acc)
	if err != nil {
		return nil, err
	}
	if err := cli.bootstrap(ctx, true); err != nil {
		return nil, err
	}
	info, err := cli.GetG1UserInfo(ctx)
	if err != nil {
		return nil, err
	}
	gamerTag := cli.GetGamerTag(ctx)
	return &accountProbeInfo{
		GamerTag:        gamerTag,
		IsG1Subscriber:  info.IsG1Subscriber,
		Tier:            info.Tier,
		QuotaMicros:     info.QuotaMicros,
		NextRefreshTime: info.NextRefreshTime,
	}, nil
}

func (e *boqEngine) GetQuota(ctx context.Context, cfg pluginConfig, acc playgroundAccount) ([]byte, error) {
	cli, err := e.clientFor(cfg, acc)
	if err != nil {
		return nil, err
	}
	info, err := cli.GetG1UserInfo(ctx)
	if err != nil {
		return nil, err
	}
	accName := acc.Label
	if acc.GamerTag != "" {
		accName = acc.GamerTag
	}
	return json.Marshal(map[string]any{
		"ok":        true,
		"account":   accName,
		"auth_type": authTypeCookie,
		"data": map[string]any{
			"userInfo": map[string]any{
				"isG1Subscriber": info.IsG1Subscriber,
				"tier":           info.Tier,
				"quotaSummary": map[string]any{
					"quotaConsumedPercentMicros": info.QuotaMicros,
					"nextRefreshTime":            info.NextRefreshTime,
				},
			},
		},
	})
}

func (e *boqEngine) dispatchTurn(
	ctx context.Context,
	cli *boqClient,
	gameID, prompt, templateName string,
	modelEnum int,
	buildConfirmed, skipBrainstorm bool,
) (*cdpTurnResult, error) {
	gid := strings.TrimSpace(gameID)
	isFollowup := gid != ""
	if !isFollowup {
		var err error
		gid, err = cli.CreateGame(ctx, defaultCreateGameSeed, templateName)
		if err != nil {
			return nil, err
		}
	}

	baselineCount := 0
	baselineTimes := make(map[string]struct{})
	if isFollowup {
		if prevMsgs, err := cli.ListGameChatMessages(ctx, gid, 50); err == nil {
			for _, m := range prevMsgs {
				if m.Role == boqRoleAgent {
					baselineCount++
					if m.CreatedKey != "" {
						baselineTimes[m.CreatedKey] = struct{}{}
					}
				}
			}
		}
	}

	callRes, err := cli.CallAgent(ctx, gid, prompt, templateName, modelEnum, buildConfirmed, skipBrainstorm)
	if err != nil {
		return nil, err
	}
	if callRes.InsufficientQuota {
		return &cdpTurnResult{
			OK:        false,
			GameID:    gid,
			RequestID: callRes.RequestID,
			ErrorCode: "RESOURCE_EXHAUSTED",
			ErrorMsg:  "Playground 周配额已耗尽 (insufficient_quota_error)",
		}, nil
	}
	if callRes.QuotaServiceUnavailable {
		return &cdpTurnResult{
			OK:        false,
			GameID:    gid,
			RequestID: callRes.RequestID,
			ErrorCode: "QUOTA_UNAVAILABLE",
			ErrorMsg:  "Playground 配额服务暂时不可用 (quota_service_unavailable_error)",
		}, nil
	}

	// Poll ListGameChatMessagesUi every 2s until the new AGENT reply arrives.
	ticker := time.NewTicker(boqPollInterval)
	defer ticker.Stop()

	consecutivePollErrs := 0
	for {
		select {
		case <-ctx.Done():
			return &cdpTurnResult{
				OK:        false,
				GameID:    gid,
				RequestID: callRes.RequestID,
				ErrorCode: "TIMEOUT",
				ErrorMsg:  "等待 Playground 模型响应超时: " + ctx.Err().Error(),
			}, nil
		case <-ticker.C:
			msgs, pollErr := cli.ListGameChatMessages(ctx, gid, 50)
			if pollErr != nil {
				if errors.Is(pollErr, errCookieExpired) {
					return nil, pollErr
				}
				consecutivePollErrs++
				if consecutivePollErrs >= 5 {
					return nil, fmt.Errorf("poll ListGameChatMessagesUi failed repeatedly: %w", pollErr)
				}
				continue
			}
			consecutivePollErrs = 0

			var agentMsgs []boqChatMessage
			for _, m := range msgs {
				if m.Role == boqRoleAgent {
					agentMsgs = append(agentMsgs, m)
				}
			}
			var matched *boqChatMessage
			if len(agentMsgs) > baselineCount {
				last := agentMsgs[len(agentMsgs)-1]
				matched = &last
			} else if len(agentMsgs) > 0 {
				last := agentMsgs[len(agentMsgs)-1]
				if last.CreatedKey != "" {
					if _, existed := baselineTimes[last.CreatedKey]; !existed {
						matched = &last
					}
				}
			}
			if matched != nil {
				content := formatBoqChatReply(*matched)
				if content == "" {
					continue
				}
				return &cdpTurnResult{
					OK:          true,
					GameID:      gid,
					RequestID:   callRes.RequestID,
					Content:     content,
					ServedModel: matched.ServedModel,
				}, nil
			}
		}
	}
}

func (e *boqEngine) Chat(
	ctx context.Context,
	cfg pluginConfig,
	acc playgroundAccount,
	modelName string,
	chatReq openAIChatRequest,
) (*cdpTurnResult, error) {
	cli, err := e.clientFor(cfg, acc)
	if err != nil {
		return nil, &statusError{Code: "cookie_error", Msg: err.Error(), Status: 503}
	}

	modelEnum, ok := resolveModelEnum(modelName)
	if !ok {
		modelEnum = 1
	}
	templateName := strings.TrimSpace(chatReq.TemplateName)
	if templateName == "" {
		templateName = "casual"
	}

	gameID := strings.TrimSpace(chatReq.GameID)
	isFollowup := gameID != ""
	if !isFollowup && !chatReq.NewSession {
		e.mu.Lock()
		if pKey := conversationPrefixKey(chatReq.Messages); pKey != "" {
			if existing, found := e.sessionMap[acc.ID+":"+pKey]; found {
				gameID = existing
				isFollowup = true
			}
		}
		if !isFollowup && cfg.ReuseSingleGameID {
			if shared := e.sharedGameID[acc.ID]; shared != "" {
				gameID = shared
				isFollowup = true
			}
		}
		e.mu.Unlock()
	}

	cleanupDraft := func(gid string) {
		if strings.TrimSpace(gid) == "" {
			return
		}
		go func(id string) {
			delCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			_ = cli.DeleteGame(delCtx, id)
		}(gid)
	}

	res, err := executeWithAdaptiveRetries(
		ctx,
		cfg,
		chatReq.Messages,
		gameID,
		isFollowup,
		func(callCtx context.Context, gid, prompt string) (*cdpTurnResult, error) {
			return e.dispatchTurn(callCtx, cli, gid, prompt, templateName, modelEnum, chatReq.BuildConfirmed, chatReq.SkipBrainstorm)
		},
		cleanupDraft,
	)
	if err != nil {
		var se *statusError
		if errors.As(err, &se) {
			return nil, se
		}
		if errors.Is(err, errCookieExpired) {
			globalAccounts.UpdateProbe(acc.ID, nil, err)
			return nil, &statusError{Code: "cookie_expired", Msg: err.Error(), Status: 401}
		}
		return nil, &statusError{Code: "upstream_error", Msg: err.Error(), Status: 502}
	}

	accName := acc.Label
	if acc.GamerTag != "" {
		accName = acc.GamerTag
	}
	res.Account = accName
	res.AccountID = acc.ID
	res.AuthType = authTypeCookie

	if !res.OK {
		status := 502
		if res.ErrorCode == "RESOURCE_EXHAUSTED" {
			status = 429
		} else if res.ErrorCode == "TIMEOUT" {
			status = 504
		}
		return nil, &statusError{Code: res.ErrorCode, Msg: res.ErrorMsg, Status: status}
	}

	// Remember session for multi-turn reuse scoped per accountID (never cache refused/unsafe game IDs).
	if res.GameID != "" && !isGuardrailRefusal(res.Content) && !isUnsafeOrProcessingError(res.Content) {
		fullKey := acc.ID + ":" + hashMessages(chatReq.Messages, res.Content)
		e.mu.Lock()
		if cfg.ReuseSingleGameID && (e.sharedGameID[acc.ID] == "" || e.sharedGameID[acc.ID] == gameID) {
			e.sharedGameID[acc.ID] = res.GameID
		}
		e.sessionMap[fullKey] = res.GameID
		if len(e.sessionMap) > 300 {
			for k := range e.sessionMap {
				delete(e.sessionMap, k)
				break
			}
		}
		e.mu.Unlock()
	}

	return res, nil
}
