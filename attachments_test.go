package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPrepareChatItemsAndChunkedUpload(t *testing.T) {
	dir := t.TempDir()
	pngBytes := makeTestPNG(t)
	pngPath := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(pngPath, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	pdfBytes := []byte("%PDF-1.4\nhello pdf\n")
	pdfPath := filepath.Join(dir, "note.pdf")
	if err := os.WriteFile(pdfPath, pdfBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	bigSize := maxInlineFileBytes + 64*1024
	bigPath := filepath.Join(dir, "archive.bin")
	bigBytes := bytes.Repeat([]byte("A"), bigSize)
	if err := os.WriteFile(bigPath, bigBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("KEY=secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Sensitive files must be rejected.
	if _, err := prepareChatItems("hi", []string{envPath}, dir, nil); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("expected sensitive file denial, got %v", err)
	}

	// Inline PNG, inline PDF, and large file_ref via chunked fs.write.
	var chunks []map[string]any
	uploadFn := func(filename string, data []byte) (string, error) {
		return uploadFileChunks(filename, data, func(params map[string]any) error {
			chunks = append(chunks, params)
			return nil
		})
	}
	items, err := prepareChatItems("see files", []string{pngPath, pdfPath, bigPath}, dir, uploadFn)
	if err != nil {
		t.Fatalf("prepareChatItems failed: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("expected 4 items (text+png+pdf+file_ref), got %d", len(items))
	}
	if items[0]["type"] != "text" || items[0]["text"] != "see files" {
		t.Fatalf("unexpected text item: %+v", items[0])
	}
	if items[1]["type"] != "image" || items[1]["mime_type"] != "image/png" || items[1]["filename"] != "shot.png" {
		t.Fatalf("unexpected image item: %+v", items[1])
	}
	decodedPNG, err := base64.StdEncoding.DecodeString(items[1]["data_base64"].(string))
	if err != nil || !bytes.Equal(decodedPNG, pngBytes) {
		t.Fatalf("image base64 round-trip mismatch: err=%v len=%d", err, len(decodedPNG))
	}
	if items[2]["type"] != "file" || items[2]["mime_type"] != "application/pdf" || items[2]["filename"] != "note.pdf" {
		t.Fatalf("unexpected file item: %+v", items[2])
	}
	if items[3]["type"] != "file_ref" {
		t.Fatalf("expected file_ref for large file, got %+v", items[3])
	}
	refPath, _ := items[3]["path"].(string)
	if !strings.HasPrefix(refPath, "workspace/user/files/") || strings.HasPrefix(refPath, "/") {
		t.Fatalf("unexpected file_ref path (must lack leading slash): %q", refPath)
	}
	if len(chunks) < 2 {
		t.Fatalf("expected multi-chunk fs.write, got %d chunks", len(chunks))
	}
	if chunks[0]["path"] != "/"+refPath || chunks[0]["overwrite"] != true || chunks[0]["append"] != false || chunks[0]["create_parent"] != true {
		t.Fatalf("unexpected chunk 0 params: %+v", chunks[0])
	}
	if chunks[1]["path"] != "/"+refPath || chunks[1]["overwrite"] != false || chunks[1]["append"] != true || chunks[1]["create_parent"] != false {
		t.Fatalf("unexpected chunk 1 params: %+v", chunks[1])
	}
}

func TestCollectAutoUploadMentionsAndTUIAttach(t *testing.T) {
	dir := t.TempDir()
	withTempConfig(t, dir)
	withServeRoot(t, dir)

	for name, body := range map[string][]byte{
		"pic.png": makeTestPNG(t),
		"doc.pdf": []byte("%PDF-1.4\n"),
		"main.go": []byte("package main\n"),
		".env":    []byte("SECRET=1"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	uploads, skipped := collectAutoUploadMentions("check @pic.png @doc.pdf @main.go @.env", dir)
	if len(uploads) != 2 {
		t.Fatalf("expected 2 auto-uploads (pic.png, doc.pdf), got %v", uploads)
	}
	if len(skipped) != 1 || skipped[0] != ".env" {
		t.Fatalf("expected .env skipped as sensitive, got %v", skipped)
	}

	var (
		mu       sync.Mutex
		gotPaths []string
	)
	done := make(chan struct{}, 1)
	sender := &gatewaySender{
		sendItemsFn: func(sessionID, text string, attachPaths []string, onPartial, onTool func(string)) (string, error) {
			mu.Lock()
			gotPaths = append([]string(nil), attachPaths...)
			mu.Unlock()
			done <- struct{}{}
			return "ok", nil
		},
	}
	m := initialTUIModel(sender)
	m.sess = session{ID: "s1", Title: "muse: demo"}
	m.sessReady = true

	// Sensitive file rejected by /attach.
	m.slash("/attach .env")
	if len(m.pendingAttachments) != 0 || !strings.Contains(m.notice, "無法附加") {
		t.Fatalf("expected /attach .env to be rejected, pending=%v notice=%q", m.pendingAttachments, m.notice)
	}

	// Valid file staged then cleared.
	m.slash("/attach pic.png")
	if len(m.pendingAttachments) != 1 {
		t.Fatalf("expected 1 staged attachment, got %v", m.pendingAttachments)
	}
	if !strings.Contains(m.buildStatusText(), "附件 1") {
		t.Fatalf("status bar missing attachment count: %q", m.buildStatusText())
	}
	m.slash("/attach clear")
	if len(m.pendingAttachments) != 0 {
		t.Fatalf("expected cleared attachments, got %v", m.pendingAttachments)
	}

	// Re-stage and submit: pendingAttachments consumed and passed to sendItemsFn.
	m.slash("/attach pic.png")
	m.submitText("describe this")
	if len(m.pendingAttachments) != 0 {
		t.Fatal("pendingAttachments should clear upon submit")
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for sendItemsFn")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gotPaths) != 1 || filepath.Base(gotPaths[0]) != "pic.png" {
		t.Fatalf("expected pic.png passed to sendItemsFn, got %v", gotPaths)
	}
}

func TestNoiseOutboundChunkingRoundTrip(t *testing.T) {
	// Verify outbound multi-chunk splitting produces valid transportFrames
	// matching the server's chunk_id/chunk_index/total_chunks reassembly.
	raw := bytes.Repeat([]byte("MUSE-CHUNK-"), 10000) // ~110 KiB -> 3 chunks at 48 KiB
	chunkID := randomChunkID()
	total := uint32((len(raw) + maxNoiseChunkBytes - 1) / maxNoiseChunkBytes)
	if total < 3 {
		t.Fatalf("expected >= 3 chunks, got %d", total)
	}

	// Build two Noise peers (initiator <-> responder) and verify full encrypt/decrypt.
	initH, err := newNoiseHandshake(true)
	if err != nil {
		t.Fatal(err)
	}
	respH, err := newNoiseHandshake(false)
	if err != nil {
		t.Fatal(err)
	}
	m1, err := initH.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if err := respH.readMessage(m1); err != nil {
		t.Fatal(err)
	}
	m2, err := respH.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if err := initH.readMessage(m2); err != nil {
		t.Fatal(err)
	}
	m3, err := initH.writeMessage()
	if err != nil {
		t.Fatal(err)
	}
	if err := respH.readMessage(m3); err != nil {
		t.Fatal(err)
	}

	parts := map[uint32][]byte{}
	for i := uint32(0); i < total; i++ {
		start := int(i) * maxNoiseChunkBytes
		end := min(start+maxNoiseChunkBytes, len(raw))
		tf := transportFrame{
			chunkID: chunkID, chunkIndex: i, totalChunks: total, payload: raw[start:end],
		}
		ct := initH.encrypt(tf.marshal())
		if len(ct) >= 65535 {
			t.Fatalf("chunk %d ciphertext %d exceeds Noise 65535 limit", i, len(ct))
		}
		pt, err := respH.decrypt(ct)
		if err != nil {
			t.Fatalf("decrypt chunk %d failed: %v", i, err)
		}
		gotTF, err := parseTransportFrame(pt)
		if err != nil {
			t.Fatalf("parseTransportFrame chunk %d failed: %v", i, err)
		}
		parts[gotTF.chunkIndex] = gotTF.payload
	}

	var reassembled []byte
	for i := uint32(0); i < total; i++ {
		reassembled = append(reassembled, parts[i]...)
	}
	if !bytes.Equal(reassembled, raw) {
		t.Fatalf("reassembled payload mismatch: got %d bytes, want %d bytes", len(reassembled), len(raw))
	}
}
