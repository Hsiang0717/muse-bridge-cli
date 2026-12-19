package main

// Image and binary file attachment support matching live muse.ai wire shapes:
//   - Inline image:    {"type":"image","mime_type":"image/...","data_base64":"...","filename":"..."}
//   - Inline file:     {"type":"file","mime_type":"...","data_base64":"...","filename":"..."}
//   - Uploaded ref:    {"type":"file_ref","mime_type":"...","path":"workspace/user/files/...","filename":"..."}
//     after chunked POST /fs/write (leading "/" on fs.write path, no leading "/" on file_ref.path).
// Sensitive paths (mcp_security.go) are strictly blocked from upload.

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	maxInlineImageBytes = 10 << 20 // 10 MiB inline image limit
	maxInlineFileBytes  = 4 << 20  // 4 MiB inline file limit; larger uses fs.write + file_ref
	maxTotalInlineBytes = 12 << 20 // 12 MiB total inline budget per turn
	maxUploadFileBytes  = 20 << 20 // 20 MiB per-file hard cap
	fsWriteChunkBytes   = 256 << 10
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

func resolveAttachmentPath(path, baseDir string) string {
	p := strings.TrimSpace(path)
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) && baseDir != "" {
		p = filepath.Join(baseDir, p)
	}
	return filepath.Clean(p)
}

func validateAttachmentPath(path, baseDir string) (string, os.FileInfo, error) {
	p := resolveAttachmentPath(path, baseDir)
	if p == "" {
		return "", nil, fmt.Errorf("empty attachment path")
	}
	resolved := p
	if r, err := filepath.EvalSymlinks(p); err == nil {
		resolved = r
	}
	if isSensitivePath(path) || isSensitivePath(p) || isSensitivePath(resolved) || isSensitivePath(filepath.Base(resolved)) {
		return "", nil, fmt.Errorf("access denied: %s is a sensitive path", path)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", nil, err
	}
	if info.IsDir() {
		return "", nil, fmt.Errorf("cannot attach directory: %s", path)
	}
	if info.Size() > maxUploadFileBytes {
		return "", nil, fmt.Errorf("attachment too large (%d bytes > %d limit): %s", info.Size(), maxUploadFileBytes, filepath.Base(path))
	}
	return resolved, info, nil
}

func detectAttachmentMIME(path string, data []byte) (string, bool) {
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

func shouldAutoUploadMention(path, baseDir string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	if !autoUploadExts[ext] {
		return false
	}
	_, _, err := validateAttachmentPath(path, baseDir)
	return err == nil
}

func workspaceUploadPath(filename string) string {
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

func uploadFileChunks(filename string, data []byte, writeChunk func(params map[string]any) error) (string, error) {
	wsPath := workspaceUploadPath(filename)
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
	for offset, idx := 0, 0; offset < len(data); offset, idx = offset+fsWriteChunkBytes, idx+1 {
		end := min(offset+fsWriteChunkBytes, len(data))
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

func (g *gateway) uploadFileToWorkspace(filename string, data []byte) (string, error) {
	return uploadFileChunks(filename, data, func(params map[string]any) error {
		_, err := g.callJSON("fs.write", params, 60*time.Second)
		return err
	})
}

func prepareChatItems(text string, attachPaths []string, baseDir string, uploadFn func(filename string, data []byte) (string, error)) ([]map[string]any, error) {
	items := make([]map[string]any, 0, len(attachPaths)+1)
	if strings.TrimSpace(text) != "" {
		items = append(items, map[string]any{"type": "text", "text": text})
	}
	seen := map[string]bool{}
	inlineUsed := 0
	for _, rawPath := range attachPaths {
		resolved, _, err := validateAttachmentPath(rawPath, baseDir)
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
		mimeType, isImage := detectAttachmentMIME(resolved, data)

		switch {
		case isImage && len(data) <= maxInlineImageBytes && inlineUsed+len(data) <= maxTotalInlineBytes:
			inlineUsed += len(data)
			items = append(items, map[string]any{
				"type":        "image",
				"mime_type":   mimeType,
				"data_base64": base64.StdEncoding.EncodeToString(data),
				"filename":    filename,
			})
		case !isImage && len(data) <= maxInlineFileBytes && inlineUsed+len(data) <= maxTotalInlineBytes:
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

func extractMentionPaths(text string) []string {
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

func collectAutoUploadMentions(text, baseDir string) (uploadPaths []string, skippedSensitive []string) {
	seen := map[string]bool{}
	for _, raw := range extractMentionPaths(text) {
		ext := strings.ToLower(filepath.Ext(raw))
		if !autoUploadExts[ext] && !isSensitivePath(raw) {
			continue
		}
		resolved := resolveAttachmentPath(raw, baseDir)
		if resolved == "" {
			continue
		}
		if isSensitivePath(raw) || isSensitivePath(resolved) || isSensitivePath(filepath.Base(resolved)) {
			skippedSensitive = append(skippedSensitive, raw)
			continue
		}
		if !autoUploadExts[ext] {
			continue
		}
		if _, _, err := validateAttachmentPath(raw, baseDir); err != nil {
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
