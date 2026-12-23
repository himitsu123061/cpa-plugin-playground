package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	authTypeCookie = "cookie"
	authTypeCDP    = "cdp"

	playgroundCreateURL = "https://playground.google/create?engine=playground"
)

// playgroundAccount is the API-safe representation of a Playground account.
// Raw Cookie is intentionally marked json:"-" so it can NEVER be serialized
// into management API responses.
type playgroundAccount struct {
	ID              string `json:"id"`
	Label           string `json:"label"`
	AuthType        string `json:"auth_type"` // "cookie" (default) or "cdp"
	Cookie          string `json:"-"`         // NEVER exposed in API JSON
	CookiePreview   string `json:"cookie_preview,omitempty"`
	ProxyURL        string `json:"proxy_url,omitempty"`
	CDPURL          string `json:"cdp_url,omitempty"`
	Port            int    `json:"port,omitempty"`
	ProfileDir      string `json:"profile_dir,omitempty"`
	Managed         bool   `json:"managed"` // true if launched & owned by this plugin
	Enabled         bool   `json:"enabled"`
	GamerTag        string `json:"gamer_tag,omitempty"`
	Tier            int    `json:"tier,omitempty"`
	IsG1Subscriber  bool   `json:"is_g1_subscriber,omitempty"`
	QuotaMicros     int64  `json:"quota_micros"`
	QuotaPercent    string `json:"quota_percent,omitempty"`
	NextRefreshTime string `json:"next_refresh_time,omitempty"`
	Status          string `json:"status"` // "ready", "cookie_expired", "waiting_login", "offline", "error", "unknown"
	LastError       string `json:"last_error,omitempty"`
	LastCheckedAt   string `json:"last_checked_at,omitempty"`
	CreatedAt       string `json:"created_at,omitempty"`
}

// storedAccount is only used for 0600 local disk persistence in accounts.json.
type storedAccount struct {
	ID              string `json:"id"`
	Label           string `json:"label"`
	AuthType        string `json:"auth_type,omitempty"`
	Cookie          string `json:"cookie,omitempty"`
	CookiePreview   string `json:"cookie_preview,omitempty"`
	ProxyURL        string `json:"proxy_url,omitempty"`
	CDPURL          string `json:"cdp_url,omitempty"`
	Port            int    `json:"port,omitempty"`
	ProfileDir      string `json:"profile_dir,omitempty"`
	Managed         bool   `json:"managed"`
	Enabled         bool   `json:"enabled"`
	GamerTag        string `json:"gamer_tag,omitempty"`
	Tier            int    `json:"tier,omitempty"`
	IsG1Subscriber  bool   `json:"is_g1_subscriber,omitempty"`
	QuotaMicros     int64  `json:"quota_micros"`
	QuotaPercent    string `json:"quota_percent,omitempty"`
	NextRefreshTime string `json:"next_refresh_time,omitempty"`
	Status          string `json:"status"`
	LastError       string `json:"last_error,omitempty"`
	LastCheckedAt   string `json:"last_checked_at,omitempty"`
	CreatedAt       string `json:"created_at,omitempty"`
}

func (a *playgroundAccount) toStored() storedAccount {
	return storedAccount{
		ID:              a.ID,
		Label:           a.Label,
		AuthType:        a.AuthType,
		Cookie:          a.Cookie,
		CookiePreview:   a.CookiePreview,
		ProxyURL:        a.ProxyURL,
		CDPURL:          a.CDPURL,
		Port:            a.Port,
		ProfileDir:      a.ProfileDir,
		Managed:         a.Managed,
		Enabled:         a.Enabled,
		GamerTag:        a.GamerTag,
		Tier:            a.Tier,
		IsG1Subscriber:  a.IsG1Subscriber,
		QuotaMicros:     a.QuotaMicros,
		QuotaPercent:    a.QuotaPercent,
		NextRefreshTime: a.NextRefreshTime,
		Status:          a.Status,
		LastError:       a.LastError,
		LastCheckedAt:   a.LastCheckedAt,
		CreatedAt:       a.CreatedAt,
	}
}

func (s storedAccount) toAccount() *playgroundAccount {
	authType := strings.ToLower(strings.TrimSpace(s.AuthType))
	if authType == "" {
		if strings.TrimSpace(s.Cookie) != "" {
			authType = authTypeCookie
		} else {
			authType = authTypeCDP
		}
	}
	preview := s.CookiePreview
	if authType == authTypeCookie && strings.TrimSpace(s.Cookie) != "" {
		preview = maskCookiePreview(s.Cookie)
	}
	return &playgroundAccount{
		ID:              s.ID,
		Label:           s.Label,
		AuthType:        authType,
		Cookie:          s.Cookie,
		CookiePreview:   preview,
		ProxyURL:        strings.TrimSpace(s.ProxyURL),
		CDPURL:          strings.TrimSpace(s.CDPURL),
		Port:            s.Port,
		ProfileDir:      s.ProfileDir,
		Managed:         s.Managed,
		Enabled:         s.Enabled,
		GamerTag:        s.GamerTag,
		Tier:            s.Tier,
		IsG1Subscriber:  s.IsG1Subscriber,
		QuotaMicros:     s.QuotaMicros,
		QuotaPercent:    s.QuotaPercent,
		NextRefreshTime: s.NextRefreshTime,
		Status:          s.Status,
		LastError:       s.LastError,
		LastCheckedAt:   s.LastCheckedAt,
		CreatedAt:       s.CreatedAt,
	}
}

// sanitizeView returns a copy safe for API responses (no raw cookies, masked proxy creds).
func (a playgroundAccount) sanitizeView() playgroundAccount {
	out := a
	out.Cookie = ""
	if out.AuthType == authTypeCookie && out.CookiePreview == "" && a.Cookie != "" {
		out.CookiePreview = maskCookiePreview(a.Cookie)
	}
	if out.ProxyURL != "" {
		out.ProxyURL = maskProxyURL(out.ProxyURL)
	}
	return out
}

type importCookieResult struct {
	DetectedFormat string            `json:"detected_format"`
	CookieCount    int               `json:"cookie_count"`
	Verified       bool              `json:"verified"`
	Warning        string            `json:"warning,omitempty"`
	Account        playgroundAccount `json:"account"`
}

type accountStore struct {
	mu       sync.Mutex
	accounts []*playgroundAccount
	loaded   bool
	rrCursor atomic.Uint64
}

var (
	globalAccounts       = &accountStore{}
	probeCookieAccountFn = func(ctx context.Context, cfg pluginConfig, acc playgroundAccount) (*accountProbeInfo, error) {
		return globalBoqEngine.ProbeAccount(ctx, cfg, acc)
	}
)

func pluginDataDir() string {
	if override := strings.TrimSpace(os.Getenv("PLAYGROUND_DATA_DIR")); override != "" {
		return override
	}
	if runtime.GOOS == "windows" {
		if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
			return filepath.Join(base, "cpa-plugin-playground")
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(os.TempDir(), "cpa-plugin-playground")
	}
	return filepath.Join(home, ".config", "cpa-plugin-playground")
}

func accountsFilePath() string {
	return filepath.Join(pluginDataDir(), "accounts.json")
}

func randomShortID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "pg-" + hex.EncodeToString(b[:])
}

func (s *accountStore) ensureLoadedLocked(cfg pluginConfig) {
	if s.loaded {
		return
	}
	s.loaded = true
	data, err := os.ReadFile(accountsFilePath())
	if err == nil && len(data) > 0 {
		var list []storedAccount
		if err := json.Unmarshal(data, &list); err == nil {
			s.accounts = make([]*playgroundAccount, 0, len(list))
			for _, item := range list {
				s.accounts = append(s.accounts, item.toAccount())
			}
		}
	}
	// Only auto-seed a legacy default CDP entry when explicitly running in cdp mode.
	if len(s.accounts) == 0 && cfg.Mode == "cdp" && cfg.CDPURL != "" {
		s.accounts = append(s.accounts, &playgroundAccount{
			ID:        "default",
			Label:     "默认 CDP 会话",
			AuthType:  authTypeCDP,
			CDPURL:    cfg.CDPURL,
			Managed:   false,
			Enabled:   true,
			Status:    "unknown",
			CreatedAt: time.Now().Format(time.RFC3339),
		})
		_ = s.saveLocked()
	}
}

func (s *accountStore) saveLocked() error {
	dir := pluginDataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	stored := make([]storedAccount, 0, len(s.accounts))
	for _, a := range s.accounts {
		stored = append(stored, a.toStored())
	}
	raw, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(accountsFilePath(), raw, 0o600)
}

func (s *accountStore) List(cfg pluginConfig) []playgroundAccount {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked(cfg)
	out := make([]playgroundAccount, 0, len(s.accounts))
	for _, a := range s.accounts {
		out = append(out, a.sanitizeView())
	}
	return out
}

func (s *accountStore) GetRawByID(cfg pluginConfig, id string) (playgroundAccount, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked(cfg)
	for _, a := range s.accounts {
		if a.ID == id {
			return *a, true
		}
	}
	return playgroundAccount{}, false
}

func (s *accountStore) AddManual(cfg pluginConfig, label, cdpURL string) (playgroundAccount, error) {
	cdpURL = strings.TrimRight(strings.TrimSpace(cdpURL), "/")
	if cdpURL == "" {
		return playgroundAccount{}, errors.New("cdp_url 不能为空")
	}
	if !strings.HasPrefix(cdpURL, "http://") && !strings.HasPrefix(cdpURL, "https://") {
		cdpURL = "http://" + cdpURL
	}
	label = strings.TrimSpace(label)
	if label == "" {
		label = cdpURL
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked(cfg)
	for _, a := range s.accounts {
		if a.AuthType == authTypeCDP && strings.EqualFold(a.CDPURL, cdpURL) {
			a.Label = label
			a.Enabled = true
			_ = s.saveLocked()
			return a.sanitizeView(), nil
		}
	}
	acc := &playgroundAccount{
		ID:        randomShortID(),
		Label:     label,
		AuthType:  authTypeCDP,
		CDPURL:    cdpURL,
		Managed:   false,
		Enabled:   true,
		Status:    "unknown",
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	s.accounts = append(s.accounts, acc)
	_ = s.saveLocked()
	return acc.sanitizeView(), nil
}

func validateProxyURL(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	u, err := url.Parse(p)
	if err != nil {
		return "", fmt.Errorf("无效的代理地址 proxy_url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
		return "", fmt.Errorf("不支持的代理协议 %q（支持 http / https / socks5）", u.Scheme)
	}
	if u.Host == "" {
		return "", errors.New("代理地址缺少主机名与端口")
	}
	return p, nil
}

func maskProxyURL(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	u, err := url.Parse(p)
	if err != nil || u.User == nil {
		return p
	}
	u.User = url.User("redacted")
	return u.String()
}

// ImportCookie parses multi-format cookie input (cURL bash/cmd/PowerShell, raw Cookie header,
// JSON/StorageState, Netscape cookies.txt, or bare __Secure-1PSID), stores it securely (0600),
// and immediately probes Playground over pure HTTP for gamerTag and live quota.
func (s *accountStore) ImportCookie(
	ctx context.Context,
	cfg pluginConfig,
	id, label, rawInput, proxyURL string,
) (importCookieResult, error) {
	normalizedCookie, detectedFormat, count, err := parseCookieInput(rawInput)
	if err != nil {
		return importCookieResult{}, err
	}
	cleanProxy, err := validateProxyURL(proxyURL)
	if err != nil {
		return importCookieResult{}, err
	}

	preview := maskCookiePreview(normalizedCookie)
	label = strings.TrimSpace(label)
	id = strings.TrimSpace(id)

	// If updating an existing account and user kept the masked proxy_url unchanged,
	// preserve the original unmasked proxy_url (including credentials).
	effectiveProxy := cleanProxy
	if id != "" {
		if existing, ok := s.GetRawByID(cfg, id); ok {
			if cleanProxy != "" && existing.ProxyURL != "" && cleanProxy == maskProxyURL(existing.ProxyURL) {
				effectiveProxy = existing.ProxyURL
			}
		}
	}

	// Build a temporary account to probe before finalizing label/status (never hold lock over network I/O).
	probeAcc := playgroundAccount{
		ID:            id,
		Label:         label,
		AuthType:      authTypeCookie,
		Cookie:        normalizedCookie,
		CookiePreview: preview,
		ProxyURL:      effectiveProxy,
	}
	if probeAcc.ID == "" {
		probeAcc.ID = randomShortID()
	}

	// Reset cached boq session for this ID if updating an existing account.
	globalBoqEngine.DropAccount(probeAcc.ID)

	probeCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	probe, probeErr := probeCookieAccountFn(probeCtx, cfg, probeAcc)

	probedGamerTag := ""
	if probeErr == nil && probe != nil {
		probedGamerTag = strings.TrimSpace(probe.GamerTag)
	}

	s.mu.Lock()
	s.ensureLoadedLocked(cfg)

	var target *playgroundAccount
	if id != "" {
		for _, a := range s.accounts {
			if a.ID == id {
				target = a
				break
			}
		}
	}
	// When no explicit ID was given and probe verified a non-empty GamerTag,
	// update the matching cookie account in-place to prevent duplicate entries on re-sync.
	if target == nil && id == "" && probedGamerTag != "" {
		for _, a := range s.accounts {
			if a.AuthType == authTypeCookie && strings.EqualFold(strings.TrimSpace(a.GamerTag), probedGamerTag) {
				target = a
				break
			}
		}
	}
	// If updating by matching label when no explicit ID (or GamerTag match) was supplied.
	if target == nil && label != "" {
		for _, a := range s.accounts {
			if a.AuthType == authTypeCookie && strings.EqualFold(strings.TrimSpace(a.Label), label) {
				target = a
				break
			}
		}
	}

	nowStr := time.Now().Format(time.RFC3339)
	if target == nil {
		finalLabel := label
		if finalLabel == "" && probedGamerTag != "" {
			finalLabel = probedGamerTag
		}
		if finalLabel == "" {
			finalLabel = fmt.Sprintf("Playground Cookie #%d", len(s.accounts)+1)
		}
		target = &playgroundAccount{
			ID:        probeAcc.ID,
			Label:     finalLabel,
			AuthType:  authTypeCookie,
			Enabled:   true,
			CreatedAt: nowStr,
		}
		s.accounts = append(s.accounts, target)
	} else {
		if label != "" {
			target.Label = label
		} else if strings.TrimSpace(target.Label) == "" && probedGamerTag != "" {
			target.Label = probedGamerTag
		}
		target.AuthType = authTypeCookie
		target.Enabled = true
		if target.ID != probeAcc.ID {
			globalBoqEngine.DropAccount(target.ID)
			globalBoqEngine.DropAccount(probeAcc.ID)
		}
	}

	target.Cookie = normalizedCookie
	target.CookiePreview = preview
	if cleanProxy == "" && id == "" && target.ProxyURL != "" {
		// Preserve existing per-account proxy when re-syncing without specifying a new proxy.
	} else if cleanProxy != "" && target.ProxyURL != "" && cleanProxy == maskProxyURL(target.ProxyURL) {
		// Keep existing credentials intact
	} else {
		target.ProxyURL = effectiveProxy
	}
	applyProbeToAccountLocked(target, probe, probeErr)
	_ = s.saveLocked()
	view := target.sanitizeView()
	s.mu.Unlock()

	res := importCookieResult{
		DetectedFormat: detectedFormat,
		CookieCount:    count,
		Verified:       probeErr == nil,
		Account:        view,
	}
	if probeErr != nil {
		res.Warning = probeErr.Error()
	}
	return res, nil
}

func (s *accountStore) Toggle(cfg pluginConfig, id string, enabled bool) (playgroundAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked(cfg)
	for _, a := range s.accounts {
		if a.ID == id {
			a.Enabled = enabled
			_ = s.saveLocked()
			return a.sanitizeView(), nil
		}
	}
	return playgroundAccount{}, fmt.Errorf("未找到账号: %s", id)
}

func (s *accountStore) Delete(cfg pluginConfig, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked(cfg)
	for i, a := range s.accounts {
		if a.ID == id {
			s.accounts = append(s.accounts[:i], s.accounts[i+1:]...)
			globalBoqEngine.DropAccount(id)
			return s.saveLocked()
		}
	}
	return fmt.Errorf("未找到账号: %s", id)
}

func applyProbeToAccountLocked(a *playgroundAccount, probe *accountProbeInfo, probeErr error) {
	a.LastCheckedAt = time.Now().Format(time.RFC3339)
	if probeErr != nil {
		msg := probeErr.Error()
		low := strings.ToLower(msg)
		if a.AuthType == authTypeCookie {
			if errors.Is(probeErr, errCookieExpired) ||
				strings.Contains(low, "cookie") ||
				strings.Contains(low, "login") ||
				strings.Contains(low, "登录") ||
				strings.Contains(low, "unauthenticated") ||
				strings.Contains(low, "401") {
				a.Status = "cookie_expired"
			} else {
				a.Status = "error"
			}
		} else {
			if strings.Contains(low, "connect") || strings.Contains(low, "refused") {
				a.Status = "offline"
			} else {
				a.Status = "waiting_login"
			}
		}
		a.LastError = msg
		return
	}
	a.Status = "ready"
	a.LastError = ""
	if probe != nil {
		if probe.GamerTag != "" {
			a.GamerTag = probe.GamerTag
		}
		a.Tier = probe.Tier
		a.IsG1Subscriber = probe.IsG1Subscriber
		a.QuotaMicros = probe.QuotaMicros
		a.QuotaPercent = fmt.Sprintf("%.4f%%", float64(probe.QuotaMicros)/1_000_000.0)
		a.NextRefreshTime = probe.NextRefreshTime
	}
}

func (s *accountStore) UpdateProbe(id string, probe *accountProbeInfo, probeErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.accounts {
		if a.ID != id {
			continue
		}
		applyProbeToAccountLocked(a, probe, probeErr)
		_ = s.saveLocked()
		return
	}
}

// ActiveCandidates returns enabled accounts ordered by round-robin starting point.
// Raw Cookie values are retained in the returned slice strictly for internal execution;
// callers MUST NOT serialize ActiveCandidates directly into HTTP responses.
func (s *accountStore) ActiveCandidates(cfg pluginConfig, preferredAccountID string) []playgroundAccount {
	s.mu.Lock()
	s.ensureLoadedLocked(cfg)

	preferredAccountID = strings.TrimSpace(preferredAccountID)
	if preferredAccountID != "" {
		for _, a := range s.accounts {
			if a.ID == preferredAccountID {
				cp := *a
				s.mu.Unlock()
				return []playgroundAccount{cp}
			}
		}
		s.mu.Unlock()
		return nil
	}

	var healthy []playgroundAccount
	var degraded []playgroundAccount
	for _, a := range s.accounts {
		if !a.Enabled {
			continue
		}
		if cfg.Mode == "cdp" && a.AuthType != authTypeCDP {
			continue
		}
		if a.AuthType == authTypeCookie {
			if strings.TrimSpace(a.Cookie) == "" {
				continue
			}
		} else {
			if strings.TrimSpace(a.CDPURL) == "" {
				continue
			}
		}
		if a.Status == "cookie_expired" || a.Status == "offline" {
			degraded = append(degraded, *a)
		} else {
			healthy = append(healthy, *a)
		}
	}
	s.mu.Unlock()

	rotate := func(list []playgroundAccount) []playgroundAccount {
		if len(list) <= 1 {
			return list
		}
		start := int(s.rrCursor.Add(1)-1) % len(list)
		out := make([]playgroundAccount, 0, len(list))
		out = append(out, list[start:]...)
		out = append(out, list[:start]...)
		return out
	}

	combined := append(rotate(healthy), degraded...)
	if len(combined) == 0 && cfg.Mode == "cdp" && cfg.CDPURL != "" {
		return []playgroundAccount{{
			ID:       "fallback",
			Label:    "Config CDP",
			AuthType: authTypeCDP,
			CDPURL:   cfg.CDPURL,
			Enabled:  true,
		}}
	}
	return combined
}

// ---------------------------------------------------------------------------
// Multi-format Cookie / cURL / JSON / StorageState / Netscape Parser
// ---------------------------------------------------------------------------

type cookiePair struct {
	Name   string
	Value  string
	Weight int
}

var (
	psCookieRegex = regexp.MustCompile(`(?i)System\.Net\.Cookie\(\s*["']([^"']+)["']\s*,\s*["']([^"']*)["']`)
	psHeaderRegex = regexp.MustCompile(`(?i)["']cookie["']\s*=\s*["']([^"']+)["']`)
)

func googleDomainWeight(domain string) int {
	d := strings.ToLower(strings.TrimSpace(domain))
	if d == "" {
		return 2
	}
	if d == "playground.google" || d == ".playground.google" || strings.HasSuffix(d, ".playground.google") {
		return 4
	}
	if d == ".google" || d == "google" {
		return 3
	}
	if d == ".google.com" || d == "google.com" {
		return 2
	}
	if strings.HasSuffix(d, ".google.com") || strings.Contains(d, ".google.") || strings.HasSuffix(d, ".google") {
		return 1
	}
	return 0
}

func normalizeCookiePairs(pairs []cookiePair) (string, int, error) {
	if len(pairs) == 0 {
		return "", 0, errors.New("未在输入内容中解析到任何有效 Cookie")
	}

	order := make([]string, 0, len(pairs))
	values := make(map[string]cookiePair, len(pairs))

	for _, p := range pairs {
		name := strings.TrimSpace(p.Name)
		val := strings.TrimSpace(p.Value)
		if name == "" || val == "" {
			continue
		}
		// Strip accidental CR/LF or trailing semicolons to keep HTTP header strictly valid.
		name = strings.NewReplacer("\r", "", "\n", "").Replace(name)
		val = strings.NewReplacer("\r", "", "\n", "").Replace(val)
		val = strings.TrimRight(val, ";")
		if strings.ContainsAny(name, " \t;=") {
			continue
		}
		w := p.Weight
		if w <= 0 {
			w = 2
		}
		if existing, ok := values[name]; ok {
			if w >= existing.Weight {
				values[name] = cookiePair{Name: name, Value: val, Weight: w}
			}
		} else {
			order = append(order, name)
			values[name] = cookiePair{Name: name, Value: val, Weight: w}
		}
	}

	if len(order) == 0 {
		return "", 0, errors.New("未能提取到有效的 Cookie 键值对")
	}

	// Verify at least one Google authentication cookie is present.
	authKeys := []string{
		"__Secure-1PSID",
		"__Secure-3PSID",
		"SID",
		"SAPISID",
		"HSID",
		"SSID",
		"__Secure-1PAPISID",
		"__Secure-3PAPISID",
	}
	hasAuth := false
	for _, k := range authKeys {
		if _, ok := values[k]; ok {
			hasAuth = true
			break
		}
	}
	if !hasAuth {
		return "", 0, errors.New("缺少 Google 登录态核心 Cookie（如 __Secure-1PSID / SID / SAPISID），请确认在已登录 playground.google 的标签页复制请求")
	}

	parts := make([]string, 0, len(order))
	for _, name := range order {
		p := values[name]
		parts = append(parts, p.Name+"="+p.Value)
	}
	return strings.Join(parts, "; "), len(parts), nil
}

func parseCookieHeaderString(raw string) []cookiePair {
	s := strings.TrimSpace(raw)
	// If user pasted multiple HTTP headers, locate the Cookie: line.
	if strings.Contains(s, "\n") {
		for _, line := range strings.Split(s, "\n") {
			trimmed := strings.TrimSpace(line)
			if len(trimmed) > 7 && strings.EqualFold(trimmed[:7], "cookie:") {
				s = strings.TrimSpace(trimmed[7:])
				break
			}
		}
	}
	if len(s) > 7 && strings.EqualFold(s[:7], "cookie:") {
		s = strings.TrimSpace(s[7:])
	}
	// Strip wrapping quotes if present.
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}

	var segments []string
	if strings.Contains(s, ";") {
		segments = strings.Split(s, ";")
	} else if strings.Contains(s, "\n") {
		segments = strings.Split(s, "\n")
	} else {
		segments = []string{s}
	}

	out := make([]cookiePair, 0, len(segments))
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		idx := strings.IndexByte(seg, '=')
		if idx <= 0 {
			continue
		}
		out = append(out, cookiePair{
			Name:   strings.TrimSpace(seg[:idx]),
			Value:  strings.TrimSpace(seg[idx+1:]),
			Weight: 2,
		})
	}
	return out
}

func unescapeWindowsCmdCurl(s string) string {
	// Join cmd caret line continuations: ^\r\n or ^\n
	s = strings.ReplaceAll(s, "^\r\n", " ")
	s = strings.ReplaceAll(s, "^\n", " ")
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '^' && i+1 < len(s) {
			i++
			b.WriteByte(s[i])
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func splitShellTokens(input string) []string {
	// Join bash backslash line continuations
	s := strings.ReplaceAll(input, "\\\r\n", " ")
	s = strings.ReplaceAll(s, "\\\n", " ")

	var tokens []string
	var cur strings.Builder
	inToken := false
	i := 0
	for i < len(s) {
		ch := s[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
			i++
			continue
		}
		inToken = true
		if ch == '$' && i+1 < len(s) && s[i+1] == '\'' {
			// ANSI-C quoting $'...'
			i += 2
			for i < len(s) && s[i] != '\'' {
				if s[i] == '\\' && i+1 < len(s) {
					i++
					cur.WriteByte(s[i])
				} else {
					cur.WriteByte(s[i])
				}
				i++
			}
			if i < len(s) && s[i] == '\'' {
				i++
			}
			continue
		}
		if ch == '\'' {
			i++
			for i < len(s) && s[i] != '\'' {
				cur.WriteByte(s[i])
				i++
			}
			if i < len(s) && s[i] == '\'' {
				i++
			}
			continue
		}
		if ch == '"' {
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) && (s[i+1] == '"' || s[i+1] == '\\' || s[i+1] == '$') {
					i++
					cur.WriteByte(s[i])
				} else {
					cur.WriteByte(s[i])
				}
				i++
			}
			if i < len(s) && s[i] == '"' {
				i++
			}
			continue
		}
		if ch == '\\' && i+1 < len(s) {
			i++
			cur.WriteByte(s[i])
			i++
			continue
		}
		cur.WriteByte(ch)
		i++
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

func extractFromCurl(raw string) ([]cookiePair, bool) {
	trimmed := strings.TrimSpace(raw)
	low := strings.ToLower(trimmed)

	// PowerShell Copy-as-PowerShell support
	if strings.Contains(low, "invoke-webrequest") || strings.Contains(low, "system.net.cookie") {
		var pairs []cookiePair
		for _, m := range psCookieRegex.FindAllStringSubmatch(trimmed, -1) {
			if len(m) >= 3 {
				pairs = append(pairs, cookiePair{Name: m[1], Value: m[2], Weight: 2})
			}
		}
		if len(pairs) > 0 {
			return pairs, true
		}
		if m := psHeaderRegex.FindStringSubmatch(trimmed); len(m) >= 2 {
			return parseCookieHeaderString(m[1]), true
		}
	}

	if !strings.HasPrefix(low, "curl ") && !strings.HasPrefix(low, "curl.exe ") && !strings.HasPrefix(low, "curl\t") {
		return nil, false
	}

	work := trimmed
	if strings.Contains(work, "^\"") || strings.Contains(work, "^\n") || strings.Contains(work, "^\r\n") {
		work = unescapeWindowsCmdCurl(work)
	}
	tokens := splitShellTokens(work)
	var bestCookie string
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		switch tok {
		case "-b", "--cookie":
			if i+1 < len(tokens) {
				i++
				cand := strings.TrimSpace(tokens[i])
				if len(cand) > len(bestCookie) {
					bestCookie = cand
				}
			}
		case "-H", "--header":
			if i+1 < len(tokens) {
				i++
				hdr := strings.TrimSpace(tokens[i])
				if len(hdr) > 7 && strings.EqualFold(hdr[:7], "cookie:") {
					cand := strings.TrimSpace(hdr[7:])
					if len(cand) > len(bestCookie) {
						bestCookie = cand
					}
				}
			}
		default:
			if strings.HasPrefix(tok, "--cookie=") {
				cand := strings.TrimSpace(strings.TrimPrefix(tok, "--cookie="))
				if len(cand) > len(bestCookie) {
					bestCookie = cand
				}
			} else if strings.HasPrefix(tok, "-b") && len(tok) > 2 {
				cand := strings.TrimSpace(tok[2:])
				if len(cand) > len(bestCookie) {
					bestCookie = cand
				}
			}
		}
	}
	if bestCookie == "" {
		return nil, true
	}
	return parseCookieHeaderString(bestCookie), true
}

type jsonCookieItem struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
}

func extractFromJSON(raw string) ([]cookiePair, bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "{") {
		return nil, false
	}

	convertList := func(items []jsonCookieItem) []cookiePair {
		pairs := make([]cookiePair, 0, len(items))
		for _, it := range items {
			w := googleDomainWeight(it.Domain)
			if w == 0 {
				continue
			}
			pairs = append(pairs, cookiePair{Name: it.Name, Value: it.Value, Weight: w})
		}
		return pairs
	}

	if strings.HasPrefix(trimmed, "[") {
		var list []jsonCookieItem
		if err := json.Unmarshal([]byte(trimmed), &list); err == nil {
			return convertList(list), true
		}
		return nil, false
	}

	// Playwright StorageState or wrapper object: {"cookies": [...]}
	var wrapper struct {
		Cookies []jsonCookieItem `json:"cookies"`
	}
	if err := json.Unmarshal([]byte(trimmed), &wrapper); err == nil && len(wrapper.Cookies) > 0 {
		return convertList(wrapper.Cookies), true
	}

	// Flat JSON object: {"__Secure-1PSID": "...", "__Secure-1PSIDTS": "..."}
	var kv map[string]any
	if err := json.Unmarshal([]byte(trimmed), &kv); err == nil && len(kv) > 0 {
		pairs := make([]cookiePair, 0, len(kv))
		for k, v := range kv {
			if s, ok := v.(string); ok {
				pairs = append(pairs, cookiePair{Name: k, Value: s, Weight: 2})
			}
		}
		if len(pairs) > 0 {
			return pairs, true
		}
	}
	return nil, false
}

func extractFromNetscape(raw string) ([]cookiePair, bool) {
	hasHeader := strings.Contains(raw, "Netscape HTTP Cookie") || strings.Contains(raw, "#HttpOnly_")
	var pairs []cookiePair
	tabLines := 0

	scanner := bufio.NewScanner(strings.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#HttpOnly_") {
			line = strings.TrimPrefix(line, "#HttpOnly_")
		} else if strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.SplitN(line, "\t", 7)
		if len(cols) < 7 {
			continue
		}
		tabLines++
		w := googleDomainWeight(cols[0])
		if w == 0 {
			continue
		}
		pairs = append(pairs, cookiePair{
			Name:   cols[5],
			Value:  cols[6],
			Weight: w,
		})
	}
	if !hasHeader && tabLines == 0 {
		return nil, false
	}
	return pairs, true
}

// parseCookieInput auto-detects and normalizes Google cookies from:
//   - DevTools Copy as cURL (bash / cmd / PowerShell)
//   - EditThisCookie / Cookie-Editor JSON array or Playwright StorageState JSON
//   - Netscape cookies.txt
//   - Raw Cookie header / "a=b; c=d" / multi-line KEY=VAL
//   - Bare __Secure-1PSID token paste
func parseCookieInput(raw string) (cookieHeader string, format string, count int, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", 0, errors.New("输入内容不能为空，请粘贴 cURL、Cookie 头、JSON 或 __Secure-1PSID")
	}

	if pairs, matched := extractFromCurl(trimmed); matched {
		if len(pairs) == 0 {
			return "", "curl", 0, errors.New("检测到 cURL/PowerShell 命令，但未找到 Cookie 请求头（-H 'cookie: ...' 或 -b '...'）")
		}
		hdr, n, err := normalizeCookiePairs(pairs)
		return hdr, "curl", n, err
	}

	if pairs, matched := extractFromJSON(trimmed); matched {
		hdr, n, err := normalizeCookiePairs(pairs)
		return hdr, "json", n, err
	}

	if pairs, matched := extractFromNetscape(trimmed); matched {
		hdr, n, err := normalizeCookiePairs(pairs)
		return hdr, "netscape", n, err
	}

	// Bare __Secure-1PSID token (no '=' and no ';' and no whitespace)
	if !strings.ContainsAny(trimmed, "=;\r\n \t") && len(trimmed) >= 16 {
		hdr, n, err := normalizeCookiePairs([]cookiePair{{
			Name:   "__Secure-1PSID",
			Value:  trimmed,
			Weight: 2,
		}})
		return hdr, "token", n, err
	}

	pairs := parseCookieHeaderString(trimmed)
	hdr, n, err := normalizeCookiePairs(pairs)
	if err != nil {
		return "", "cookie_header", 0, err
	}
	return hdr, "cookie_header", n, nil
}

// maskCookiePreview returns a safe summary such as "__Secure-1PSID=...a1b2 (12 cookies)".
func maskCookiePreview(cookieHeader string) string {
	pairs := parseCookieHeaderString(cookieHeader)
	if len(pairs) == 0 {
		return ""
	}
	byName := make(map[string]string, len(pairs))
	for _, p := range pairs {
		byName[p.Name] = p.Value
	}
	primaryName := pairs[0].Name
	primaryVal := pairs[0].Value
	for _, k := range []string{"__Secure-1PSID", "SAPISID", "SID", "__Secure-3PSID"} {
		if v, ok := byName[k]; ok && v != "" {
			primaryName = k
			primaryVal = v
			break
		}
	}
	masked := "****"
	if len(primaryVal) > 8 {
		masked = "..." + primaryVal[len(primaryVal)-4:]
	}
	return fmt.Sprintf("%s=%s (%d cookies)", primaryName, masked, len(pairs))
}

// ---------------------------------------------------------------------------
// OS Default Browser Launcher (NO isolated profile, reuses user's signed-in Chrome)
// ---------------------------------------------------------------------------

func openURLInDefaultBrowser(targetURL string) error {
	targetURL = strings.TrimSpace(targetURL)
	if targetURL == "" {
		targetURL = playgroundCreateURL
	}
	if !strings.HasPrefix(targetURL, "https://playground.google") {
		return errors.New("仅允许打开 https://playground.google 链接")
	}

	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	case "darwin":
		cmd = exec.Command("open", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开系统默认浏览器失败: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// ---------------------------------------------------------------------------
// Legacy Local Chrome Binary Discovery & Isolated Persistent Launch (CDP mode)
// ---------------------------------------------------------------------------

func findLocalChromeBinary() string {
	for _, envKey := range []string{"PLAYGROUND_CHROME_PATH", "CHROME_PATH", "BROWSER_PATH"} {
		if v := strings.TrimSpace(os.Getenv(envKey)); v != "" {
			if info, err := os.Stat(v); err == nil && !info.IsDir() {
				return v
			}
		}
	}

	var candidates []string
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "windows":
		roots := []string{
			os.Getenv("ProgramFiles"),
			os.Getenv("ProgramFiles(x86)"),
			os.Getenv("LocalAppData"),
		}
		rels := []string{
			`Google\Chrome\Application\chrome.exe`,
			`Chromium\Application\chrome.exe`,
			`Microsoft\Edge\Application\msedge.exe`,
			`BraveSoftware\Brave-Browser\Application\brave.exe`,
		}
		for _, r := range roots {
			if strings.TrimSpace(r) == "" {
				continue
			}
			for _, rel := range rels {
				candidates = append(candidates, filepath.Join(r, rel))
			}
		}
	case "darwin":
		rels := []string{
			"Google Chrome.app/Contents/MacOS/Google Chrome",
			"Chromium.app/Contents/MacOS/Chromium",
			"Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"Brave Browser.app/Contents/MacOS/Brave Browser",
		}
		for _, rel := range rels {
			candidates = append(candidates, filepath.Join("/Applications", rel))
			if home != "" {
				candidates = append(candidates, filepath.Join(home, "Applications", rel))
			}
		}
	default:
		candidates = append(candidates,
			"/usr/bin/google-chrome",
			"/usr/bin/google-chrome-stable",
			"/usr/bin/chromium",
			"/usr/bin/chromium-browser",
			"/snap/bin/chromium",
			"/usr/bin/microsoft-edge",
		)
	}

	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c
		}
	}
	for _, bin := range []string{"google-chrome", "chromium", "chrome", "msedge"} {
		if p, err := exec.LookPath(bin); err == nil && p != "" {
			return p
		}
	}
	return ""
}

func isPortFree(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

func pickFreeDebugPort(usedPorts map[int]bool) int {
	for p := 9223; p <= 9299; p++ {
		if usedPorts[p] {
			continue
		}
		if isPortFree(p) {
			return p
		}
	}
	return 9223
}

func launchChromeWindow(port int, profileDir string) error {
	chromeExe := findLocalChromeBinary()
	if chromeExe == "" {
		return errors.New("未在本机找到 Chrome / Edge / Chromium，请安装 Chrome 或设置环境变量 PLAYGROUND_CHROME_PATH")
	}
	if err := os.MkdirAll(profileDir, 0o755); err != nil {
		return fmt.Errorf("创建独立浏览器目录失败: %w", err)
	}
	cmd := exec.Command(
		chromeExe,
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--user-data-dir="+profileDir,
		"--no-first-run",
		"--no-default-browser-check",
		playgroundCreateURL,
	)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 Chrome 失败: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (s *accountStore) LaunchNewBrowserLogin(cfg pluginConfig, label string) (playgroundAccount, error) {
	s.mu.Lock()
	s.ensureLoadedLocked(cfg)
	used := make(map[int]bool)
	for _, a := range s.accounts {
		if a.Port > 0 {
			used[a.Port] = true
		}
	}
	port := pickFreeDebugPort(used)
	id := randomShortID()
	profileDir := filepath.Join(pluginDataDir(), "profiles", id)
	label = strings.TrimSpace(label)
	if label == "" {
		label = fmt.Sprintf("Playground CDP (%d)", port)
	}
	s.mu.Unlock()

	if err := launchChromeWindow(port, profileDir); err != nil {
		return playgroundAccount{}, err
	}

	acc := &playgroundAccount{
		ID:         id,
		Label:      label,
		AuthType:   authTypeCDP,
		CDPURL:     fmt.Sprintf("http://127.0.0.1:%d", port),
		Port:       port,
		ProfileDir: profileDir,
		Managed:    true,
		Enabled:    true,
		Status:     "waiting_login",
		CreatedAt:  time.Now().Format(time.RFC3339),
	}
	s.mu.Lock()
	s.accounts = append(s.accounts, acc)
	_ = s.saveLocked()
	view := acc.sanitizeView()
	s.mu.Unlock()
	return view, nil
}

func (s *accountStore) RelaunchManagedBrowser(cfg pluginConfig, id string) (playgroundAccount, error) {
	s.mu.Lock()
	s.ensureLoadedLocked(cfg)
	var target *playgroundAccount
	used := make(map[int]bool)
	for _, a := range s.accounts {
		if a.Port > 0 {
			used[a.Port] = true
		}
		if a.ID == id {
			target = a
		}
	}
	if target == nil {
		s.mu.Unlock()
		return playgroundAccount{}, fmt.Errorf("未找到账号: %s", id)
	}
	if target.AuthType == authTypeCookie {
		s.mu.Unlock()
		return playgroundAccount{}, errors.New("纯 HTTP Cookie 账号无需启动浏览器窗口")
	}
	if target.ProfileDir == "" {
		target.ProfileDir = filepath.Join(pluginDataDir(), "profiles", target.ID)
		target.Managed = true
	}
	port := target.Port
	if port <= 0 {
		port = pickFreeDebugPort(used)
		target.Port = port
		target.CDPURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	}
	profileDir := target.ProfileDir
	s.mu.Unlock()

	if isPortFree(port) {
		if err := launchChromeWindow(port, profileDir); err != nil {
			return playgroundAccount{}, err
		}
	}

	s.mu.Lock()
	target.Status = "waiting_login"
	target.LastError = ""
	_ = s.saveLocked()
	res := target.sanitizeView()
	s.mu.Unlock()
	return res, nil
}

func (s *accountStore) RefreshAccount(ctx context.Context, cfg pluginConfig, id string) (playgroundAccount, error) {
	acc, ok := s.GetRawByID(cfg, id)
	if !ok {
		return playgroundAccount{}, fmt.Errorf("未找到账号: %s", id)
	}

	var probe *accountProbeInfo
	var err error
	if acc.AuthType == authTypeCookie {
		probe, err = globalBoqEngine.ProbeAccount(ctx, cfg, acc)
	} else {
		probe, err = globalEngine.ProbeAccount(ctx, acc.CDPURL)
	}
	s.UpdateProbe(id, probe, err)

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.accounts {
		if a.ID == id {
			return a.sanitizeView(), nil
		}
	}
	return playgroundAccount{}, fmt.Errorf("未找到账号: %s", id)
}

func (s *accountStore) RefreshAll(ctx context.Context, cfg pluginConfig) []playgroundAccount {
	list := s.List(cfg)
	out := make([]playgroundAccount, 0, len(list))
	for _, acc := range list {
		pctx, cancel := context.WithTimeout(ctx, 18*time.Second)
		updated, err := s.RefreshAccount(pctx, cfg, acc.ID)
		cancel()
		if err == nil {
			out = append(out, updated)
		} else {
			out = append(out, acc)
		}
	}
	return out
}
