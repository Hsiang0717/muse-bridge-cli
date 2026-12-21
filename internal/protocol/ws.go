package protocol

// Minimal WebSocket client (RFC 6455) over a uTLS Chrome-fingerprint
// connection: binary messages, fragmentation reassembly, ping/pong.
// Enough for the gateway; no external websocket dependency.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"
)

// dialRaw connects directly, or through the HTTPS_PROXY CONNECT tunnel
// when one is configured (the cloud VM needs it; a home Windows does not).
func dialRaw(ctx context.Context, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 15 * time.Second}
	proxy := os.Getenv("HTTPS_PROXY")
	if proxy == "" {
		proxy = os.Getenv("https_proxy")
	}
	if proxy == "" {
		return d.DialContext(ctx, "tcp", addr)
	}
	u, err := url.Parse(proxy)
	if err != nil {
		return nil, err
	}
	conn, err := d.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", addr, addr)
	if u.User != nil {
		pw, _ := u.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(u.User.Username() + ":" + pw))
		fmt.Fprintf(&b, "Proxy-Authorization: Basic %s\r\n", cred)
	}
	b.WriteString("\r\n")
	if _, err := io.WriteString(conn, b.String()); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		conn.Close()
		return nil, err
	}
	if !strings.Contains(line, " 200") {
		conn.Close()
		return nil, fmt.Errorf("proxy CONNECT failed: %q", strings.TrimSpace(line))
	}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			conn.Close()
			return nil, err
		}
		if l == "\r\n" || l == "\n" {
			break
		}
	}
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// dialChromeTLS opens TCP+uTLS with a Chrome ClientHello and ALPN
// restricted to http/1.1 (the spike verified this shape reaches both
// muse.ai and the hatch gateway edge from the user's Windows).
func dialChromeTLS(ctx context.Context, host string) (net.Conn, error) {
	raw, err := dialRaw(ctx, net.JoinHostPort(host, "443"))
	if err != nil {
		return nil, err
	}
	spec, err := utls.UTLSIdToSpec(utls.HelloChrome_Auto)
	if err != nil {
		raw.Close()
		return nil, err
	}
	for _, ext := range spec.Extensions {
		if alpn, ok := ext.(*utls.ALPNExtension); ok {
			alpn.AlpnProtocols = []string{"http/1.1"}
		}
	}
	conn := utls.UClient(raw, &utls.Config{ServerName: host}, utls.HelloCustom)
	if err := conn.ApplyPreset(&spec); err != nil {
		raw.Close()
		return nil, err
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	return conn, nil
}

// --- websocket ---

type wsConn struct {
	conn net.Conn
	br   *bufio.Reader
	wmu  sync.Mutex
}

type wsUpgradeError struct{ status int }

func (e *wsUpgradeError) Error() string {
	return fmt.Sprintf("websocket upgrade refused: HTTP %d", e.status)
}

// dialWebSocket performs the upgrade GET over uTLS. extraHeaders are
// sent as-is. The URL may carry credentials in its query; errors never
// echo it.
func dialWebSocket(ctx context.Context, rawURL string, extraHeaders map[string]string) (*wsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, errors.New("bad websocket url")
	}
	if u.Scheme != "wss" {
		return nil, errors.New("only wss is supported")
	}
	tlsConn, err := dialChromeTLS(ctx, u.Hostname())
	if err != nil {
		return nil, err
	}
	return wsHandshake(ctx, tlsConn, u, extraHeaders)
}

// dialPlainWebSocket is for the local Chrome DevTools endpoint
// (ws://127.0.0.1:<port>/...), no TLS.
func dialPlainWebSocket(ctx context.Context, rawURL string) (*wsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "ws" {
		return nil, errors.New("bad websocket url")
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, err
	}
	return wsHandshake(ctx, conn, u, nil)
}

func wsHandshake(ctx context.Context, tlsConn net.Conn, u *url.URL, extraHeaders map[string]string) (*wsConn, error) {
	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		tlsConn.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	path := u.RequestURI()
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\n", path)
	fmt.Fprintf(&b, "Host: %s\r\n", u.Host)
	b.WriteString("Upgrade: websocket\r\nConnection: Upgrade\r\n")
	fmt.Fprintf(&b, "Sec-WebSocket-Key: %s\r\n", key)
	b.WriteString("Sec-WebSocket-Version: 13\r\n")
	for k, v := range extraHeaders {
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	b.WriteString("\r\n")
	if deadline, ok := ctx.Deadline(); ok {
		tlsConn.SetDeadline(deadline)
	}
	if _, err := io.WriteString(tlsConn, b.String()); err != nil {
		tlsConn.Close()
		return nil, err
	}
	br := bufio.NewReader(tlsConn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		tlsConn.Close()
		return nil, err
	}
	var status int
	if _, err := fmt.Sscanf(statusLine, "HTTP/1.1 %d", &status); err != nil {
		if _, err2 := fmt.Sscanf(statusLine, "HTTP/1.0 %d", &status); err2 != nil {
			tlsConn.Close()
			return nil, fmt.Errorf("bad upgrade response: %q", strings.TrimSpace(statusLine))
		}
	}
	headers := map[string]string{}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			tlsConn.Close()
			return nil, err
		}
		if l == "\r\n" || l == "\n" {
			break
		}
		if k, v, ok := strings.Cut(l, ":"); ok {
			headers[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
	if status != 101 {
		tlsConn.Close()
		return nil, &wsUpgradeError{status: status}
	}
	// Verify Sec-WebSocket-Accept.
	h := sha1.New()
	h.Write([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	want := base64.StdEncoding.EncodeToString(h.Sum(nil))
	if headers["sec-websocket-accept"] != want {
		tlsConn.Close()
		return nil, errors.New("websocket accept key mismatch")
	}
	tlsConn.SetDeadline(time.Time{})
	return &wsConn{conn: tlsConn, br: br}, nil
}

func (w *wsConn) setReadDeadline(t time.Time) { w.conn.SetReadDeadline(t) }

func (w *wsConn) writeFrame(opcode byte, payload []byte) error {
	w.wmu.Lock()
	defer w.wmu.Unlock()
	return w.writeFrameLocked(opcode, payload)
}

func (w *wsConn) writeFrameLocked(opcode byte, payload []byte) error {
	var maskKey [4]byte
	if _, err := rand.Read(maskKey[:]); err != nil {
		return err
	}
	n := len(payload)
	var hdr bytes.Buffer
	hdr.Grow(14 + n)
	hdr.WriteByte(0x80 | opcode)
	switch {
	case n < 126:
		hdr.WriteByte(0x80 | byte(n))
	case n <= 0xffff:
		hdr.WriteByte(0x80 | 126)
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n))
		hdr.Write(ext[:])
	default:
		hdr.WriteByte(0x80 | 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr.Write(ext[:])
	}
	hdr.Write(maskKey[:])
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ maskKey[i%4]
	}
	hdr.Write(masked)
	_, err := w.conn.Write(hdr.Bytes())
	return err
}

func (w *wsConn) writeBinary(payload []byte) error {
	return w.writeFrame(0x2, payload)
}

func (w *wsConn) writeText(payload []byte) error {
	return w.writeFrame(0x1, payload)
}

// readMessage returns the next complete binary/text message payload,
// answering pings and reassembling fragments along the way.
func (w *wsConn) readMessage() ([]byte, error) {
	var assembled []byte
	for {
		fin, opcode, payload, err := w.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case 0x9: // ping
			if err := w.writeFrame(0xA, payload); err != nil {
				return nil, err
			}
		case 0xA: // pong, ignore
		case 0x8: // close
			return nil, errors.New("websocket closed by server")
		case 0x0, 0x1, 0x2:
			assembled = append(assembled, payload...)
			if fin {
				return assembled, nil
			}
		default:
			return nil, fmt.Errorf("unknown websocket opcode %d", opcode)
		}
	}
}

func (w *wsConn) readFrame() (bool, byte, []byte, error) {
	var head [2]byte
	if _, err := io.ReadFull(w.br, head[:]); err != nil {
		return false, 0, nil, err
	}
	fin := head[0]&0x80 != 0
	opcode := head[0] & 0x0f
	masked := head[1]&0x80 != 0
	length := uint64(head[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(w.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(w.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 64<<20 {
		return false, 0, nil, errors.New("websocket frame too large")
	}
	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(w.br, maskKey[:]); err != nil {
			return false, 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(w.br, payload); err != nil {
		return false, 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= maskKey[i%4]
		}
	}
	return fin, opcode, payload, nil
}

func (w *wsConn) close() {
	// Best-effort close frame with a deadline so a dead peer cannot
	// block shutdown; then close the transport regardless.
	w.wmu.Lock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = w.writeFrameLocked(0x8, nil)
	w.wmu.Unlock()
	w.conn.Close()
}
