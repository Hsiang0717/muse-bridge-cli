package main

// Assistant image presentations in the TUI. Verified live 2026-12-20
// (probe-history): an own-line sandbox:// image in an assistant reply
// arrives in chat.history as its own event, event_name=
// "delta.presentation", payload.kind="image", with
// payload.data.images[] = {byte_len, label, mime, missing, path
// (sandbox://…), publication_id, variants.original (https URL on the
// VM host, /media/raw/<workspace path>)}. The VM host does not resolve
// publicly; bytes are fetched through the gateway tunnel instead
// (fetchMediaRaw in api_endpoints.go). Rendering is truecolor
// half-blocks (▀, fg=top pixel, bg=bottom pixel): pure text cells, so
// scrolling, dedupe and selection keep working in any terminal,
// including Herdr panes without Sixel/Kitty graphics.

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"net/url"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/webp"
)

const (
	imageMaxCols     = 44
	imageMaxRows     = 22
	imageMaxBytes    = 20 << 20 // refuse absurd payloads before decode
	imageMaxPixels   = 40_000_000
	imageFailBackoff = 5 * time.Minute
)

// presentationImage is one image from a delta.presentation event.
type presentationImage struct {
	Label         string
	MIME          string
	SandboxPath   string // sandbox://workspace/… as emitted
	URLPath       string // /media/raw/… path replayed via the gateway
	ByteLen       int64
	Missing       bool
	PublicationID string
}

// parsePresentationImages extracts images from a history event.
// Non-presentation events and non-image kinds return nil.
func parsePresentationImages(e map[string]any) []presentationImage {
	if e["event_name"] != "delta.presentation" {
		return nil
	}
	p := eventPayload(e)
	if strField(p, "kind") != "image" {
		return nil
	}
	data, _ := p["data"].(map[string]any)
	rawImages, _ := data["images"].([]any)
	var out []presentationImage
	for _, raw := range rawImages {
		img, _ := raw.(map[string]any)
		if img == nil {
			continue
		}
		pi := presentationImage{
			Label:         strField(img, "label"),
			MIME:          strField(img, "mime"),
			SandboxPath:   strField(img, "path"),
			PublicationID: strField(img, "publication_id"),
		}
		if n, ok := img["byte_len"].(float64); ok {
			pi.ByteLen = int64(n)
		}
		pi.Missing, _ = img["missing"].(bool)
		if variants, ok := img["variants"].(map[string]any); ok {
			if orig := strField(variants, "original"); orig != "" {
				if u, err := url.Parse(orig); err == nil {
					pi.URLPath = u.Path
				}
			}
		}
		out = append(out, pi)
	}
	return out
}

// imageCaptionLines is the text stand-in when no rendered lines are
// prepared (fetch failed, file missing, or a manually built message).
func imageCaptionLines(images []presentationImage) []string {
	var lines []string
	for _, img := range images {
		label := img.Label
		if label == "" {
			label = tr("圖片")
		}
		suffix := ""
		if img.Missing {
			suffix = tr("（檔案不存在）")
		}
		lines = append(lines, statusStyle.Render(tr("[圖片] ")+sanitizeDisplayText(label)+suffix))
	}
	return lines
}

var imageLineCache = struct {
	sync.Mutex
	ok   map[string][]string
	fail map[string]time.Time
}{ok: map[string][]string{}, fail: map[string]time.Time{}}

// prepareImageLines fetches and renders presentation images for a
// batch of synced messages, filling ImageLines. Runs on the sync
// goroutine (HistoryMessages), never on the Bubble Tea update loop.
// Results are cached by media path so idle syncs do not refetch;
// failures back off instead of retrying every sync.
func (s *gatewaySender) prepareImageLines(msgs []syncMessage) {
	for i := range msgs {
		if len(msgs[i].Images) == 0 || len(msgs[i].ImageLines) > 0 {
			continue
		}
		var lines []string
		for _, img := range msgs[i].Images {
			lines = append(lines, s.imageLines(img)...)
		}
		msgs[i].ImageLines = lines
	}
}

func (s *gatewaySender) imageLines(img presentationImage) []string {
	caption := imageCaptionLines([]presentationImage{img})
	if img.Missing || img.URLPath == "" || img.ByteLen > imageMaxBytes {
		if img.ByteLen > imageMaxBytes && !img.Missing {
			caption[0] = statusStyle.Render(tr("[圖片] ") + sanitizeDisplayText(img.Label) + tr("（檔案過大，未載入）"))
		}
		return caption
	}
	imageLineCache.Lock()
	if lines, hit := imageLineCache.ok[img.URLPath]; hit {
		imageLineCache.Unlock()
		return lines
	}
	if at, failed := imageLineCache.fail[img.URLPath]; failed && time.Since(at) < imageFailBackoff {
		imageLineCache.Unlock()
		return append(caption, statusStyle.Render(tr("（圖片載入失敗）")))
	}
	imageLineCache.Unlock()

	body, err := s.fetchMedia(img.URLPath)
	if err == nil {
		var decoded image.Image
		decoded, err = decodeImageBytes(body)
		if err == nil {
			lines := append(caption, renderHalfBlocks(decoded, imageMaxCols, imageMaxRows)...)
			imageLineCache.Lock()
			imageLineCache.ok[img.URLPath] = lines
			delete(imageLineCache.fail, img.URLPath)
			imageLineCache.Unlock()
			return lines
		}
	}
	imageLineCache.Lock()
	imageLineCache.fail[img.URLPath] = time.Now()
	imageLineCache.Unlock()
	return append(caption, statusStyle.Render(tr("（圖片載入失敗）")))
}

// fetchMedia downloads one media path through the gateway tunnel
// (test hook aware).
func (s *gatewaySender) fetchMedia(path string) ([]byte, error) {
	if s.mediaFn != nil {
		return s.mediaFn(path)
	}
	gw, _, err := s.get()
	if err != nil {
		return nil, err
	}
	return gw.fetchMediaRaw(path)
}

// decodeImageBytes decodes png/jpeg/gif/webp with a pixel cap checked
// from the header before allocating the full bitmap.
func decodeImageBytes(body []byte) (image.Image, error) {
	if len(body) > imageMaxBytes {
		return nil, fmt.Errorf("image too large: %d bytes", len(body))
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > imageMaxPixels {
		return nil, fmt.Errorf("image dimensions out of range: %dx%d", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(body))
	return img, err
}

// renderHalfBlocks renders img as truecolor half-block lines fitting
// maxCols x maxRows cells. Terminal cells are about twice as tall as
// wide, so each cell carries two vertical pixels (▀ fg=top, bg=bottom;
// ▄/space for transparent halves). Downscaling is area-averaged.
func renderHalfBlocks(img image.Image, maxCols, maxRows int) []string {
	b := img.Bounds()
	imgW, imgH := b.Dx(), b.Dy()
	if imgW <= 0 || imgH <= 0 || maxCols <= 0 || maxRows <= 0 {
		return nil
	}
	cols := min(maxCols, imgW)
	rows := max(1, int(float64(cols)*float64(imgH)/float64(imgW)/2+0.5))
	if rows > maxRows {
		rows = maxRows
		cols = max(1, int(float64(rows)*2*float64(imgW)/float64(imgH)+0.5))
		cols = min(cols, maxCols)
	}
	pxRows := rows * 2
	lines := make([]string, 0, rows)
	for r := 0; r < rows; r++ {
		var sb strings.Builder
		for c := 0; c < cols; c++ {
			top := sampleArea(img, c, r*2, cols, pxRows)
			bottom := sampleArea(img, c, r*2+1, cols, pxRows)
			sb.WriteString(halfBlockCell(top, bottom))
		}
		sb.WriteString("\x1b[0m")
		lines = append(lines, sb.String())
	}
	return lines
}

// sampleArea averages the source rectangle mapping to target pixel
// (tx,ty) of a tw x th grid, alpha-weighted, as non-premultiplied RGBA.
func sampleArea(img image.Image, tx, ty, tw, th int) color.NRGBA {
	b := img.Bounds()
	x0 := b.Min.X + tx*b.Dx()/tw
	x1 := b.Min.X + (tx+1)*b.Dx()/tw
	y0 := b.Min.Y + ty*b.Dy()/th
	y1 := b.Min.Y + (ty+1)*b.Dy()/th
	if x1 <= x0 {
		x1 = x0 + 1
	}
	if y1 <= y0 {
		y1 = y0 + 1
	}
	var sr, sg, sb, sa, n float64
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			a := float64(c.A) / 255
			sr += float64(c.R) * a
			sg += float64(c.G) * a
			sb += float64(c.B) * a
			sa += float64(c.A)
			n++
		}
	}
	if n == 0 || sa == 0 {
		return color.NRGBA{}
	}
	avgA := sa / n
	un := func(v float64) uint8 {
		// Undo alpha weighting: mean premultiplied / mean alpha.
		return uint8(min(255, max(0, v/n/(avgA/255)+0.5)))
	}
	return color.NRGBA{R: un(sr), G: un(sg), B: un(sb), A: uint8(avgA + 0.5)}
}

func halfBlockCell(top, bottom color.NRGBA) string {
	topOn := top.A >= 128
	bottomOn := bottom.A >= 128
	switch {
	case topOn && bottomOn:
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm\x1b[48;2;%d;%d;%dm▀", top.R, top.G, top.B, bottom.R, bottom.G, bottom.B)
	case topOn:
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm\x1b[49m▀", top.R, top.G, top.B)
	case bottomOn:
		return fmt.Sprintf("\x1b[38;2;%d;%d;%dm\x1b[49m▄", bottom.R, bottom.G, bottom.B)
	default:
		return "\x1b[39m\x1b[49m "
	}
}
