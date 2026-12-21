package protocol

// Gateway client: WebSocket + Noise XX + protobuf envelope, then unary
// JSON calls. One frame consumer at a time (all calls are sequential),
// matching how the reference client avoids Noise decrypt races.

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"muse/internal/config"
)

type route struct {
	method  string
	verb    string
	path    string
	service int
}

// Gateway multiplexes streams over one Noise tunnel. Exactly one
// reader goroutine consumes frames (Noise decrypt is stateful and
// ordered) and dispatches each ServiceFrame to its stream channel,
// so a long-lived chat.subscribe can run beside unary calls.
type Gateway struct {
	ws     *wsConn
	noise  *noiseHandshake
	vmID   string
	stream int64
	mu     sync.Mutex // guards stream counter + streams map
	wmu    sync.Mutex // serializes websocket writes
	chunks map[int64]map[uint32][]byte

	streams   map[int64]chan ServiceFrame
	readerErr error
	done      chan struct{}
	closeOnce sync.Once
}

type GatewayError struct {
	Status  int
	Payload string
}

func (e *GatewayError) Error() string {
	return fmt.Sprintf("gateway status=%d %s", e.Status, e.Payload)
}

// ConnectGateway runs the full auth exchange and Noise handshake.
// vmID may be empty (discovered via /api/session).
func ConnectGateway(cookies, vmID string) (*Gateway, error) {
	client := ChromeHTTPClient()
	if vmID == "" {
		info, err := FetchSessionInfo(client, cookies)
		if err != nil {
			return nil, err
		}
		vmID = info.VMID
	}
	accessToken, err := FetchAccessToken(client, cookies)
	if err != nil {
		return nil, err
	}
	hatchToken, err := FetchHatchToken(client, cookies, accessToken, vmID)
	if err != nil {
		return nil, err
	}
	wsURL := "wss://" + GatewayHost + GatewayNoisePath + "?vm_id=" + url.QueryEscape(vmID) +
		"&auth_token=" + url.QueryEscape(hatchToken) + "&app_id=" + HatchAppID

	// A sleeping VM answers 502/503/504 on upgrade; wake once and retry.
	var ws *wsConn
	woke := false
	deadline := time.Now().Add(30 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		ws, err = dialWebSocket(ctx, wsURL, map[string]string{"User-Agent": BrowserUA})
		cancel()
		if err == nil {
			break
		}
		var upErr *wsUpgradeError
		if errors.As(err, &upErr) && (upErr.status == 502 || upErr.status == 503 || upErr.status == 504) &&
			time.Now().Before(deadline) {
			if !woke {
				woke = true
				WakeVM(client, cookies, accessToken, vmID)
			}
			time.Sleep(2 * time.Second)
			continue
		}
		return nil, err
	}

	noise, err := newNoiseHandshake(true)
	if err != nil {
		ws.close()
		return nil, err
	}
	msg1, err := noise.writeMessage()
	if err != nil {
		ws.close()
		return nil, err
	}
	ws.setReadDeadline(time.Now().Add(20 * time.Second))
	if err := ws.writeBinary(msg1); err != nil {
		ws.close()
		return nil, err
	}
	msg2, err := ws.readMessage()
	if err != nil {
		ws.close()
		return nil, fmt.Errorf("noise handshake read: %w", err)
	}
	if err := noise.readMessage(msg2); err != nil {
		ws.close()
		return nil, fmt.Errorf("noise handshake msg2: %w", err)
	}
	msg3, err := noise.writeMessage()
	if err != nil {
		ws.close()
		return nil, err
	}
	if err := ws.writeBinary(msg3); err != nil {
		ws.close()
		return nil, err
	}
	ws.setReadDeadline(time.Time{})
	if !noise.done {
		ws.close()
		return nil, errors.New("noise handshake did not finish")
	}
	gw := &Gateway{
		ws: ws, noise: noise, vmID: vmID, stream: 1,
		chunks:  map[int64]map[uint32][]byte{},
		streams: map[int64]chan ServiceFrame{},
		done:    make(chan struct{}),
	}
	gw.start()
	return gw, nil
}

// start initializes stream dispatch and launches the reader.
func (g *Gateway) start() {
	if g.streams == nil {
		g.streams = map[int64]chan ServiceFrame{}
	}
	if g.done == nil {
		g.done = make(chan struct{})
	}
	if g.chunks == nil {
		g.chunks = map[int64]map[uint32][]byte{}
	}
	go g.reader()
}

// reader is the single frame consumer. Frames for unknown streams
// (e.g. chat.stream send echoes) are dropped.
func (g *Gateway) reader() {
	for {
		sf, err := g.readFrame(time.Time{})
		if err != nil {
			g.mu.Lock()
			g.readerErr = err
			g.mu.Unlock()
			close(g.done)
			return
		}
		g.mu.Lock()
		ch := g.streams[sf.StreamID]
		g.mu.Unlock()
		if ch == nil {
			continue
		}
		select {
		case ch <- sf:
		case <-g.done:
			return
		default:
			// Drop if the stream consumer is stalled so the single
			// reader never deadlocks all other active streams.
		}
	}
}

// Done returns a channel that closes when the gateway reader terminates.
func (g *Gateway) Done() <-chan struct{} {
	return g.done
}

// VMID returns the gateway's target VM identifier.
func (g *Gateway) VMID() string {
	return g.vmID
}

// Err returns the reader termination error, or a generic closed error.
func (g *Gateway) Err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.readerErr != nil {
		return g.readerErr
	}
	return errors.New("gateway connection closed")
}

// Close closes the underlying WebSocket connection once.
func (g *Gateway) Close() {
	g.closeOnce.Do(func() { g.ws.close() })
}

func randomChunkID() int64 {
	var b [8]byte
	rand.Read(b[:])
	return int64(binary.LittleEndian.Uint64(b[:]))
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

const maxNoiseChunkBytes = 48 << 10 // stay well under 65,535-byte Noise message cap

// writeEnvelope encrypts and sends outer as one or more contiguous
// NoiseTransportFrame chunks sharing a chunk_id. Holding wmu across all
// chunks preserves Noise nonce ordering and prevents interleaving.
func (g *Gateway) writeEnvelope(outer []byte) error {
	chunkID := randomChunkID()
	total := uint32(1)
	if len(outer) > maxNoiseChunkBytes {
		total = uint32((len(outer) + maxNoiseChunkBytes - 1) / maxNoiseChunkBytes)
	}
	g.wmu.Lock()
	defer g.wmu.Unlock()
	for i := uint32(0); i < total; i++ {
		var slice []byte
		if total == 1 {
			slice = outer
		} else {
			start := int(i) * maxNoiseChunkBytes
			end := min(start+maxNoiseChunkBytes, len(outer))
			slice = outer[start:end]
		}
		tf := transportFrame{
			chunkID: chunkID, chunkIndex: i, totalChunks: total, payload: slice,
		}
		if err := g.ws.writeBinary(g.noise.encrypt(tf.marshal())); err != nil {
			return err
		}
	}
	return nil
}

// open registers a stream channel, sends one request frame, and
// returns the channel receiving that stream's frames.
func (g *Gateway) open(r route, path string, body []byte) (chan ServiceFrame, error) {
	req := AppRequest{Verb: r.verb, Path: path, EndBody: true}
	req.Headers = append(req.Headers, Header{"x-request-id", newUUID()})
	if len(body) > 0 {
		req.Body = body
		req.Headers = append(req.Headers, Header{"content-type", "application/json"})
	}
	g.mu.Lock()
	sid := g.stream
	g.stream++
	ch := make(chan ServiceFrame, 64)
	if g.streams == nil {
		g.streams = map[int64]chan ServiceFrame{}
	}
	g.streams[sid] = ch
	g.mu.Unlock()
	frame := ServiceFrame{StreamID: sid, Request: &req}
	outer := marshalServiceRequest(r.service, frame.marshal())
	if err := g.writeEnvelope(outer); err != nil {
		g.unregister(sid)
		return nil, err
	}
	return ch, nil
}

func (g *Gateway) unregister(sid int64) {
	g.mu.Lock()
	delete(g.streams, sid)
	g.mu.Unlock()
}

// NextStreamID is for tests/diagnostics; channels are the handle.
func (g *Gateway) NextStreamID() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stream
}

// readFrame reads one complete ServiceFrame, reassembling transport
// chunks that share a chunk_id (replies over one Noise message).
func (g *Gateway) readFrame(deadline time.Time) (ServiceFrame, error) {
	for {
		g.ws.setReadDeadline(deadline)
		data, err := g.ws.readMessage()
		if err != nil {
			return ServiceFrame{}, err
		}
		pt, err := g.noise.decrypt(data)
		if err != nil {
			return ServiceFrame{}, fmt.Errorf("noise decrypt: %w", err)
		}
		tf, err := parseTransportFrame(pt)
		if err != nil {
			return ServiceFrame{}, err
		}
		payload := tf.payload
		total := tf.totalChunks
		if total > 1 {
			parts := g.chunks[tf.chunkID]
			if parts == nil {
				parts = map[uint32][]byte{}
				g.chunks[tf.chunkID] = parts
			}
			parts[tf.chunkIndex] = tf.payload
			if uint32(len(parts)) < total {
				continue
			}
			payload = nil
			complete := true
			for i := uint32(0); i < total; i++ {
				p, ok := parts[i]
				if !ok {
					complete = false
					break
				}
				payload = append(payload, p...)
			}
			if !complete {
				continue
			}
			delete(g.chunks, tf.chunkID)
		}
		frameBytes, err := parseServiceResponse(payload)
		if err != nil {
			return ServiceFrame{}, err
		}
		return parseServiceFrame(frameBytes)
	}
}

// Call performs one unary request and returns the response body.
// GET params go in the query string; non-GET params are the JSON body,
// matching how the web client builds requests.
func (g *Gateway) Call(method string, params map[string]any, timeout time.Duration) ([]byte, error) {
	r, ok := routes[method]
	if !ok {
		return nil, fmt.Errorf("unknown route %s", method)
	}
	return g.callRoute(r, method, params, timeout)
}

func (g *Gateway) callRoute(r route, method string, params map[string]any, timeout time.Duration) ([]byte, error) {
	path := r.path
	var body []byte
	if r.verb == http.MethodGet {
		if len(params) > 0 {
			q := url.Values{}
			for k, v := range params {
				if v == nil {
					continue
				}
				q.Set(k, fmt.Sprintf("%v", v))
			}
			if encoded := q.Encode(); encoded != "" {
				path += "?" + encoded
			}
		}
	} else if params != nil {
		var err error
		body, err = json.Marshal(params)
		if err != nil {
			return nil, err
		}
	}

	ch, err := g.open(r, path, body)
	if err != nil {
		return nil, err
	}
	defer g.UnregisterStream(ch)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var status int32 = -1
	var out []byte
	for {
		var sf ServiceFrame
		select {
		case <-timer.C:
			return nil, fmt.Errorf("%s timed out after %s", method, timeout)
		case <-g.done:
			return nil, g.Err()
		case sf = <-ch:
		}
		switch {
		case sf.Response != nil:
			status = sf.Response.Status
			out = append(out, sf.Response.Body...)
			if sf.Response.EndBody {
				goto done
			}
		case sf.Chunk != nil:
			out = append(out, sf.Chunk.Data...)
			if sf.Chunk.EndBody {
				goto done
			}
		case sf.Reset != nil:
			return nil, &GatewayError{-1, fmt.Sprintf("stream reset %d: %s", sf.Reset.Code, sf.Reset.Reason)}
		}
	}
done:
	if status < 200 || status >= 300 {
		payload := config.TruncateUTF8(string(out), 500)
		return nil, &GatewayError{int(status), payload}
	}
	return out, nil
}

func (g *Gateway) CallJSON(method string, params map[string]any, timeout time.Duration) (map[string]any, error) {
	raw, err := g.Call(method, params, timeout)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("non-JSON response from %s", method)
	}
	if ok, isBool := d["ok"].(bool); isBool && !ok {
		return nil, &GatewayError{-1, fmt.Sprintf("api error: %v", d["error"])}
	}
	if result, ok := d["result"].(map[string]any); ok {
		return result, nil
	}
	return d, nil
}

func (g *Gateway) UnregisterStream(ch chan ServiceFrame) {
	g.mu.Lock()
	for sid, c := range g.streams {
		if c == ch {
			delete(g.streams, sid)
		}
	}
	g.mu.Unlock()
}

// OpenStream fires a request and returns its frame channel. Used for
// chat.stream (echo frames, ignored) and chat.subscribe (ndjson
// delta records). Caller should UnregisterStream when done.
func (g *Gateway) OpenStream(method string, params map[string]any) (chan ServiceFrame, error) {
	r, ok := routes[method]
	if !ok {
		return nil, fmt.Errorf("unknown route %s", method)
	}
	body, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return g.open(r, r.path, body)
}

// CallPath is Call with {placeholder} substitution in the route path.
func (g *Gateway) CallPath(method string, pathParams, params map[string]any, timeout time.Duration) ([]byte, error) {
	r, ok := routes[method]
	if !ok {
		return nil, fmt.Errorf("unknown route %s", method)
	}
	path := r.path
	for k, v := range pathParams {
		path = strings.ReplaceAll(path, "{"+k+"}", url.PathEscape(fmt.Sprintf("%v", v)))
	}
	// Temporarily swap the route path by calling the shared core.
	return g.callRoute(route{r.method, r.verb, path, r.service}, method, params, timeout)
}

func (g *Gateway) CallJSONPath(method string, pathParams, params map[string]any, timeout time.Duration) (map[string]any, error) {
	raw, err := g.CallPath(method, pathParams, params, timeout)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return map[string]any{}, nil
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("non-JSON response from %s", method)
	}
	if ok, isBool := d["ok"].(bool); isBool && !ok {
		return nil, &GatewayError{-1, fmt.Sprintf("api error: %v", d["error"])}
	}
	if result, ok := d["result"].(map[string]any); ok {
		return result, nil
	}
	return d, nil
}
