package session

// Image and binary file attachment support matching live muse.ai wire shapes:
//   - Inline image:    {"type":"image","mime_type":"image/...","data_base64":"...","filename":"..."}
//   - Inline file:     {"type":"file","mime_type":"...","data_base64":"...","filename":"..."}
//   - Uploaded ref:    {"type":"file_ref","mime_type":"...","path":"workspace/user/files/...","filename":"..."}
//     after chunked POST /fs/write (leading "/" on fs.write path, no leading "/" on file_ref.path).
// Sensitive paths (internal/config/security.go) are strictly blocked from upload.

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"muse/internal/config"
	"muse/internal/i18n"
	"muse/internal/protocol"
)

const (
	MaxInlineImageBytes = 10 << 20 // 10 MiB inline image limit
	MaxInlineFileBytes  = 4 << 20  // 4 MiB inline file limit; larger uses fs.write + file_ref
	MaxTotalInlineBytes = 12 << 20 // 12 MiB total inline budget per turn
	MaxUploadFileBytes  = 20 << 20 // 20 MiB per-file hard cap
	FSWriteChunkBytes   = 256 << 10
)

var (
	sanitizeBaseRE = regexp.MustCompile(`[^a-zA-Z0-9._-]`)
	sanitizeExtRE  = regexp.MustCompile(`[^a-zA-Z0-9.]`)

	attachmentExtMIME = map[string]string{
		".png":  "image/png",
		".jpg":  "image/jpeg",
		".jpeg": "image/jpeg",
		".gif":  "image/gif",
		".webp": "image/webp",
		".pdf":  "application/pdf",
		".mp4":  "video/mp4",
		".mov":  "video/quicktime",
		".webm": "video/webm",
		".mp3":  "audio/mpeg",
		".wav":  "audio/wav",
		".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
		".zip":  "application/zip",
		".csv":  "text/csv",
		".json": "application/json",
		".txt":  "text/plain",
		".md":   "text/markdown",
	}

	autoUploadExts = map[string]bool{
		".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true,
		".pdf": true, ".docx": true, ".xlsx": true, ".pptx": true, ".zip": true,
		".mp3": true, ".wav": true, ".mp4": true, ".mov": true, ".webm": true,
	}
)

func HumanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	}
}

func ResolveAttachmentPath(path, baseDir string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) && baseDir != "" {
		p = filepath.Join(baseDir, p)
	}
	return filepath.Clean(p)
}

func ValidateAttachmentPath(path, baseDir string) (string, os.FileInfo, error) {
	p := ResolveAttachmentPath(path, baseDir)
	if p == "" {
		return "", nil, fmt.Errorf("empty attachment path")
	}
	resolved := p
	if r, err := filepath.EvalSymlinks(p); err == nil {
		resolved = r
	}
	if config.IsSensitivePath(path) || config.IsSensitivePath(p) || config.IsSensitivePath(resolved) || config.IsSensitivePath(filepath.Base(resolved)) {
		return "", nil, fmt.Errorf("access denied: %s is a sensitive path", path)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, err
	}
	if info.IsDir() {
		return "", nil, fmt.Errorf("cannot attach directory: %s", path)
	}
	if info.Size() > MaxUploadFileBytes {
		return "", nil, fmt.Errorf("attachment too large (%d bytes > %d limit): %s", info.Size(), MaxUploadFileBytes, filepath.Base(path))
	}
	return resolved, info, nil
}

func DetectAttachmentMIME(path string, data []byte) (string, bool) {
	if len(data) > 0 {
		if _, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
			switch strings.ToLower(format) {
			case "png":
				return "image/png", true
			case "jpeg", "jpg":
				return "image/jpeg", true
			case "gif":
				return "image/gif", true
			case "webp":
				return "image/webp", true
			}
		}
	}
	ext := strings.ToLower(filepath.Ext(path))
	if mt, ok := attachmentExtMIME[ext]; ok {
		return mt, strings.HasPrefix(mt, "image/")
	}
	if len(data) > 0 {
		mt := http.DetectContentType(data)
		if idx := strings.IndexByte(mt, ';'); idx >= 0 {
			mt = strings.TrimSpace(mt[:idx])
		}
		if mt != "" && mt != "application/octet-stream" {
			return mt, strings.HasPrefix(mt, "image/")
		}
	}
	if mt := mime.TypeByExtension(ext); mt != "" {
		if idx := strings.IndexByte(mt, ';'); idx >= 0 {
			mt = strings.TrimSpace(mt[:idx])
		}
		return mt, strings.HasPrefix(mt, "image/")
	}
	return "application/octet-stream", false
}

func ShouldAutoUploadMention(path, baseDir string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	if !autoUploadExts[ext] {
		return false
	}
	_, _, err := ValidateAttachmentPath(path, baseDir)
	return err == nil
}

func WorkspaceUploadPath(filename string) string {
	base := filepath.Base(filename)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = "file"
	}
	stem = sanitizeBaseRE.ReplaceAllString(stem, "_")
	ext = sanitizeExtRE.ReplaceAllString(ext, "_")
	var rnd [2]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("workspace/user/files/%s_%s%s", stem, hex.EncodeToString(rnd[:]), ext)
}

func UploadFileChunks(filename string, data []byte, writeChunk func(params map[string]any) error) (string, error) {
	wsPath := WorkspaceUploadPath(filename)
	remotePath := "/" + wsPath
	if len(data) == 0 {
		err := writeChunk(map[string]any{
			"path":          remotePath,
			"data_base64":   "",
			"overwrite":     true,
			"append":        false,
			"create_parent": true,
		})
		if err != nil {
			return "", err
		}
		return wsPath, nil
	}
	for offset, idx := 0, 0; offset < len(data); offset, idx = offset+FSWriteChunkBytes, idx+1 {
		end := min(offset+FSWriteChunkBytes, len(data))
		err := writeChunk(map[string]any{
			"path":          remotePath,
			"data_base64":   base64.StdEncoding.EncodeToString(data[offset:end]),
			"overwrite":     idx == 0,
			"append":        idx > 0,
			"create_parent": idx == 0,
		})
		if err != nil {
			return "", err
		}
	}
	return wsPath, nil
}

func UploadFileToWorkspace(g *protocol.Gateway, filename string, data []byte) (string, error) {
	return UploadFileChunks(filename, data, func(params map[string]any) error {
		_, err := g.CallJSON("fs.write", params, 60*time.Second)
		return err
	})
}

func PrepareChatItems(text string, attachPaths []string, baseDir string, uploadFn func(filename string, data []byte) (string, error)) ([]map[string]any, error) {
	items := make([]map[string]any, 0, len(attachPaths)+1)
	if strings.TrimSpace(text) != "" {
		items = append(items, map[string]any{"type": "text", "text": text})
	}
	seen := map[string]bool{}
	inlineUsed := 0
	for _, rawPath := range attachPaths {
		resolved, _, err := ValidateAttachmentPath(rawPath, baseDir)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(resolved)
		if seen[key] {
			continue
		}
		seen[key] = true

		data, err := os.ReadFile(resolved)
		if err != nil {
			return nil, err
		}
		filename := filepath.Base(resolved)
		mimeType, isImage := DetectAttachmentMIME(resolved, data)

		switch {
		case isImage && len(data) <= MaxInlineImageBytes && inlineUsed+len(data) <= MaxTotalInlineBytes:
			inlineUsed += len(data)
			items = append(items, map[string]any{
				"type":        "image",
				"mime_type":   mimeType,
				"data_base64": base64.StdEncoding.EncodeToString(data),
				"filename":    filename,
			})
		case !isImage && len(data) <= MaxInlineFileBytes && inlineUsed+len(data) <= MaxTotalInlineBytes:
			inlineUsed += len(data)
			items = append(items, map[string]any{
				"type":        "file",
				"mime_type":   mimeType,
				"data_base64": base64.StdEncoding.EncodeToString(data),
				"filename":    filename,
			})
		default:
			if uploadFn == nil {
				return nil, fmt.Errorf("attachment %s exceeds inline limit and no upload function provided", filename)
			}
			wsPath, err := uploadFn(filename, data)
			if err != nil {
				return nil, fmt.Errorf("upload %s failed: %w", filename, err)
			}
			items = append(items, map[string]any{
				"type":      "file_ref",
				"mime_type": mimeType,
				"path":      wsPath,
				"filename":  filename,
			})
		}
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("message and attachments are empty")
	}
	return items, nil
}

func ExtractMentionPaths(text string) []string {
	var paths []string
	rest := text
	for {
		i := strings.Index(rest, "@\"")
		if i < 0 {
			break
		}
		rest = rest[i+2:]
		j := strings.Index(rest, "\"")
		if j < 0 {
			break
		}
		if p := rest[:j]; p != "" {
			paths = append(paths, p)
		}
		rest = rest[j+1:]
	}
	for _, field := range strings.Fields(text) {
		if strings.HasPrefix(field, "@") && len(field) > 1 && !strings.HasPrefix(field, "@\"") {
			p := strings.Trim(field[1:], "，。、；：")
			if p != "" {
				paths = append(paths, p)
			}
		}
	}
	return paths
}

func CollectAutoUploadMentions(text, baseDir string) (uploadPaths []string, skippedSensitive []string) {
	seen := map[string]bool{}
	for _, raw := range ExtractMentionPaths(text) {
		ext := strings.ToLower(filepath.Ext(raw))
		if !autoUploadExts[ext] && !config.IsSensitivePath(raw) {
			continue
		}
		resolved := ResolveAttachmentPath(raw, baseDir)
		if resolved == "" {
			continue
		}
		if config.IsSensitivePath(raw) || config.IsSensitivePath(resolved) || config.IsSensitivePath(filepath.Base(resolved)) {
			skippedSensitive = append(skippedSensitive, raw)
			continue
		}
		if !autoUploadExts[ext] {
			continue
		}
		if _, _, err := ValidateAttachmentPath(raw, baseDir); err != nil {
			continue
		}
		key := strings.ToLower(resolved)
		if seen[key] {
			continue
		}
		seen[key] = true
		uploadPaths = append(uploadPaths, resolved)
	}
	return uploadPaths, skippedSensitive
}

// --- History attachments & presentation images (pure domain parsing) ---

// HistoryAttachment represents one user-uploaded attachment in synced history.
type HistoryAttachment struct {
	Filename      string
	Kind          string
	Mime          string
	Caption       string
	Transcription string
	Bytes         int64
	Width         int
	Height        int
}

func ParseHistoryAttachments(e map[string]any) []HistoryAttachment {
	md, _ := protocol.EventPayload(e)["metadata"].(map[string]any)
	raw, _ := md["attachments"].([]any)
	var out []HistoryAttachment
	for _, item := range raw {
		a, ok := item.(map[string]any)
		if !ok {
			continue
		}
		att := HistoryAttachment{
			Filename:      protocol.StrField(a, "filename"),
			Kind:          protocol.StrField(a, "kind"),
			Mime:          protocol.StrField(a, "mime_type"),
			Caption:       protocol.StrField(a, "caption"),
			Transcription: protocol.StrField(a, "transcription"),
		}
		if n, ok := a["bytes_len"].(float64); ok {
			att.Bytes = int64(n)
		}
		if n, ok := a["width"].(float64); ok {
			att.Width = int(n)
		}
		if n, ok := a["height"].(float64); ok {
			att.Height = int(n)
		}
		out = append(out, att)
	}
	return out
}

// AttachmentLines renders one summary line per attachment, plus an
// indented caption / transcription line when present. Everything
// passes the central sanitizer; the transcription is truncated so
// a long voice note cannot flood the transcript.
func AttachmentLines(atts []HistoryAttachment) []string {
	var lines []string
	for _, a := range atts {
		name := SanitizeDisplayText(a.Filename)
		if name == "" {
			name = SanitizeDisplayText(a.Kind)
		}
		if name == "" {
			name = i18n.T("附件")
		}
		var meta []string
		if a.Mime != "" {
			meta = append(meta, SanitizeDisplayText(a.Mime))
		}
		if a.Bytes > 0 {
			meta = append(meta, HumanBytes(a.Bytes))
		}
		if a.Width > 0 && a.Height > 0 {
			meta = append(meta, fmt.Sprintf("%dx%d", a.Width, a.Height))
		}
		line := i18n.T("[附件] ") + name
		if len(meta) > 0 {
			line += " (" + strings.Join(meta, ", ") + ")"
		}
		lines = append(lines, line)
		if c := strings.Join(strings.Fields(SanitizeDisplayText(a.Caption)), " "); c != "" {
			lines = append(lines, "  "+c)
		}
		if t := strings.Join(strings.Fields(SanitizeDisplayText(a.Transcription)), " "); t != "" {
			if r := []rune(t); len(r) > 200 {
				t = string(r[:200]) + "…"
			}
			lines = append(lines, i18n.T("  逐字稿：")+t)
		}
	}
	return lines
}

// PresentationImage is one image from a delta.presentation event.
type PresentationImage struct {
	Label         string
	MIME          string
	SandboxPath   string // sandbox://workspace/… as emitted
	URLPath       string // /media/raw/… path replayed via the gateway
	ByteLen       int64
	Missing       bool
	PublicationID string
}

// ParsePresentationImages extracts images from a history event.
// Non-presentation events and non-image kinds return nil.
func ParsePresentationImages(e map[string]any) []PresentationImage {
	if e["event_name"] != "delta.presentation" {
		return nil
	}
	p := protocol.EventPayload(e)
	if protocol.StrField(p, "kind") != "image" {
		return nil
	}
	data, _ := p["data"].(map[string]any)
	rawImages, _ := data["images"].([]any)
	var out []PresentationImage
	for _, raw := range rawImages {
		img, _ := raw.(map[string]any)
		if img == nil {
			continue
		}
		pi := PresentationImage{
			Label:         protocol.StrField(img, "label"),
			MIME:          protocol.StrField(img, "mime"),
			SandboxPath:   protocol.StrField(img, "path"),
			PublicationID: protocol.StrField(img, "publication_id"),
		}
		if n, ok := img["byte_len"].(float64); ok {
			pi.ByteLen = int64(n)
		}
		pi.Missing, _ = img["missing"].(bool)
		if variants, ok := img["variants"].(map[string]any); ok {
			if orig := protocol.StrField(variants, "original"); orig != "" {
				if u, err := url.Parse(orig); err == nil {
					pi.URLPath = u.Path
				}
			}
		}
		out = append(out, pi)
	}
	return out
}

// ImageCaptionLines returns plain text caption lines for presentation images.
func ImageCaptionLines(images []PresentationImage) []string {
	var lines []string
	for _, img := range images {
		label := img.Label
		if label == "" {
			label = i18n.T("圖片")
		}
		suffix := ""
		if img.Missing {
			suffix = i18n.T("（檔案不存在）")
		}
		lines = append(lines, i18n.T("[圖片] ")+SanitizeDisplayText(label)+suffix)
	}
	return lines
}
