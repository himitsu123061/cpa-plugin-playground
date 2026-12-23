package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type playgroundAccount struct {
	ID              string `json:"id"`
	Label           string `json:"label"`
	CDPURL          string `json:"cdp_url"`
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
	Status          string `json:"status"` // "ready", "waiting_login", "offline", "error"
	LastError       string `json:"last_error,omitempty"`
	LastCheckedAt   string `json:"last_checked_at,omitempty"`
	CreatedAt       string `json:"created_at,omitempty"`
}

type accountStore struct {
	mu       sync.Mutex
	accounts []*playgroundAccount
	loaded   bool
	rrCursor atomic.Uint64
}

var globalAccounts = &accountStore{}

func pluginDataDir() string {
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
		var list []*playgroundAccount
		if err := json.Unmarshal(data, &list); err == nil {
			s.accounts = list
		}
	}
	// Ensure default configured cdp_url exists if no accounts yet
	if len(s.accounts) == 0 && cfg.CDPURL != "" {
		s.accounts = append(s.accounts, &playgroundAccount{
			ID:        "default",
			Label:     "默认 CDP 会话",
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
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(s.accounts, "", "  ")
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
		out = append(out, *a)
	}
	return out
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
		if strings.EqualFold(a.CDPURL, cdpURL) {
			a.Label = label
			a.Enabled = true
			_ = s.saveLocked()
			return *a, nil
		}
	}
	acc := &playgroundAccount{
		ID:        randomShortID(),
		Label:     label,
		CDPURL:    cdpURL,
		Managed:   false,
		Enabled:   true,
		Status:    "unknown",
		CreatedAt: time.Now().Format(time.RFC3339),
	}
	s.accounts = append(s.accounts, acc)
	_ = s.saveLocked()
	return *acc, nil
}

func (s *accountStore) Toggle(cfg pluginConfig, id string, enabled bool) (playgroundAccount, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked(cfg)
	for _, a := range s.accounts {
		if a.ID == id {
			a.Enabled = enabled
			_ = s.saveLocked()
			return *a, nil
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
			return s.saveLocked()
		}
	}
	return fmt.Errorf("未找到账号: %s", id)
}

func (s *accountStore) UpdateProbe(id string, probe *accountProbeInfo, probeErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.accounts {
		if a.ID != id {
			continue
		}
		a.LastCheckedAt = time.Now().Format(time.RFC3339)
		if probeErr != nil {
			msg := probeErr.Error()
			if strings.Contains(strings.ToLower(msg), "connect") || strings.Contains(strings.ToLower(msg), "refused") {
				a.Status = "offline"
			} else {
				a.Status = "waiting_login"
			}
			a.LastError = msg
			_ = s.saveLocked()
			return
		}
		a.Status = "ready"
		a.LastError = ""
		if probe.GamerTag != "" {
			a.GamerTag = probe.GamerTag
		}
		a.Tier = probe.Tier
		a.IsG1Subscriber = probe.IsG1Subscriber
		a.QuotaMicros = probe.QuotaMicros
		a.QuotaPercent = fmt.Sprintf("%.4f%%", float64(probe.QuotaMicros)/1_000_000.0)
		a.NextRefreshTime = probe.NextRefreshTime
		_ = s.saveLocked()
		return
	}
}

// ActiveCandidates returns enabled accounts ordered by round-robin starting point.
func (s *accountStore) ActiveCandidates(cfg pluginConfig) []playgroundAccount {
	s.mu.Lock()
	s.ensureLoadedLocked(cfg)
	var enabled []playgroundAccount
	for _, a := range s.accounts {
		if a.Enabled && strings.TrimSpace(a.CDPURL) != "" {
			enabled = append(enabled, *a)
		}
	}
	s.mu.Unlock()

	if len(enabled) == 0 && cfg.CDPURL != "" {
		return []playgroundAccount{{
			ID:      "fallback",
			Label:   "Config CDP",
			CDPURL:  cfg.CDPURL,
			Enabled: true,
		}}
	}
	if len(enabled) <= 1 {
		return enabled
	}
	start := int(s.rrCursor.Add(1)-1) % len(enabled)
	rotated := make([]playgroundAccount, 0, len(enabled))
	rotated = append(rotated, enabled[start:]...)
	rotated = append(rotated, enabled[:start]...)
	return rotated
}

// ---------------------------------------------------------------------------
// Native Local Chrome Binary Discovery & Isolated Persistent Launch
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
		"https://playground.google/create?engine=playground",
	)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 Chrome 失败: %w", err)
	}
	// Detach so Chrome stays alive independently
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
		label = fmt.Sprintf("Playground 账号 (%d)", port)
	}
	s.mu.Unlock()

	if err := launchChromeWindow(port, profileDir); err != nil {
		return playgroundAccount{}, err
	}

	acc := &playgroundAccount{
		ID:         id,
		Label:      label,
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
	s.mu.Unlock()
	return *acc, nil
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
	res := *target
	s.mu.Unlock()
	return res, nil
}

func (s *accountStore) RefreshAccount(ctx context.Context, cfg pluginConfig, id string) (playgroundAccount, error) {
	s.mu.Lock()
	s.ensureLoadedLocked(cfg)
	var target *playgroundAccount
	for _, a := range s.accounts {
		if a.ID == id {
			target = a
			break
		}
	}
	if target == nil {
		s.mu.Unlock()
		return playgroundAccount{}, fmt.Errorf("未找到账号: %s", id)
	}
	cdpURL := target.CDPURL
	s.mu.Unlock()

	probe, err := globalEngine.ProbeAccount(ctx, cdpURL)
	s.UpdateProbe(id, probe, err)

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.accounts {
		if a.ID == id {
			return *a, nil
		}
	}
	return playgroundAccount{}, fmt.Errorf("未找到账号: %s", id)
}

func (s *accountStore) RefreshAll(ctx context.Context, cfg pluginConfig) []playgroundAccount {
	list := s.List(cfg)
	out := make([]playgroundAccount, 0, len(list))
	for _, acc := range list {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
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
