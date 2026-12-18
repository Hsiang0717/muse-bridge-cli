package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTransportFrameRoundtrip(t *testing.T) {
	in := transportFrame{chunkID: -123456789, chunkIndex: 2, totalChunks: 3, payload: []byte("hello")}
	out, err := parseTransportFrame(in.marshal())
	if err != nil {
		t.Fatal(err)
	}
	if out.chunkID != in.chunkID || out.chunkIndex != 2 || out.totalChunks != 3 ||
		string(out.payload) != "hello" {
		t.Fatalf("mismatch: %+v", out)
	}
}

func TestServiceFrameRequestRoundtrip(t *testing.T) {
	req := appRequest{
		verb: "POST", path: "/chat/stream", endBody: true,
		headers: []header{{"x-request-id", "abc"}, {"content-type", "application/json"}},
		body:    []byte(`{"items":[]}`),
	}
	frame := serviceFrame{streamID: 7, request: &req}
	outer := marshalServiceRequest(serviceDaemon, frame.marshal())
	fields, err := parseWire(outer)
	if err != nil {
		t.Fatal(err)
	}
	var payload []byte
	for _, f := range fields {
		if f.num == 2 {
			payload = f.bval
		}
	}
	parsed, err := parseServiceFrame(payload)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.streamID != 7 {
		t.Fatalf("stream id %d", parsed.streamID)
	}
}

// Build a ServiceResponse{ServiceFrame{response}} the way the server
// would, using the same wire primitives, and parse it back.
func TestServiceResponseParse(t *testing.T) {
	var resp []byte
	resp = appendUint32Field(resp, 1, 200)
	resp = appendBytesField(resp, 2, header{"content-type", "application/json"}.marshal())
	resp = appendBytesField(resp, 3, []byte(`{"ok":true}`))
	resp = appendBoolField(resp, 4, true)
	var frame []byte
	frame = appendInt64Field(frame, 1, 3)
	frame = appendBytesField(frame, 3, resp)
	var outer []byte
	outer = appendBytesField(outer, 1, frame)

	frameBytes, err := parseServiceResponse(outer)
	if err != nil {
		t.Fatal(err)
	}
	sf, err := parseServiceFrame(frameBytes)
	if err != nil {
		t.Fatal(err)
	}
	if sf.streamID != 3 || sf.response == nil || sf.response.status != 200 ||
		!sf.response.endBody || string(sf.response.body) != `{"ok":true}` ||
		len(sf.response.headers) != 1 || sf.response.headers[0].value != "application/json" {
		t.Fatalf("mismatch: %+v resp=%+v", sf, sf.response)
	}
}

func TestBodyChunkAndResetParse(t *testing.T) {
	var chunk []byte
	chunk = appendBytesField(chunk, 1, []byte("part"))
	chunk = appendBoolField(chunk, 2, true)
	var frame []byte
	frame = appendInt64Field(frame, 1, 9)
	frame = appendBytesField(frame, 4, chunk)
	sf, err := parseServiceFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if sf.chunk == nil || string(sf.chunk.data) != "part" || !sf.chunk.endBody {
		t.Fatalf("chunk mismatch: %+v", sf.chunk)
	}

	var reset []byte
	reset = appendUint32Field(reset, 1, 2)
	reset = appendStringField(reset, 2, "gone")
	frame = appendInt64Field(nil, 1, 9)
	frame = appendBytesField(frame, 5, reset)
	sf, err = parseServiceFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if sf.reset == nil || sf.reset.code != 2 || sf.reset.reason != "gone" {
		t.Fatalf("reset mismatch: %+v", sf.reset)
	}
}

func TestNoiseXXLoopback(t *testing.T) {
	initiator, err := newNoiseHandshake(true)
	if err != nil {
		t.Fatal(err)
	}
	responder, err := newNoiseHandshake(false)
	if err != nil {
		t.Fatal(err)
	}
	msg1, err := initiator.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if len(msg1) != 32 {
		t.Fatalf("msg1 len %d, want 32 (e only, empty payload)", len(msg1))
	}
	if err := responder.readMessage(msg1); err != nil {
		t.Fatal(err)
	}
	msg2, err := responder.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if len(msg2) != 32+48+16 {
		t.Fatalf("msg2 len %d, want 96", len(msg2))
	}
	if err := initiator.readMessage(msg2); err != nil {
		t.Fatal(err)
	}
	msg3, err := initiator.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if len(msg3) != 48+16 {
		t.Fatalf("msg3 len %d, want 64", len(msg3))
	}
	if err := responder.readMessage(msg3); err != nil {
		t.Fatal(err)
	}
	if !initiator.done || !responder.done {
		t.Fatal("handshake not done")
	}
	// Transport both ways, several messages (nonce counters advance).
	for _, text := range []string{"one", "two", strings.Repeat("x", 70000)} {
		ct := initiator.encrypt([]byte(text))
		pt, err := responder.decrypt(ct)
		if err != nil || string(pt) != text {
			t.Fatalf("i->r %q: %v", text[:3], err)
		}
		ct = responder.encrypt([]byte(text))
		pt, err = initiator.decrypt(ct)
		if err != nil || string(pt) != text {
			t.Fatalf("r->i %q: %v", text[:3], err)
		}
	}
	// Tampered ciphertext must fail.
	ct := initiator.encrypt([]byte("secret"))
	ct[0] ^= 0xff
	if _, err := responder.decrypt(ct); err == nil {
		t.Fatal("tampered ciphertext decrypted")
	}
}

// Official Noise test vector for Noise_XX_25519_AESGCM_SHA256 with
// empty handshake payloads (noiseprotocol.org vectors, also shipped
// with flynn/noise). A self-consistent loopback cannot catch spec
// deviations both sides share; this vector caught the AESGCM nonce
// endianness bug that made the gateway drop the connection at msg3.
func TestNoiseXXOfficialVector(t *testing.T) {
	mustHex := func(s string) []byte {
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	preset := func(initiator bool, staticPriv, ephPriv string) *noiseHandshake {
		n, err := newNoiseHandshake(initiator)
		if err != nil {
			t.Fatal(err)
		}
		if n.s, err = keypairFromPriv(mustHex(staticPriv)); err != nil {
			t.Fatal(err)
		}
		if n.e, err = keypairFromPriv(mustHex(ephPriv)); err != nil {
			t.Fatal(err)
		}
		return n
	}
	initiator := preset(true,
		"000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f",
		"202122232425262728292a2b2c2d2e2f303132333435363738393a3b3c3d3e3f")
	responder := preset(false,
		"0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20",
		"4142434445464748494a4b4c4d4e4f505152535455565758595a5b5c5d5e5f60")

	msg0, err := initiator.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if want := "358072d6365880d1aeea329adf9121383851ed21a28e3b75e965d0d2cd166254"; hex.EncodeToString(msg0) != want {
		t.Fatalf("msg0 = %x, want %s", msg0, want)
	}
	if err := responder.readMessage(msg0); err != nil {
		t.Fatal(err)
	}
	msg1, err := responder.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if want := "64b101b1d0be5a8704bd078f9895001fc03e8e9f9522f188dd128d9846d484665393019dbd6f438795da206db0886610b26108e424142c2e9b5fd1f7ea70cde8767ce62d7e3c0e9bcefe4ab872c0505b9e824df091b74ffe10a2b32809cab21f"; hex.EncodeToString(msg1) != want {
		t.Fatalf("msg1 = %x, want %s", msg1, want)
	}
	if err := initiator.readMessage(msg1); err != nil {
		t.Fatal(err)
	}
	msg2, err := initiator.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if want := "e610eadc4b00c17708bf223f29a66f02342fbedf6c0044736544b9271821ae40e70144cecd9d265dffdc5bb8e051c3f83db32a425e04d8f510c58a43325fbc56"; hex.EncodeToString(msg2) != want {
		t.Fatalf("msg2 = %x, want %s", msg2, want)
	}
	if err := responder.readMessage(msg2); err != nil {
		t.Fatal(err)
	}
	// Transport: initiator -> responder, then responder -> initiator.
	ct := initiator.encrypt(mustHex("79656c6c6f777375626d6172696e65")) // "yellowsubmarine"
	if want := "9ea1da1ec3bfecfffab213e537ed1791bfa887dd9c631351b3f63d6315ab9a"; hex.EncodeToString(ct) != want {
		t.Fatalf("transport i->r = %x, want %s", ct, want)
	}
	if pt, err := responder.decrypt(ct); err != nil || string(pt) != "yellowsubmarine" {
		t.Fatalf("responder decrypt: %q %v", pt, err)
	}
	ct = responder.encrypt(mustHex("7375626d6172696e6579656c6c6f77")) // "submarineyellow"
	if want := "217c5111fad7afde33bd28abaff3def88a57ab50515115d23a10f28621f842"; hex.EncodeToString(ct) != want {
		t.Fatalf("transport r->i = %x, want %s", ct, want)
	}
	if pt, err := initiator.decrypt(ct); err != nil || string(pt) != "submarineyellow" {
		t.Fatalf("initiator decrypt: %q %v", pt, err)
	}
}

// Recorded-shape fixture: a chat.history reply larger than one Noise
// message (65535 bytes) arrives as interleaved NoiseTransportFrame
// chunks, and the body itself is split across response + body_chunk.
// Exercises the full callJSON path over a pipe, including decrypting
// many transport messages (nonce > 1).
func TestHistoryLargeChunkedResponse(t *testing.T) {
	initiator, err := newNoiseHandshake(true)
	if err != nil {
		t.Fatal(err)
	}
	responder, err := newNoiseHandshake(false)
	if err != nil {
		t.Fatal(err)
	}
	m1, _ := initiator.writeMessage()
	if err := responder.readMessage(m1); err != nil {
		t.Fatal(err)
	}
	m2, _ := responder.writeMessage()
	if err := initiator.readMessage(m2); err != nil {
		t.Fatal(err)
	}
	m3, _ := initiator.writeMessage()
	if err := responder.readMessage(m3); err != nil {
		t.Fatal(err)
	}

	clientConn, serverConn := net.Pipe()
	gw := &gateway{
		ws:     &wsConn{conn: clientConn, br: bufio.NewReader(clientConn)},
		noise:  initiator,
		stream: 1,
		chunks: map[int64]map[uint32][]byte{},
	}
	gw.start()
	defer gw.close()

	bigText := strings.Repeat("歷", 40000) // ~120 KB of UTF-8
	bodyJSON, _ := json.Marshal(map[string]any{
		"chat_events": []any{map[string]any{
			"event_name": "message.assistant", "seq": 42,
			"payload": map[string]any{
				"display_text": bigText, "status": "completed", "message_id": "m1",
			},
		}},
	})

	writeWSFrame := func(payload []byte) {
		var hdr bytes.Buffer
		hdr.WriteByte(0x82)
		switch n := len(payload); {
		case n < 126:
			hdr.WriteByte(byte(n))
		case n <= 0xffff:
			hdr.WriteByte(126)
			var ext [2]byte
			binary.BigEndian.PutUint16(ext[:], uint16(n))
			hdr.Write(ext[:])
		default:
			hdr.WriteByte(127)
			var ext [8]byte
			binary.BigEndian.PutUint64(ext[:], uint64(n))
			hdr.Write(ext[:])
		}
		serverConn.Write(hdr.Bytes())
		serverConn.Write(payload)
	}
	// sendFrame encrypts one ServiceFrame, splitting the
	// ServiceResponse payload into transport chunks of chunkSize.
	sendFrame := func(frameBytes []byte, chunkID int64, chunkSize int) {
		outer := appendBytesField(nil, 1, frameBytes)
		total := (len(outer) + chunkSize - 1) / chunkSize
		for i := 0; i < total; i++ {
			lo, hi := i*chunkSize, (i+1)*chunkSize
			if hi > len(outer) {
				hi = len(outer)
			}
			tf := transportFrame{
				chunkID: chunkID, chunkIndex: uint32(i),
				totalChunks: uint32(total), payload: outer[lo:hi],
			}
			writeWSFrame(responder.encrypt(tf.marshal()))
		}
	}

	go func() {
		// Drain the client's request frame (masked, one WS frame).
		br := bufio.NewReader(serverConn)
		head := make([]byte, 2)
		if _, err := br.Read(head); err != nil {
			return
		}
		length := int(head[1] & 0x7f)
		if length == 126 {
			ext := make([]byte, 2)
			br.Read(ext)
			length = int(binary.BigEndian.Uint16(ext))
		}
		rest := make([]byte, 4+length) // mask key + payload
		for got := 0; got < len(rest); {
			n, err := br.Read(rest[got:])
			if err != nil {
				return
			}
			got += n
		}
		// Response frame: first 60 KB of body, end_body=false.
		var resp []byte
		resp = appendUint32Field(resp, 1, 200)
		resp = appendBytesField(resp, 3, bodyJSON[:60000])
		frame := appendInt64Field(nil, 1, 1)
		frame = appendBytesField(frame, 3, resp)
		sendFrame(frame, 111, 40000)
		// Body chunk frame: remainder, end_body=true.
		var chunk []byte
		chunk = appendBytesField(chunk, 1, bodyJSON[60000:])
		chunk = appendBoolField(chunk, 2, true)
		frame = appendInt64Field(nil, 1, 1)
		frame = appendBytesField(frame, 4, chunk)
		sendFrame(frame, 222, 40000)
	}()

	events, err := gw.history(1)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(events) != 1 || eventSeq(events[0]) != 42 ||
		eventText(events[0]) != bigText {
		t.Fatalf("history mismatch: %d events", len(events))
	}
}

func TestParseCookies(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"hatch_sess=abc; datr=xyz", "hatch_sess=abc; datr=xyz"},
		{`{"cookies":{"hatch_sess":"abc"}}`, "hatch_sess=abc"},
		{"#HttpOnly_.muse.ai\tTRUE\t/\tTRUE\t1893456000\thatch_sess\tabc\n" +
			".example.com\tTRUE\t/\tTRUE\t1893456000\tother\tnope\n",
			"hatch_sess=abc"},
	}
	for _, c := range cases {
		got, err := parseCookies(c.in)
		if err != nil {
			t.Fatalf("%q: %v", c.in, err)
		}
		if got != c.want {
			t.Fatalf("%q: got %q want %q", c.in, got, c.want)
		}
	}
	if _, err := parseCookies("nothing here"); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestIsReply(t *testing.T) {
	base := map[string]any{
		"event_name": "message.assistant",
		"seq":        float64(10),
		"payload": map[string]any{
			"display_text": "hi", "status": "completed", "message_id": "m1",
		},
	}
	if !isReply(base, 9) {
		t.Fatal("genuine reply rejected")
	}
	if isReply(base, 10) {
		t.Fatal("old reply accepted")
	}
	push := map[string]any{
		"event_name": "message.assistant", "seq": float64(11),
		"reply_to_message_id": "m2",
		"payload": map[string]any{
			"display_text": "background", "status": "completed", "message_id": "m2",
		},
	}
	if isReply(push, 9) {
		t.Fatal("proactive push accepted as reply")
	}
	partial := map[string]any{
		"event_name": "message.assistant", "seq": float64(12),
		"payload": map[string]any{"display_text": "partial", "message_id": "m3"},
	}
	if isReply(partial, 9) {
		t.Fatal("unfinished reply accepted")
	}
	quote := map[string]any{
		"event_name": "message.assistant", "seq": float64(13),
		"reply_to_message_id": "user-msg",
		"payload": map[string]any{
			"display_text": "answer", "status": "completed", "message_id": "m4",
		},
	}
	if !isReply(quote, 9) {
		t.Fatal("quoting reply rejected")
	}
}

type mockSender struct{ got []string }

func (m *mockSender) Send(text string) (string, error) {
	m.got = append(m.got, text)
	return "reply to: " + text, nil
}

func TestTerminalLoop(t *testing.T) {
	in := strings.NewReader("hello\n<<<BEGIN>>>\nline1\nline2\n<<<SEND>>>\n\n")
	var out bytes.Buffer
	mock := &mockSender{}
	runTerminal(in, &out, mock)
	// Messages carry a [project: ...] prefix; markers stay stable.
	if len(mock.got) != 2 || !strings.HasSuffix(mock.got[0], "\nhello") ||
		!strings.HasSuffix(mock.got[1], "\nline1\nline2") ||
		!strings.HasPrefix(mock.got[0], "[project: ") {
		t.Fatalf("sender got %q", mock.got)
	}
	// Each message is acknowledged on arrival, before its reply.
	// (With an instant mock sender the acks may all land before the
	// first reply, so check the markers, not the exact interleave.)
	got := out.String()
	for _, marker := range []string{
		"<<<MUSE-READY>>>", "<<<MUSE-RECEIVED #1>>>", "<<<MUSE-RECEIVED #2>>>",
		"reply to: " + mock.got[0], "reply to: " + mock.got[1],
	} {
		if !strings.Contains(got, marker) {
			t.Fatalf("output missing %q:\n%q", marker, got)
		}
	}
	if strings.Count(got, "<<<MUSE-REPLY-BEGIN>>>") != 2 ||
		strings.Count(got, "<<<MUSE-REPLY-END>>>") != 2 {
		t.Fatalf("reply markers unbalanced:\n%q", got)
	}
}

// blockingSender holds the first reply until released, simulating a
// slow gateway turn.
type blockingSender struct {
	release chan struct{}
	once    sync.Once
}

func (b *blockingSender) Send(text string) (string, error) {
	b.once.Do(func() { <-b.release })
	return "reply to: " + text, nil
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// A message that arrives while a reply is still generating must be
// acknowledged immediately (queued), not after the reply lands —
// otherwise the sending agent cannot tell queued from lost.
func TestTerminalAckWhileBusy(t *testing.T) {
	inR, inW := io.Pipe()
	out := &lockedBuffer{}
	sender := &blockingSender{release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		runTerminal(inR, out, sender)
		close(done)
	}()

	waitFor := func(marker string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(out.String(), marker) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("never saw %q; output:\n%q", marker, out.String())
	}

	if _, err := io.WriteString(inW, "first\n"); err != nil {
		t.Fatal(err)
	}
	waitFor("<<<MUSE-RECEIVED #1>>>")
	if _, err := io.WriteString(inW, "second\n"); err != nil {
		t.Fatal(err)
	}
	// First reply is still blocked, yet the second message is acked.
	waitFor("<<<MUSE-RECEIVED #2>>>")
	if strings.Contains(out.String(), "<<<MUSE-REPLY-BEGIN>>>") {
		t.Fatalf("reply printed before release:\n%q", out.String())
	}
	close(sender.release)
	inW.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("terminal loop did not finish")
	}
	got := out.String()
	if strings.Index(got, "first") > strings.Index(got, "second") ||
		strings.Count(got, "<<<MUSE-REPLY-BEGIN>>>") != 2 {
		t.Fatalf("replies out of order or missing:\n%q", got)
	}
}
