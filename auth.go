package main

// HTTPS auth against muse.ai, mirroring the web client's flow:
// cookies -> POST /api/auth/check -> access_token
//         -> POST /api/hatch/token -> hatch token for the Noise gateway
//         -> GET  /api/session -> assigned VM id
// Requests ride a uTLS Chrome-fingerprint connection; POSTs carry the
// browser Sec-Fetch headers the edge requires.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/153.0.0.0 Safari/537.36"

type authError struct{ msg string }

func (e *authError) Error() string { return e.msg }

// parseCookies accepts the same shapes muse-cli does: an "a=b; c=d" line,
// {"cookies": {...}} JSON, a flat JSON object, or a Netscape cookie jar.
// Returns the Cookie header value. Never logs cookie values.
func parseCookies(text string) (string, error) {
	raw := strings.TrimSpace(text)
	if strings.HasPrefix(raw, "{") {
		var d map[string]any
		if err := json.Unmarshal([]byte(raw), &d); err == nil {
			if inner, ok := d["cookies"].(map[string]any); ok {
				return joinCookies(inner), nil
			}
			return joinCookies(d), nil
		}
	}
	var parts []string
	jarRows := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimPrefix(line, "#HttpOnly_")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) >= 7 {
			jarRows = true
			host := strings.ToLower(cols[0])
			if host == "muse.ai" || host == ".muse.ai" {
				parts = append(parts, cols[5]+"="+cols[6])
			}
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, "; "), nil
	}
	if !jarRows && (strings.Contains(raw, "hatch_sess=") || strings.Contains(raw, "datr=")) {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			if line != "" && !strings.HasPrefix(line, "#") &&
				strings.Contains(line, "=") && strings.Contains(line, ";") {
				return line, nil
			}
		}
		return strings.Join(strings.Fields(raw), " "), nil
	}
	return "", errors.New("could not parse cookies file (expected a 'name=value; ...' line, JSON, or a Netscape cookie jar containing muse.ai cookies)")
}

func joinCookies(m map[string]any) string {
	var parts []string
	// hatch_sess first for readability of nothing in particular; order is
	// irrelevant to the server.
	if v, ok := m["hatch_sess"]; ok {
		parts = append(parts, fmt.Sprintf("hatch_sess=%v", v))
	}
	for k, v := range m {
		if k == "hatch_sess" {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%v", k, v))
	}
	return strings.Join(parts, "; ")
}

func loadCookiesFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	cookies, err := parseCookies(string(b))
	if err != nil {
		return "", err
	}
	if !strings.Contains(cookies, "hatch_sess=") {
		return "", errors.New("cookies file has no hatch_sess cookie; run muse login")
	}
	return cookies, nil
}

// chromeHTTPClient returns an http.Client whose TLS is a Chrome
// fingerprint with ALPN http/1.1.
func chromeHTTPClient() *http.Client {
	transport := &http.Transport{
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				host = addr
			}
			return dialChromeTLS(ctx, host)
		},
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        4,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: 15 * time.Second,
	}
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}
}

func hatchHeaders(req *http.Request, cookies, accessToken string) {
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Referer", "https://muse.ai/")
	req.Header.Set("Origin", "https://muse.ai")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", cookies)
	if accessToken != "" {
		req.Header.Set("Authorization", "Bearer "+accessToken)
	}
}

func doJSON(client *http.Client, method, url, cookies, accessToken string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	} else if method == http.MethodPost {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return 0, nil, err
	}
	hatchHeaders(req, cookies, accessToken)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, data, err
}

func tokenField(data []byte, key string) (string, error) {
	var d map[string]any
	if err := json.Unmarshal(data, &d); err != nil {
		return "", err
	}
	v, ok := d[key].(string)
	if !ok || v == "" {
		return "", fmt.Errorf("response has no %s", key)
	}
	return v, nil
}

func fetchAccessToken(client *http.Client, cookies string) (string, error) {
	status, data, err := doJSON(client, http.MethodPost,
		"https://muse.ai/api/auth/check", cookies, "", nil)
	if err != nil {
		return "", err
	}
	if status != 200 {
		return "", &authError{fmt.Sprintf("auth/check -> HTTP %d (login expired; run muse login again)", status)}
	}
	return tokenField(data, "access_token")
}

func fetchHatchToken(client *http.Client, cookies, accessToken, vmID string) (string, error) {
	body, _ := json.Marshal(map[string]string{
		"vmAddress": "wss://" + vmID + ".metaaivm.com/",
		"vmName":    vmID,
	})
	status, data, err := doJSON(client, http.MethodPost,
		"https://muse.ai/api/hatch/token", cookies, accessToken, body)
	if err != nil {
		return "", err
	}
	if status != 200 {
		return "", &authError{fmt.Sprintf("hatch/token -> HTTP %d", status)}
	}
	return tokenField(data, "token")
}

type sessionInfo struct {
	VMID string
	raw  map[string]any
}

func fetchSessionInfo(client *http.Client, cookies string) (sessionInfo, error) {
	status, data, err := doJSON(client, http.MethodGet,
		"https://muse.ai/api/session", cookies, "", nil)
	if err != nil {
		return sessionInfo{}, err
	}
	if status != 200 {
		return sessionInfo{}, &authError{fmt.Sprintf("api/session -> HTTP %d (login expired; run muse login again)", status)}
	}
	var d map[string]any
	if err := json.Unmarshal(data, &d); err != nil {
		return sessionInfo{}, errors.New("api/session returned non-JSON")
	}
	vmID, ok := d["vm_id"].(string)
	if !ok || vmID == "" {
		// {"status":"unavailable","vm_resolution_issue":{"kind":"retryable"}}
		return sessionInfo{}, errors.New("personal VM unavailable (restarting?); retry shortly")
	}
	return sessionInfo{VMID: vmID, raw: d}, nil
}

func wakeVM(client *http.Client, cookies, accessToken, vmID string) {
	body, _ := json.Marshal(map[string]any{"vm_id": vmID, "retry_count": 0})
	_, _, _ = doJSON(client, http.MethodPost,
		"https://muse.ai/api/hatch/vm/wake", cookies, accessToken, body)
}
