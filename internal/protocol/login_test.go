package protocol

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// mockCDP serves /json/list and a websocket that answers
// Network.getCookies: empty at first, then with hatch_sess, simulating
// the user finishing login while we poll.
type mockCDP struct {
	port       int
	cookieHits atomic.Int32
}

func startMockCDP(t *testing.T) *mockCDP {
	t.Helper()
	m := &mockCDP{}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"type":"page","url":"https://muse.ai/","webSocketDebuggerUrl":"ws://127.0.0.1:%d/devtools/page/1"}]`, m.port)
	})
	mux.HandleFunc("/devtools/page/1", m.serveWS)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m.port = ln.Addr().(*net.TCPAddr).Port
	go http.Serve(ln, mux)
	t.Cleanup(func() { ln.Close() })
	return m
}

func (m *mockCDP) serveWS(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Sec-WebSocket-Key")
	h := sha1.New()
	h.Write([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	accept := base64.StdEncoding.EncodeToString(h.Sum(nil))
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", 500)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	fmt.Fprintf(brw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept)
	brw.Flush()
	br := brw.Reader
	for {
		payload, opcode, err := readClientFrame(br)
		if err != nil {
			return
		}
		if opcode == 0x8 {
			return
		}
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			continue
		}
		var result string
		switch req.Method {
		case "Network.enable":
			result = `{}`
		case "Network.getCookies":
			if m.cookieHits.Add(1) < 3 {
				result = `{"cookies":[{"name":"datr","value":"x","domain":".muse.ai"}]}`
			} else {
				result = `{"cookies":[` +
					`{"name":"datr","value":"x","domain":".muse.ai"},` +
					`{"name":"hatch_sess","value":"s3cret","domain":".muse.ai"},` +
					`{"name":"other","value":"no","domain":".example.com"}]}`
			}
		default:
			result = `{}`
		}
		resp := fmt.Sprintf(`{"id":%d,"result":%s}`, req.ID, result)
		if err := writeServerFrame(conn, []byte(resp)); err != nil {
			return
		}
	}
}

func readClientFrame(br *bufio.Reader) ([]byte, byte, error) {
	var head [2]byte
	if _, err := io.ReadFull(br, head[:]); err != nil {
		return nil, 0, err
	}
	opcode := head[0] & 0x0f
	masked := head[1]&0x80 != 0
	length := uint64(head[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		io.ReadFull(br, ext[:])
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		io.ReadFull(br, ext[:])
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		io.ReadFull(br, mask[:])
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		return nil, 0, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return payload, opcode, nil
}

func writeServerFrame(conn net.Conn, payload []byte) error {
	var hdr []byte
	hdr = append(hdr, 0x81)
	switch n := len(payload); {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n <= 0xffff:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 127)
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		hdr = append(hdr, ext[:]...)
	}
	if _, err := conn.Write(hdr); err != nil {
		return err
	}
	_, err := conn.Write(payload)
	return err
}

func TestPollCookiesMockCDP(t *testing.T) {
	m := startMockCDP(t)
	validated := ""
	header, err := pollCookies(m.port, time.Now().Add(30*time.Second), func(h string) error {
		validated = h
		if !strings.Contains(h, "hatch_sess=s3cret") {
			return errors.New("no session yet")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if header != validated {
		t.Fatalf("header %q != validated %q", header, validated)
	}
	if !strings.HasPrefix(header, "hatch_sess=s3cret") {
		t.Fatalf("hatch_sess not first: %q", header)
	}
	if strings.Contains(header, "other=") {
		t.Fatalf("foreign cookie leaked: %q", header)
	}
	if m.cookieHits.Load() < 3 {
		t.Fatalf("expected polling, got %d hits", m.cookieHits.Load())
	}
}

func TestPollCookiesTimeout(t *testing.T) {
	m := startMockCDP(t)
	// Validate always fails: poll must time out, not hang or succeed.
	_, err := pollCookies(m.port, time.Now().Add(3*time.Second), func(h string) error {
		return errors.New("still not accepted")
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout, got %v", err)
	}
}

func TestFindBrowserExplicitMissing(t *testing.T) {
	if _, err := findBrowser("/nonexistent/chrome-xyz"); err == nil {
		t.Fatal("expected error for missing explicit browser")
	}
}
