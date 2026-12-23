package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	syncPortStart       = 18319
	syncPortEnd         = 18339
	syncExtFolderName   = "playground-ecpa-sync-ext"
	syncExtLocalDirName = "chrome-extension"
	syncTokenFileName   = "sync_token"
)

type extensionInfoResp struct {
	Running       bool   `json:"running"`
	SyncURL       string `json:"sync_url"`
	SyncPort      int    `json:"sync_port"`
	LocalDir      string `json:"local_dir"`
	LocalExported bool   `json:"local_exported"`
}

type extensionExportResp struct {
	LocalDir  string `json:"local_dir"`
	SyncURL   string `json:"sync_url"`
	SyncPort  int    `json:"sync_port"`
	Opened    bool   `json:"opened"`
	OpenError string `json:"open_error,omitempty"`
}

type extensionConfigJSON struct {
	SyncURL   string `json:"sync_url"`
	HealthURL string `json:"health_url"`
	SyncToken string `json:"sync_token"`
}

type syncBridge struct {
	mu       sync.Mutex
	running  bool
	port     int
	token    string
	tokenDir string
	listener net.Listener
	server   *http.Server
}

var (
	globalSyncBridge = &syncBridge{}

	extIconOnce  sync.Once
	extIconBytes []byte
)

func extensionLocalDir() string {
	return filepath.Join(pluginDataDir(), syncExtLocalDirName)
}

func fileExistsNonDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func isValidSyncToken(tok string) bool {
	if len(tok) < 32 || len(tok) > 128 {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func (s *syncBridge) loadOrCreateTokenLocked() (string, error) {
	dir := pluginDataDir()
	if s.token != "" && s.tokenDir == dir {
		return s.token, nil
	}

	path := filepath.Join(dir, syncTokenFileName)
	if raw, err := os.ReadFile(path); err == nil {
		existing := strings.TrimSpace(string(raw))
		if isValidSyncToken(existing) {
			s.token = existing
			s.tokenDir = dir
			return s.token, nil
		}
	}

	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generate sync token: %w", err)
	}
	tok := hex.EncodeToString(buf[:])
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create plugin data dir: %w", err)
	}
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("persist sync token: %w", err)
	}
	s.token = tok
	s.tokenDir = dir
	return tok, nil
}

func (s *syncBridge) currentToken() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, _ := s.loadOrCreateTokenLocked()
	return tok
}

func (s *syncBridge) EnsureStarted() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.loadOrCreateTokenLocked(); err != nil {
		return err
	}
	if s.running && s.listener != nil && s.server != nil {
		return nil
	}

	var ln net.Listener
	var boundPort int
	var lastErr error
	for p := syncPortStart; p <= syncPortEnd; p++ {
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			ln = l
			boundPort = p
			break
		}
		lastErr = err
	}
	if ln == nil {
		return fmt.Errorf("bind localhost sync listener 127.0.0.1:%d-%d failed: %w", syncPortStart, syncPortEnd, lastErr)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/sync", s.handleSync)
	mux.HandleFunc("/", s.handleNotFound)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	s.running = true
	s.port = boundPort
	s.listener = ln
	s.server = srv

	go func(server *http.Server, listener net.Listener) {
		err := server.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.mu.Lock()
			if s.server == server {
				s.running = false
				s.port = 0
				s.listener = nil
				s.server = nil
			}
			s.mu.Unlock()
		}
	}(srv, ln)

	return nil
}

func (s *syncBridge) Stop() {
	s.mu.Lock()
	srv := s.server
	ln := s.listener
	s.running = false
	s.port = 0
	s.server = nil
	s.listener = nil
	s.mu.Unlock()

	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		return
	}
	if ln != nil {
		_ = ln.Close()
	}
}

func (s *syncBridge) snapshot() (running bool, port int, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, _ := s.loadOrCreateTokenLocked()
	return s.running, s.port, tok
}

func extensionInfo() extensionInfoResp {
	_ = globalSyncBridge.EnsureStarted()
	running, port, _ := globalSyncBridge.snapshot()
	localDir := extensionLocalDir()
	exported := fileExistsNonDir(filepath.Join(localDir, "manifest.json")) &&
		fileExistsNonDir(filepath.Join(localDir, "config.json"))
	syncURL := ""
	if running && port > 0 {
		syncURL = fmt.Sprintf("http://127.0.0.1:%d/sync", port)
	}
	return extensionInfoResp{
		Running:       running,
		SyncURL:       syncURL,
		SyncPort:      port,
		LocalDir:      localDir,
		LocalExported: exported,
	}
}

// ---------------------------------------------------------------------------
// Localhost Sync HTTP Handlers (strictly 127.0.0.1)
// ---------------------------------------------------------------------------

func writeSyncCORSHeaders(w http.ResponseWriter, r *http.Request) {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if strings.HasPrefix(origin, "chrome-extension://") {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
	} else {
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}
	w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Sync-Token")
	w.Header().Set("Access-Control-Allow-Private-Network", "true")
	w.Header().Set("Access-Control-Max-Age", "600")
}

func writeSyncJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *syncBridge) authorizeRequest(r *http.Request) bool {
	provided := strings.TrimSpace(r.Header.Get("X-Sync-Token"))
	expected := s.currentToken()
	if expected == "" || len(provided) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func (s *syncBridge) handleNotFound(w http.ResponseWriter, r *http.Request) {
	writeSyncCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeSyncJSON(w, http.StatusNotFound, map[string]any{
		"ok":    false,
		"error": "not found",
	})
}

func (s *syncBridge) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeSyncCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		writeSyncJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
		return
	}
	if !s.authorizeRequest(r) {
		writeSyncJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "invalid sync token",
		})
		return
	}
	writeSyncJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"plugin":  pluginIdentifier,
		"version": pluginVersion,
	})
}

func (s *syncBridge) handleSync(w http.ResponseWriter, r *http.Request) {
	writeSyncCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		writeSyncJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"ok":    false,
			"error": "method not allowed",
		})
		return
	}
	if !s.authorizeRequest(r) {
		writeSyncJSON(w, http.StatusForbidden, map[string]any{
			"ok":    false,
			"error": "invalid sync token",
		})
		return
	}

	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		writeSyncJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "读取请求体失败: " + err.Error(),
		})
		return
	}

	var req struct {
		Label    string          `json:"label"`
		ProxyURL string          `json:"proxy_url"`
		Cookies  json.RawMessage `json:"cookies"`
		RawInput string          `json:"raw_input"`
	}
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeSyncJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "请求 JSON 格式错误: " + err.Error(),
		})
		return
	}

	rawInput := strings.TrimSpace(req.RawInput)
	trimmedCookies := bytes.TrimSpace(req.Cookies)
	if len(trimmedCookies) > 0 && !bytes.Equal(trimmedCookies, []byte("null")) {
		var items []jsonCookieItem
		if err := json.Unmarshal(trimmedCookies, &items); err != nil {
			writeSyncJSON(w, http.StatusBadRequest, map[string]any{
				"ok":    false,
				"error": "cookies 字段必须是 JSON 数组: " + err.Error(),
			})
			return
		}
		if len(items) > 0 {
			wrapped, err := json.Marshal(struct {
				Cookies []jsonCookieItem `json:"cookies"`
			}{Cookies: items})
			if err != nil {
				writeSyncJSON(w, http.StatusInternalServerError, map[string]any{
					"ok":    false,
					"error": "序列化 cookies 失败: " + err.Error(),
				})
				return
			}
			rawInput = string(wrapped)
		}
	}

	if rawInput == "" {
		writeSyncJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "未收到有效的 cookies 或 raw_input",
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()

	res, err := globalAccounts.ImportCookie(ctx, loadedConfig(), "", req.Label, rawInput, req.ProxyURL)
	if err != nil {
		writeSyncJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": err.Error(),
		})
		return
	}

	writeSyncJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"detected_format": res.DetectedFormat,
		"cookie_count":    res.CookieCount,
		"verified":        res.Verified,
		"warning":         res.Warning,
		"account":         res.Account.sanitizeView(),
	})
}

// ---------------------------------------------------------------------------
// Manifest V3 Chrome Extension Generator (zero external files)
// ---------------------------------------------------------------------------

type extFileEntry struct {
	Name string
	Mode os.FileMode
	Data []byte
}

func buildExtensionFiles() ([]extFileEntry, extensionInfoResp, error) {
	if err := globalSyncBridge.EnsureStarted(); err != nil {
		return nil, extensionInfoResp{}, err
	}
	running, port, token := globalSyncBridge.snapshot()
	if port <= 0 {
		port = syncPortStart
	}
	if token == "" {
		return nil, extensionInfoResp{}, errors.New("sync token unavailable")
	}

	syncURL := fmt.Sprintf("http://127.0.0.1:%d/sync", port)
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", port)

	manifestObj := map[string]any{
		"manifest_version": 3,
		"name":             "Playground -> ECPA 一键同步",
		"version":          pluginVersion,
		"description":      "一键同步默认 Chrome 已登录的 Google Playground Cookie 到本地 ECPA 插件（免 F12）",
		"permissions":      []string{"cookies", "tabs"},
		"host_permissions": []string{
			"https://playground.google/*",
			"https://*.google/*",
			"http://127.0.0.1/*",
			"http://localhost/*",
		},
		"icons": map[string]string{
			"128": "icon128.png",
		},
		"action": map[string]any{
			"default_popup": "popup.html",
			"default_title": "一键同步 Playground 到 ECPA",
			"default_icon": map[string]string{
				"128": "icon128.png",
			},
		},
	}
	manifestBytes, err := json.MarshalIndent(manifestObj, "", "  ")
	if err != nil {
		return nil, extensionInfoResp{}, fmt.Errorf("encode manifest.json: %w", err)
	}
	manifestBytes = append(manifestBytes, '\n')

	cfgBytes, err := json.MarshalIndent(extensionConfigJSON{
		SyncURL:   syncURL,
		HealthURL: healthURL,
		SyncToken: token,
	}, "", "  ")
	if err != nil {
		return nil, extensionInfoResp{}, fmt.Errorf("encode config.json: %w", err)
	}
	cfgBytes = append(cfgBytes, '\n')

	iconBytes := generateExtensionIconPNG()

	entries := []extFileEntry{
		{Name: "manifest.json", Mode: 0o644, Data: manifestBytes},
		{Name: "config.json", Mode: 0o600, Data: cfgBytes},
		{Name: "popup.html", Mode: 0o644, Data: []byte(extPopupHTML)},
		{Name: "popup.js", Mode: 0o644, Data: []byte(extPopupJS)},
		{Name: "icon128.png", Mode: 0o644, Data: iconBytes},
	}

	info := extensionInfoResp{
		Running:       running,
		SyncURL:       syncURL,
		SyncPort:      port,
		LocalDir:      extensionLocalDir(),
		LocalExported: true,
	}
	return entries, info, nil
}

func buildExtensionZip() ([]byte, error) {
	entries, _, err := buildExtensionFiles()
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	now := time.Now()
	for _, entry := range entries {
		hdr := &zip.FileHeader{
			Name:     syncExtFolderName + "/" + entry.Name,
			Method:   zip.Deflate,
			Modified: now,
		}
		hdr.SetMode(entry.Mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("create zip entry %s: %w", entry.Name, err)
		}
		if _, err := w.Write(entry.Data); err != nil {
			_ = zw.Close()
			return nil, fmt.Errorf("write zip entry %s: %w", entry.Name, err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("finalize extension zip: %w", err)
	}
	return buf.Bytes(), nil
}

func exportExtensionToLocal(openFolder bool) (extensionExportResp, error) {
	entries, info, err := buildExtensionFiles()
	if err != nil {
		return extensionExportResp{}, err
	}

	localDir := info.LocalDir
	if err := os.MkdirAll(localDir, 0o700); err != nil {
		return extensionExportResp{}, fmt.Errorf("创建扩展目录失败: %w", err)
	}
	for _, entry := range entries {
		target := filepath.Join(localDir, entry.Name)
		if err := os.WriteFile(target, entry.Data, entry.Mode); err != nil {
			return extensionExportResp{}, fmt.Errorf("写入扩展文件 %s 失败: %w", entry.Name, err)
		}
	}

	resp := extensionExportResp{
		LocalDir: localDir,
		SyncURL:  info.SyncURL,
		SyncPort: info.SyncPort,
		Opened:   false,
	}
	if openFolder {
		if err := openDirInFileExplorer(localDir); err != nil {
			resp.OpenError = err.Error()
		} else {
			resp.Opened = true
		}
	}
	return resp, nil
}

func openDirInFileExplorer(dir string) error {
	cleanDir := filepath.Clean(strings.TrimSpace(dir))
	if cleanDir == "" {
		return errors.New("目标目录为空")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer.exe", cleanDir)
	case "darwin":
		cmd = exec.Command("open", cleanDir)
	default:
		cmd = exec.Command("xdg-open", cleanDir)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("打开目录失败: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// ---------------------------------------------------------------------------
// 128x128 Geometric Badge PNG Generator (pure Go stdlib image/png)
// ---------------------------------------------------------------------------

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func lerpByte(a, b uint8, t float64) uint8 {
	t = clamp01(t)
	return uint8(math.Round(float64(a)*(1-t) + float64(b)*t))
}

func roundedRectSDF(px, py, cx, cy, hx, hy, radius float64) float64 {
	qx := math.Abs(px-cx) - (hx - radius)
	qy := math.Abs(py-cy) - (hy - radius)
	return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - radius
}

func pointInTriangle(px, py, ax, ay, bx, by, cx, cy float64) bool {
	sign := func(x1, y1, x2, y2, x3, y3 float64) float64 {
		return (x1-x3)*(y2-y3) - (x2-x3)*(y1-y3)
	}
	d1 := sign(px, py, ax, ay, bx, by)
	d2 := sign(px, py, bx, by, cx, cy)
	d3 := sign(px, py, cx, cy, ax, ay)
	hasNeg := (d1 < 0) || (d2 < 0) || (d3 < 0)
	hasPos := (d1 > 0) || (d2 > 0) || (d3 > 0)
	return !(hasNeg && hasPos)
}

func generateExtensionIconPNG() []byte {
	extIconOnce.Do(func() {
		const size = 128
		img := image.NewNRGBA(image.Rect(0, 0, size, size))

		for y := 0; y < size; y++ {
			for x := 0; x < size; x++ {
				px := float64(x) + 0.5
				py := float64(y) + 0.5

				d := roundedRectSDF(px, py, 64, 64, 58, 58, 26)
				if d > 1.0 {
					continue
				}
				outerAlpha := clamp01(0.5 - d)

				// Diagonal dark-navy background gradient (#0b1224 -> #13294b)
				gradT := clamp01((px + py) / float64(size*2))
				r := lerpByte(11, 19, gradT)
				g := lerpByte(18, 41, gradT)
				b := lerpByte(36, 75, gradT)

				// Subtle sky-to-emerald rim glow along the rounded border
				if d > -3.2 {
					rimFactor := clamp01((d + 3.2) / 2.2)
					rimT := clamp01(px / float64(size))
					rr := lerpByte(56, 16, rimT)
					rg := lerpByte(189, 185, rimT)
					rb := lerpByte(248, 129, rimT)
					r = lerpByte(r, rr, rimFactor*0.75)
					g = lerpByte(g, rg, rimFactor*0.75)
					b = lerpByte(b, rb, rimFactor*0.75)
				}

				// Dual-tone sync ring (center 64,64, radius 35, stroke ~6px)
				dx := px - 64
				dy := py - 64
				dist := math.Hypot(dx, dy)
				ringDist := math.Abs(dist - 35.0)
				if ringDist < 3.6 {
					ang := math.Atan2(dy, dx) // [-pi, pi]
					// Leave two crisp diagonal sync gaps around -pi/4 and 3*pi/4
					inGap1 := math.Abs(ang-(-math.Pi*0.22)) < 0.24
					inGap2 := math.Abs(ang-(math.Pi*0.78)) < 0.24
					if !inGap1 && !inGap2 {
						ringAlpha := clamp01((3.6 - ringDist) / 1.2)
						var tr, tg, tb uint8
						if dy < -dx*0.35 {
							// Upper-right arc: bright sky blue (#38bdf8)
							tr, tg, tb = 56, 189, 248
						} else {
							// Lower-left arc: bright emerald (#10b981)
							tr, tg, tb = 16, 185, 129
						}
						r = lerpByte(r, tr, ringAlpha)
						g = lerpByte(g, tg, ringAlpha)
						b = lerpByte(b, tb, ringAlpha)
					}
				}

				// Center play-triangle emblem pointing right
				if pointInTriangle(px, py, 53.5, 45.5, 53.5, 82.5, 85.0, 64.0) {
					triT := clamp01((px - 53.5) / 31.5)
					tr := lerpByte(224, 248, triT)
					tg := lerpByte(242, 250, triT)
					tb := lerpByte(254, 252, triT)
					r, g, b = tr, tg, tb
				}

				img.SetNRGBA(x, y, color.NRGBA{
					R: r,
					G: g,
					B: b,
					A: uint8(math.Round(outerAlpha * 255)),
				})
			}
		}

		var buf bytes.Buffer
		_ = png.Encode(&buf, img)
		extIconBytes = buf.Bytes()
	})
	out := make([]byte, len(extIconBytes))
	copy(out, extIconBytes)
	return out
}

// ---------------------------------------------------------------------------
// Embedded Manifest V3 Popup HTML & JS (Strict CSP: ZERO inline JS/handlers)
// ---------------------------------------------------------------------------

const extPopupHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Playground -> ECPA 一键同步</title>
<style>
  * { box-sizing: border-box; margin: 0; padding: 0; }
  body {
    width: 340px;
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif;
    background: linear-gradient(155deg, #0b1020 0%, #101b33 55%, #0b1325 100%);
    color: #e2e8f0;
    padding: 14px;
    font-size: 13px;
    line-height: 1.45;
  }
  .header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    margin-bottom: 12px;
    padding-bottom: 10px;
    border-bottom: 1px solid rgba(148, 163, 184, 0.16);
  }
  .title {
    font-size: 14px;
    font-weight: 700;
    color: #f8fafc;
    letter-spacing: 0.2px;
  }
  .subtitle {
    font-size: 11px;
    color: #94a3b8;
    margin-top: 2px;
  }
  .badge {
    font-size: 11px;
    font-weight: 600;
    padding: 2px 8px;
    border-radius: 999px;
    background: rgba(56, 189, 248, 0.14);
    color: #38bdf8;
    border: 1px solid rgba(56, 189, 248, 0.28);
  }
  .card {
    background: rgba(15, 23, 42, 0.72);
    border: 1px solid rgba(148, 163, 184, 0.16);
    border-radius: 10px;
    padding: 10px 12px;
    margin-bottom: 10px;
  }
  .status-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }
  .status-row + .status-row {
    margin-top: 8px;
    padding-top: 8px;
    border-top: 1px solid rgba(148, 163, 184, 0.12);
  }
  .status-left {
    display: flex;
    align-items: center;
    gap: 8px;
    min-width: 0;
  }
  .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    flex-shrink: 0;
    background: #64748b;
  }
  .dot.ok { background: #10b981; box-shadow: 0 0 8px rgba(16, 185, 129, 0.7); }
  .dot.warn { background: #f59e0b; box-shadow: 0 0 8px rgba(245, 158, 11, 0.6); }
  .dot.err { background: #ef4444; box-shadow: 0 0 8px rgba(239, 68, 68, 0.6); }
  .status-text {
    font-size: 12px;
    color: #cbd5e1;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .link-btn {
    background: transparent;
    border: 1px solid rgba(148, 163, 184, 0.25);
    color: #93c5fd;
    font-size: 11px;
    padding: 2px 7px;
    border-radius: 6px;
    cursor: pointer;
    flex-shrink: 0;
  }
  .link-btn:hover {
    background: rgba(56, 189, 248, 0.12);
    border-color: rgba(56, 189, 248, 0.45);
  }
  .login-box {
    display: none;
    background: rgba(245, 158, 11, 0.10);
    border: 1px solid rgba(245, 158, 11, 0.35);
    border-radius: 10px;
    padding: 10px 12px;
    margin-bottom: 10px;
  }
  .login-box.show { display: block; }
  .login-msg {
    font-size: 12px;
    color: #fde68a;
    margin-bottom: 8px;
  }
  .field {
    margin-bottom: 8px;
  }
  .field:last-child {
    margin-bottom: 0;
  }
  .field label {
    display: block;
    font-size: 11px;
    color: #94a3b8;
    margin-bottom: 4px;
  }
  .field input {
    width: 100%;
    background: rgba(2, 6, 23, 0.68);
    border: 1px solid rgba(148, 163, 184, 0.22);
    border-radius: 7px;
    padding: 7px 9px;
    color: #f8fafc;
    font-size: 12px;
    outline: none;
  }
  .field input:focus {
    border-color: #38bdf8;
    box-shadow: 0 0 0 2px rgba(56, 189, 248, 0.18);
  }
  .btn {
    width: 100%;
    border: none;
    border-radius: 9px;
    padding: 10px 12px;
    font-size: 13px;
    font-weight: 600;
    cursor: pointer;
    transition: opacity 0.15s ease, transform 0.1s ease;
  }
  .btn:active { transform: scale(0.99); }
  .btn:disabled {
    opacity: 0.55;
    cursor: not-allowed;
  }
  .btn-primary {
    background: linear-gradient(135deg, #0284c7 0%, #10b981 100%);
    color: #ffffff;
    box-shadow: 0 4px 14px rgba(16, 185, 129, 0.25);
  }
  .btn-primary:hover:not(:disabled) {
    opacity: 0.94;
  }
  .btn-warn {
    background: linear-gradient(135deg, #d97706 0%, #f59e0b 100%);
    color: #0b1020;
  }
  .btn-secondary {
    margin-top: 8px;
    background: rgba(30, 41, 59, 0.85);
    color: #cbd5e1;
    border: 1px solid rgba(148, 163, 184, 0.22);
    padding: 7px 10px;
    font-size: 12px;
    font-weight: 500;
  }
  .btn-secondary:hover:not(:disabled) {
    background: rgba(51, 65, 85, 0.9);
  }
  .result {
    display: none;
    margin-top: 10px;
    border-radius: 10px;
    padding: 10px 12px;
    font-size: 12px;
    word-break: break-word;
  }
  .result.show { display: block; }
  .result.success {
    background: rgba(16, 185, 129, 0.12);
    border: 1px solid rgba(16, 185, 129, 0.38);
    color: #d1fae5;
  }
  .result.error {
    background: rgba(239, 68, 68, 0.12);
    border: 1px solid rgba(239, 68, 68, 0.38);
    color: #fecaca;
  }
  .result-title {
    font-weight: 700;
    margin-bottom: 6px;
    font-size: 12px;
  }
  .meta-line {
    display: flex;
    justify-content: space-between;
    gap: 8px;
    padding: 2px 0;
    font-size: 12px;
  }
  .meta-key { color: #94a3b8; }
  .meta-val { color: #f8fafc; font-weight: 600; text-align: right; }
  .warn-note {
    margin-top: 6px;
    padding-top: 6px;
    border-top: 1px solid rgba(255, 255, 255, 0.12);
    color: #fde68a;
    font-size: 11px;
  }
  .footer-hint {
    margin-top: 8px;
    font-size: 11px;
    color: #64748b;
    text-align: center;
  }
</style>
</head>
<body>
  <div class="header">
    <div>
      <div class="title">Playground -> ECPA</div>
      <div class="subtitle">默认 Chrome 一键同步（免 F12）</div>
    </div>
    <span class="badge" id="extVersionBadge">v2.2.1</span>
  </div>

  <div class="card">
    <div class="status-row">
      <div class="status-left">
        <span class="dot" id="ecpaStatusDot"></span>
        <span class="status-text" id="ecpaStatusText">正在检测本地 ECPA...</span>
      </div>
      <button type="button" class="link-btn" id="btnRecheck">重检</button>
    </div>
    <div class="status-row">
      <div class="status-left">
        <span class="dot" id="cookieStatusDot"></span>
        <span class="status-text" id="cookieStatusText">正在读取 Playground Cookie...</span>
      </div>
    </div>
  </div>

  <div class="login-box" id="loginPromptBox">
    <div class="login-msg">未检测到 Google Playground 登录态 Cookie（__Secure-1PSID / SID）。请先在当前浏览器登录 Playground 后再同步。</div>
    <button type="button" class="btn btn-warn" id="btnOpenPlayground">先打开 Playground 登录</button>
  </div>

  <div class="card">
    <div class="field">
      <label for="inputLabel">账号备注名（可选）</label>
      <input type="text" id="inputLabel" placeholder="留空自动使用 GamerTag" autocomplete="off">
    </div>
    <div class="field">
      <label for="inputProxy">独立代理地址（可选）</label>
      <input type="text" id="inputProxy" placeholder="例如 http://127.0.0.1:7890" autocomplete="off">
    </div>
  </div>

  <button type="button" class="btn btn-primary" id="btnSync">一键同步当前账号到 ECPA</button>
  <button type="button" class="btn btn-secondary" id="btnOpenPlaygroundSub">打开 Playground 页面</button>

  <div class="result" id="resultBox"></div>
  <div class="footer-hint" id="syncEndpointHint">本地同步通道：127.0.0.1</div>

  <script src="popup.js"></script>
</body>
</html>
`

const extPopupJS = `(function () {
  "use strict";

  var PLAYGROUND_PRIMARY_URL = "https://playground.google/";
  var PLAYGROUND_CREATE_URL = "https://playground.google/create?engine=playground";
  var AUTH_COOKIE_NAMES = [
    "__Secure-1PSID",
    "__Secure-3PSID",
    "SID",
    "SAPISID",
    "HSID",
    "SSID",
    "__Secure-1PAPISID",
    "__Secure-3PAPISID"
  ];

  var state = {
    config: null,
    ecpaConnected: false,
    cookies: [],
    hasAuthCookie: false,
    syncing: false
  };

  function el(id) {
    return document.getElementById(id);
  }

  function setDot(id, cls) {
    var node = el(id);
    if (!node) return;
    node.className = "dot" + (cls ? " " + cls : "");
  }

  function setText(id, txt) {
    var node = el(id);
    if (node) node.textContent = txt;
  }

  function clearResult() {
    var box = el("resultBox");
    if (!box) return;
    box.className = "result";
    while (box.firstChild) {
      box.removeChild(box.firstChild);
    }
  }

  function showErrorResult(title, message) {
    var box = el("resultBox");
    if (!box) return;
    clearResult();
    box.className = "result show error";
    var t = document.createElement("div");
    t.className = "result-title";
    t.textContent = title;
    var m = document.createElement("div");
    m.textContent = message;
    box.appendChild(t);
    box.appendChild(m);
  }

  function appendMetaRow(parent, label, value) {
    var row = document.createElement("div");
    row.className = "meta-line";
    var k = document.createElement("span");
    k.className = "meta-key";
    k.textContent = label;
    var v = document.createElement("span");
    v.className = "meta-val";
    v.textContent = value;
    row.appendChild(k);
    row.appendChild(v);
    parent.appendChild(row);
  }

  function showSuccessResult(data) {
    var box = el("resultBox");
    if (!box) return;
    clearResult();
    box.className = "result show success";

    var acc = data.account || {};
    var title = document.createElement("div");
    title.className = "result-title";
    title.textContent = data.verified ? "同步成功，可关闭此弹窗" : "Cookie 已导入 ECPA（待探活）";
    box.appendChild(title);

    appendMetaRow(box, "账号标识", acc.gamer_tag || acc.label || acc.id || "-");
    var tierText = acc.is_g1_subscriber
      ? "Google One 订阅 (Tier " + String(acc.tier || 0) + ")"
      : "标准账号 (Tier " + String(acc.tier || 0) + ")";
    appendMetaRow(box, "G1 等级", tierText);
    appendMetaRow(box, "本周配额", acc.quota_percent || (data.verified ? "0.0000%" : "待查询"));
    appendMetaRow(box, "导入凭证", String(data.cookie_count || 0) + " 条 Cookie");

    if (data.warning) {
      var note = document.createElement("div");
      note.className = "warn-note";
      note.textContent = "提示：" + data.warning;
      box.appendChild(note);
    }
  }

  function loadExtensionConfig() {
    var url = chrome.runtime.getURL("config.json");
    return fetch(url, { cache: "no-store" }).then(function (resp) {
      if (!resp.ok) {
        throw new Error("无法加载 config.json (HTTP " + resp.status + ")");
      }
      return resp.json();
    });
  }

  function getCookiesByURL(targetUrl) {
    return new Promise(function (resolve) {
      try {
        chrome.cookies.getAll({ url: targetUrl }, function (list) {
          if (chrome.runtime && chrome.runtime.lastError) {
            resolve([]);
            return;
          }
          resolve(Array.isArray(list) ? list : []);
        });
      } catch (err) {
        resolve([]);
      }
    });
  }

  function collectPlaygroundCookies() {
    return Promise.all([
      getCookiesByURL(PLAYGROUND_PRIMARY_URL),
      getCookiesByURL(PLAYGROUND_CREATE_URL)
    ]).then(function (results) {
      var primaryList = results[0] || [];
      var secondaryList = results[1] || [];
      var merged = [];
      var seen = Object.create(null);

      function addList(list) {
        for (var i = 0; i < list.length; i++) {
          var c = list[i];
          if (!c || !c.name || !c.value) continue;
          var dom = (c.domain || "").toLowerCase();
          var key = dom + "|" + c.name;
          if (seen[key]) continue;
          seen[key] = true;
          merged.push({
            name: c.name,
            value: c.value,
            domain: c.domain || "playground.google"
          });
        }
      }

      addList(primaryList);
      addList(secondaryList);

      var hasAuth = false;
      for (var j = 0; j < merged.length; j++) {
        if (AUTH_COOKIE_NAMES.indexOf(merged[j].name) !== -1) {
          hasAuth = true;
          break;
        }
      }
      return { cookies: merged, hasAuth: hasAuth };
    });
  }

  function refreshCookieStatus() {
    return collectPlaygroundCookies().then(function (res) {
      state.cookies = res.cookies;
      state.hasAuthCookie = res.hasAuth;

      var loginBox = el("loginPromptBox");
      if (res.hasAuth) {
        setDot("cookieStatusDot", "ok");
        setText("cookieStatusText", "已就绪：" + res.cookies.length + " 条 Playground Cookie（含核心登录态）");
        if (loginBox) loginBox.className = "login-box";
      } else if (res.cookies.length > 0) {
        setDot("cookieStatusDot", "warn");
        setText("cookieStatusText", "检测到 " + res.cookies.length + " 条 Cookie，但未登录 Google 账号");
        if (loginBox) loginBox.className = "login-box show";
      } else {
        setDot("cookieStatusDot", "err");
        setText("cookieStatusText", "未检测到 Playground Cookie，请先登录");
        if (loginBox) loginBox.className = "login-box show";
      }
      return res;
    });
  }

  function checkECPAHealth() {
    if (!state.config || !state.config.health_url) {
      state.ecpaConnected = false;
      setDot("ecpaStatusDot", "err");
      setText("ecpaStatusText", "扩展配置缺失，请从 ECPA 重新生成扩展");
      return Promise.resolve(false);
    }
    setDot("ecpaStatusDot", "warn");
    setText("ecpaStatusText", "正在连接本地 ECPA...");

    return fetch(state.config.health_url, {
      method: "GET",
      headers: {
        "X-Sync-Token": state.config.sync_token || ""
      },
      cache: "no-store"
    }).then(function (resp) {
      return resp.json().catch(function () { return null; }).then(function (data) {
        if (resp.ok && data && data.ok) {
          state.ecpaConnected = true;
          setDot("ecpaStatusDot", "ok");
          var ver = data.version ? " v" + data.version : "";
          setText("ecpaStatusText", "已连接本地 ECPA" + ver);
          return true;
        }
        state.ecpaConnected = false;
        setDot("ecpaStatusDot", "err");
        if (resp.status === 403) {
          setText("ecpaStatusText", "同步口令不匹配，请在 ECPA 重新导出扩展");
        } else {
          setText("ecpaStatusText", "本地 ECPA 返回异常 (HTTP " + resp.status + ")");
        }
        return false;
      });
    }).catch(function () {
      state.ecpaConnected = false;
      setDot("ecpaStatusDot", "err");
      setText("ecpaStatusText", "未检测到 ECPA 运行");
      return false;
    });
  }

  function openPlaygroundTab() {
    chrome.tabs.create({ url: PLAYGROUND_CREATE_URL });
  }

  function handleSyncClick() {
    if (state.syncing) return;
    clearResult();

    if (!state.config || !state.config.sync_url) {
      showErrorResult("同步失败", "扩展 config.json 未加载，请从 ECPA 面板重新生成扩展。");
      return;
    }

    state.syncing = true;
    var btn = el("btnSync");
    if (btn) {
      btn.disabled = true;
      btn.textContent = "正在同步并在线验证...";
    }

    refreshCookieStatus().then(function (cookieRes) {
      if (!cookieRes.hasAuth || cookieRes.cookies.length === 0) {
        throw new Error("未检测到有效的 Google 登录态 Cookie，请先点击上方按钮打开 Playground 并登录。");
      }

      var labelVal = el("inputLabel") ? el("inputLabel").value.trim() : "";
      var proxyVal = el("inputProxy") ? el("inputProxy").value.trim() : "";

      return fetch(state.config.sync_url, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-Sync-Token": state.config.sync_token || ""
        },
        body: JSON.stringify({
          label: labelVal,
          proxy_url: proxyVal,
          cookies: cookieRes.cookies
        })
      });
    }).then(function (resp) {
      return resp.json().catch(function () { return null; }).then(function (data) {
        if (!resp.ok || !data || !data.ok) {
          var errMsg = (data && data.error) ? data.error : ("HTTP " + resp.status);
          if (resp.status === 403) {
            errMsg = "同步口令校验失败 (403)，请在 ECPA 面板重新点击生成扩展后刷新扩展。";
          }
          throw new Error(errMsg);
        }
        state.ecpaConnected = true;
        setDot("ecpaStatusDot", "ok");
        setText("ecpaStatusText", "已连接本地 ECPA");
        showSuccessResult(data);
      });
    }).catch(function (err) {
      var msg = (err && err.message) ? err.message : String(err);
      if (msg === "Failed to fetch" || msg.indexOf("NetworkError") !== -1) {
        msg = "无法连接本地 ECPA 同步服务，请确认 ECPA 已启动且 Playground 插件已启用。";
      }
      showErrorResult("同步失败", msg);
    }).then(function () {
      state.syncing = false;
      if (btn) {
        btn.disabled = false;
        btn.textContent = "一键同步当前账号到 ECPA";
      }
    });
  }

  function init() {
    var btnSync = el("btnSync");
    var btnRecheck = el("btnRecheck");
    var btnOpen = el("btnOpenPlayground");
    var btnOpenSub = el("btnOpenPlaygroundSub");

    if (btnSync) btnSync.addEventListener("click", handleSyncClick);
    if (btnRecheck) {
      btnRecheck.addEventListener("click", function () {
        clearResult();
        checkECPAHealth();
        refreshCookieStatus();
      });
    }
    if (btnOpen) btnOpen.addEventListener("click", openPlaygroundTab);
    if (btnOpenSub) btnOpenSub.addEventListener("click", openPlaygroundTab);

    loadExtensionConfig().then(function (cfg) {
      state.config = cfg;
      if (cfg && cfg.sync_url) {
        setText("syncEndpointHint", "本地同步通道：" + cfg.sync_url);
      }
      checkECPAHealth();
      refreshCookieStatus();
    }).catch(function (err) {
      setDot("ecpaStatusDot", "err");
      setText("ecpaStatusText", "加载扩展配置失败");
      showErrorResult("初始化失败", (err && err.message) ? err.message : String(err));
    });
  }

  document.addEventListener("DOMContentLoaded", init);
})();
`
