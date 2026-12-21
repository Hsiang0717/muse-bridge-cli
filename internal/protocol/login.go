package protocol

// Browser login: launch Chrome/Edge with a dedicated profile next to
// the exe and remote debugging on a free localhost port, let the user
// log in at muse.ai normally, then read the muse.ai cookies back
// over CDP (Network.getCookies, which includes HttpOnly hatch_sess),
// validate them with the real auth exchange, and save cookies.txt.
// No DevTools copy-paste, no manual file editing.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"muse/internal/config"
	"muse/internal/i18n"
)

// findBrowser locates Chrome or Edge. An explicit --browser value wins
// (path or name). Returns the executable path.
func findBrowser(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err == nil {
			return explicit, nil
		}
		if p, err := exec.LookPath(explicit); err == nil {
			return p, nil
		}
		return "", fmt.Errorf("browser not found: %s", explicit)
	}
	var candidates []string
	if runtime.GOOS == "windows" {
		roots := []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LocalAppData")}
		rel := []string{
			filepath.Join("Google", "Chrome", "Application", "chrome.exe"),
			filepath.Join("Microsoft", "Edge", "Application", "msedge.exe"),
		}
		for _, r := range rel {
			for _, root := range roots {
				if root != "" {
					candidates = append(candidates, filepath.Join(root, r))
				}
			}
		}
	} else {
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge"} {
			if p, err := exec.LookPath(name); err == nil {
				return p, nil
			}
		}
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("no Chrome or Edge found (looked in: %s); install one or pass --browser <path>",
		strings.Join(candidates, ", "))
}

func freeLocalPort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// --- CDP client ---

type cdpClient struct {
	ws     *wsConn
	nextID int
}

func (c *cdpClient) call(method string, params map[string]any) (json.RawMessage, error) {
	c.nextID++
	id := c.nextID
	req := map[string]any{"id": id, "method": method}
	if params != nil {
		req["params"] = params
	}
	data, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	c.ws.setReadDeadline(time.Now().Add(15 * time.Second))
	if err := c.ws.writeText(data); err != nil {
		return nil, err
	}
	for {
		msg, err := c.ws.readMessage()
		if err != nil {
			return nil, err
		}
		var resp struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(msg, &resp); err != nil {
			continue
		}
		if resp.ID != id {
			continue // event or another reply
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("CDP %s: %s", method, resp.Error.Message)
		}
		return resp.Result, nil
	}
}

type cdpCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
}

// getCookies asks CDP for muse.ai cookies. Network.getCookies with a
// URL filter returns HttpOnly cookies too; Storage.getCookies is the
// fallback (all cookies, filtered here).
func (c *cdpClient) getCookies() ([]cdpCookie, error) {
	result, err := c.call("Network.getCookies", map[string]any{
		"urls": []string{MuseWebURL},
	})
	if err != nil {
		result, err = c.call("Storage.getCookies", nil)
		if err != nil {
			return nil, err
		}
	}
	var parsed struct {
		Cookies []cdpCookie `json:"cookies"`
	}
	if err := json.Unmarshal(result, &parsed); err != nil {
		return nil, err
	}
	var out []cdpCookie
	for _, cookie := range parsed.Cookies {
		if IsMuseCookieHost(cookie.Domain) {
			out = append(out, cookie)
		}
	}
	return out, nil
}

// cookieHeader builds the Cookie header value, hatch_sess first.
func cookieHeader(cookies []cdpCookie) (string, bool) {
	sort.SliceStable(cookies, func(i, j int) bool {
		return cookies[i].Name == "hatch_sess" && cookies[j].Name != "hatch_sess"
	})
	var parts []string
	hasSession := false
	seen := map[string]bool{}
	for _, c := range cookies {
		if c.Value == "" || seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		if c.Name == "hatch_sess" {
			hasSession = true
		}
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; "), hasSession
}

// cdpTarget is one entry of http://127.0.0.1:<port>/json/list.
type cdpTarget struct {
	Type                 string `json:"type"`
	URL                  string `json:"url"`
	WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
}

func fetchCDPTargets(port int) ([]cdpTarget, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/json/list", port))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var targets []cdpTarget
	if err := json.Unmarshal(data, &targets); err != nil {
		return nil, err
	}
	return targets, nil
}

func fetchCDPBrowserWS(port int) (string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/json/version", port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var v struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return "", err
	}
	return v.WebSocketDebuggerURL, nil
}

// pollCookies connects to the page target and polls getCookies until
// hatch_sess appears and validate() accepts the cookie header, or the
// deadline passes. validate runs the real auth exchange.
func pollCookies(port int, deadline time.Time, validate func(cookieHeader string) error) (string, error) {
	var client *cdpClient
	lastErr := errors.New("browser debugging endpoint not up yet")
	for time.Now().Before(deadline) {
		if client == nil {
			targets, err := fetchCDPTargets(port)
			if err != nil {
				lastErr = err
				time.Sleep(500 * time.Millisecond)
				continue
			}
			var wsURL string
			for _, t := range targets {
				if t.Type == "page" && t.WebSocketDebuggerURL != "" {
					wsURL = t.WebSocketDebuggerURL
					if strings.Contains(t.URL, MuseCookieDomain) {
						break
					}
				}
			}
			if wsURL == "" {
				lastErr = errors.New("no page target yet")
				time.Sleep(500 * time.Millisecond)
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			ws, err := dialPlainWebSocket(ctx, wsURL)
			cancel()
			if err != nil {
				lastErr = err
				time.Sleep(500 * time.Millisecond)
				continue
			}
			client = &cdpClient{ws: ws}
			client.call("Network.enable", nil) // best effort
		}
		cookies, err := client.getCookies()
		if err != nil {
			lastErr = err
			client.ws.close()
			client = nil
			time.Sleep(1 * time.Second)
			continue
		}
		header, hasSession := cookieHeader(cookies)
		if hasSession {
			if err := validate(header); err == nil {
				client.ws.close()
				return header, nil
			} else {
				// Cookie present but not accepted yet (login still
				// completing, or a stale profile cookie). Keep polling.
				lastErr = err
			}
		}
		time.Sleep(2 * time.Second)
	}
	if client != nil {
		client.ws.close()
	}
	return "", fmt.Errorf("timed out waiting for login (last error: %v)", lastErr)
}

func validateCookies(cookieHeaderValue string) error {
	client := ChromeHTTPClient()
	info, err := FetchSessionInfo(client, cookieHeaderValue)
	if err != nil {
		return err
	}
	accessToken, err := FetchAccessToken(client, cookieHeaderValue)
	if err != nil {
		return err
	}
	_, err = FetchHatchToken(client, cookieHeaderValue, accessToken, info.VMID)
	return err
}

// BrowserLogin is the whole `muse login` flow.
func BrowserLogin(browserFlag string, timeout time.Duration) error {
	browser, err := findBrowser(browserFlag)
	if err != nil {
		return err
	}
	profileDir := filepath.Join(config.EnsureMuseHomeDir(), "browser-profile")
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		return err
	}
	port, err := freeLocalPort()
	if err != nil {
		return err
	}
	cmd := exec.Command(browser,
		"--user-data-dir="+profileDir,
		fmt.Sprintf("--remote-debugging-port=%d", port),
		"--remote-debugging-address=127.0.0.1",
		"--no-first-run",
		"--no-default-browser-check",
		MuseWebURL,
	)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("launch browser: %w", err)
	}
	fmt.Println(i18n.T("已開啟瀏覽器（專用 profile），請在視窗裡登入 muse.ai。"))
	fmt.Println(i18n.T("登入完成後會自動儲存，不用複製任何東西。等待中…"))

	header, err := pollCookies(port, time.Now().Add(timeout), validateCookies)
	if err != nil {
		// Leave the browser open so the user can see where it got stuck.
		return fmt.Errorf(i18n.T("%w\n瀏覽器視窗保留著；完成登入後再跑一次 muse login"), err)
	}
	cookiesFile := filepath.Join(config.EnsureMuseHomeDir(), "cookies.txt")
	if err := os.WriteFile(cookiesFile, []byte(header+"\n"), 0o600); err != nil {
		return err
	}
	// Close the dedicated browser cleanly via CDP, else kill it.
	closed := false
	if wsURL, err := fetchCDPBrowserWS(port); err == nil && wsURL != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if ws, err := dialPlainWebSocket(ctx, wsURL); err == nil {
			c := &cdpClient{ws: ws}
			if _, err := c.call("Browser.close", nil); err == nil {
				closed = true
			}
			ws.close()
		}
		cancel()
	}
	if !closed && cmd.Process != nil {
		cmd.Process.Kill()
	}
	cmd.Wait()
	fmt.Println(i18n.T("login ok: 已儲存登入狀態到"), cookiesFile)
	fmt.Println(i18n.T("之後 status/send/terminal 會自動用它換 token；過期時再跑 muse login。"))
	return nil
}
