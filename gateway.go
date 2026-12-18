package main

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
)

const gatewayHost = "hatch.metaaivm.com"
const hatchAppID = "hatch-web"

type route struct {
	method  string
	verb    string
	path    string
	service int
}

// Only the routes this core uses, from the web client's route table.
var routes = map[string]route{
	"chat.history":           {"chat.history", "GET", "/chat/history", serviceDaemon},
	"chat.stream":            {"chat.stream", "POST", "/chat/stream", serviceDaemon},
	"sessions.list":          {"sessions.list", "GET", "/api/session/list", serviceDaemon},
	"session.start":          {"session.start", "POST", "/session/start", serviceDaemon},
	"session.rename":         {"session.rename", "POST", "/session/rename", serviceDaemon},
	"identity":               {"identity", "GET", "/identity", serviceDaemon},
	"chat.unread_count":      {"chat.unread_count", "GET", "/chat/unread-count", serviceDaemon},
	"chat.subscribe":         {"chat.subscribe", "POST", "/chat/subscribe", serviceDaemon},
	"egress.approvals":       {"egress.approvals", "GET", "/approvals", serviceSentinel},
	"egress.approval.decide": {"egress.approval.decide", "POST", "/approvals/{approval_id}/decide", serviceSentinel},
}

// gateway multiplexes streams over one Noise tunnel. Exactly one
// reader goroutine consumes frames (Noise decrypt is stateful and
// ordered) and dispatches each ServiceFrame to its stream channel,
// so a long-lived chat.subscribe can run beside unary calls.
type gateway struct {
	ws     *wsConn
	noise  *noiseHandshake
	vmID   string
	stream int64
	mu     sync.Mutex // guards stream counter + streams map
	wmu    sync.Mutex // serializes websocket writes
	chunks map[int64]map[uint32][]byte

	streams   map[int64]chan serviceFrame
	readerErr error
	done      chan struct{}
	closeOnce sync.Once
}

type gatewayError struct {
	status  int
	payload string
}

func (e *gatewayError) Error() string {
	return fmt.Sprintf("gateway status=%d %s", e.status, e.payload)
}

// connectGateway runs the full auth exchange and Noise handshake.
// vmID may be empty (discovered via /api/session).
func connectGateway(cookies, vmID string) (*gateway, error) {
	client := chromeHTTPClient()
	if vmID == "" {
		info, err := fetchSessionInfo(client, cookies)
		if err != nil {
			return nil, err
		}
		vmID = info.VMID
	}
	accessToken, err := fetchAccessToken(client, cookies)
	if err != nil {
		return nil, err
	}
	hatchToken, err := fetchHatchToken(client, cookies, accessToken, vmID)
	if err != nil {
		return nil, err
	}
	wsURL := "wss://" + gatewayHost + "/v1/noise?vm_id=" + url.QueryEscape(vmID) +
		"&auth_token=" + url.QueryEscape(hatchToken) + "&app_id=" + hatchAppID

	// A sleeping VM answers 502/503/504 on upgrade; wake once and retry.
	var ws *wsConn
	woke := false
	deadline := time.Now().Add(30 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		ws, err = dialWebSocket(ctx, wsURL, map[string]string{"User-Agent": browserUA})
		cancel()
		if err == nil {
			break
		}
		var upErr *wsUpgradeError
		if errors.As(err, &upErr) && (upErr.status == 502 || upErr.status == 503 || upErr.status == 504) &&
			time.Now().Before(deadline) {
			if !woke {
				woke = true
				wakeVM(client, cookies, accessToken, vmID)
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
	gw := &gateway{
		ws: ws, noise: noise, vmID: vmID, stream: 1,
		chunks:  map[int64]map[uint32][]byte{},
		streams: map[int64]chan serviceFrame{},
		done:    make(chan struct{}),
	}
	gw.start()
	return gw, nil
}

// start initializes stream dispatch and launches the reader.
func (g *gateway) start() {
	if g.streams == nil {
		g.streams = map[int64]chan serviceFrame{}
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
func (g *gateway) reader() {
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
		ch := g.streams[sf.streamID]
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

func (g *gateway) err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.readerErr != nil {
		return g.readerErr
	}
	return errors.New("gateway connection closed")
}

func (g *gateway) close() {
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

// open registers a stream channel, sends one request frame, and
// returns the channel receiving that stream's frames.
func (g *gateway) open(r route, path string, body []byte) (chan serviceFrame, error) {
	req := appRequest{verb: r.verb, path: path, endBody: true}
	req.headers = append(req.headers, header{"x-request-id", newUUID()})
	if len(body) > 0 {
		req.body = body
		req.headers = append(req.headers, header{"content-type", "application/json"})
	}
	g.mu.Lock()
	sid := g.stream
	g.stream++
	ch := make(chan serviceFrame, 64)
	if g.streams == nil {
		g.streams = map[int64]chan serviceFrame{}
	}
	g.streams[sid] = ch
	g.mu.Unlock()
	frame := serviceFrame{streamID: sid, request: &req}
	outer := marshalServiceRequest(r.service, frame.marshal())
	tf := transportFrame{
		chunkID: randomChunkID(), chunkIndex: 0, totalChunks: 1, payload: outer,
	}
	g.wmu.Lock()
	err := g.ws.writeBinary(g.noise.encrypt(tf.marshal()))
	g.wmu.Unlock()
	if err != nil {
		g.unregister(sid)
		return nil, err
	}
	return ch, nil
}

func (g *gateway) unregister(sid int64) {
	g.mu.Lock()
	delete(g.streams, sid)
	g.mu.Unlock()
}

// streamIDOf is only for tests/diagnostics; channels are the handle.
func (g *gateway) nextStreamID() int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stream
}

// readFrame reads one complete ServiceFrame, reassembling transport
// chunks that share a chunk_id (replies over one Noise message).
func (g *gateway) readFrame(deadline time.Time) (serviceFrame, error) {
	for {
		g.ws.setReadDeadline(deadline)
		data, err := g.ws.readMessage()
		if err != nil {
			return serviceFrame{}, err
		}
		pt, err := g.noise.decrypt(data)
		if err != nil {
			return serviceFrame{}, fmt.Errorf("noise decrypt: %w", err)
		}
		tf, err := parseTransportFrame(pt)
		if err != nil {
			return serviceFrame{}, err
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
			return serviceFrame{}, err
		}
		return parseServiceFrame(frameBytes)
	}
}

// call performs one unary request and returns the response body.
// GET params go in the query string; non-GET params are the JSON body,
// matching how the web client builds requests.
func (g *gateway) call(method string, params map[string]any, timeout time.Duration) ([]byte, error) {
	r, ok := routes[method]
	if !ok {
		return nil, fmt.Errorf("unknown route %s", method)
	}
	return g.callRoute(r, method, params, timeout)
}

func (g *gateway) callRoute(r route, method string, params map[string]any, timeout time.Duration) ([]byte, error) {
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
	defer g.unregisterStream(ch)
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var status int32 = -1
	var out []byte
	for {
		var sf serviceFrame
		select {
		case <-timer.C:
			return nil, fmt.Errorf("%s timed out after %s", method, timeout)
		case <-g.done:
			return nil, g.err()
		case sf = <-ch:
		}
		switch {
		case sf.response != nil:
			status = sf.response.status
			out = append(out, sf.response.body...)
			if sf.response.endBody {
				goto done
			}
		case sf.chunk != nil:
			out = append(out, sf.chunk.data...)
			if sf.chunk.endBody {
				goto done
			}
		case sf.reset != nil:
			return nil, &gatewayError{-1, fmt.Sprintf("stream reset %d: %s", sf.reset.code, sf.reset.reason)}
		}
	}
done:
	if status < 200 || status >= 300 {
		payload := truncateUTF8(string(out), 500)
		return nil, &gatewayError{int(status), payload}
	}
	return out, nil
}

func (g *gateway) callJSON(method string, params map[string]any, timeout time.Duration) (map[string]any, error) {
	raw, err := g.call(method, params, timeout)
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
		return nil, &gatewayError{-1, fmt.Sprintf("api error: %v", d["error"])}
	}
	if result, ok := d["result"].(map[string]any); ok {
		return result, nil
	}
	return d, nil
}

func (g *gateway) unregisterStream(ch chan serviceFrame) {
	g.mu.Lock()
	for sid, c := range g.streams {
		if c == ch {
			delete(g.streams, sid)
		}
	}
	g.mu.Unlock()
}

// openStream fires a request and returns its frame channel. Used for
// chat.stream (echo frames, ignored) and chat.subscribe (ndjson
// delta records). Caller should unregisterStream when done.
func (g *gateway) openStream(method string, params map[string]any) (chan serviceFrame, error) {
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

// callPath is call with {placeholder} substitution in the route path.
func (g *gateway) callPath(method string, pathParams, params map[string]any, timeout time.Duration) ([]byte, error) {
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

func (g *gateway) callJSONPath(method string, pathParams, params map[string]any, timeout time.Duration) (map[string]any, error) {
	raw, err := g.callPath(method, pathParams, params, timeout)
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
		return nil, &gatewayError{-1, fmt.Sprintf("api error: %v", d["error"])}
	}
	if result, ok := d["result"].(map[string]any); ok {
		return result, nil
	}
	return d, nil
}
