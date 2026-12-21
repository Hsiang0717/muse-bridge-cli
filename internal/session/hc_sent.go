package session

// hc origin labelling without polluting the message body.
//
// Messages used to carry "[project: <path>]\n[via hc]\n" prefixes.
// The project path is redundant (the session is already bound to the
// project and the file MCP root follows it) and the marker showed up
// in every surface that renders the conversation. Now terminal mode
// sends plain text and records a content fingerprint in a small
// local file next to the exe; the TUI (same machine) checks synced
// user messages against it to label "You（hc）". A fingerprint miss
// only loses the label, never mislabels web/phone messages the way
// "not typed here = hc" would. Legacy [via hc] prefixes in old
// history are still recognised by StripMessageMarkers.

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"muse/internal/config"
)

// NormalizeForDedupe reduces text to its letter/digit/CJK core so
// markdown markers, punctuation, whitespace, and any legacy
// [project: ...] / [via hc] prefixes do not defeat echo matching.
func NormalizeForDedupe(text string) string {
	// Same cleaned text the user sees, so a raw history echo
	// (widget token, markers) matches the rendered summary.
	text = SanitizeDisplayText(text)
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func ContentFingerprint(role, text string) string {
	sum := sha256.Sum256([]byte(role + "\x00" + NormalizeForDedupe(text)))
	return hex.EncodeToString(sum[:8])
}

type hcSentRecord struct {
	FP   string `json:"fp"`
	TS   int64  `json:"ts"` // unix seconds
	From string `json:"from,omitempty"`
}

const (
	hcSentMaxRecords = 500
	hcSentMaxAge     = 7 * 24 * time.Hour
)

// hcSentPathOverride lets tests point the record file elsewhere.
var hcSentPathOverride string

// SetHCSentPathOverride overrides the hc-sent JSONL path for tests and returns the previous value.
func SetHCSentPathOverride(path string) (prev string) {
	hcSentMu.Lock()
	defer hcSentMu.Unlock()
	prev = hcSentPathOverride
	hcSentPathOverride = path
	return prev
}

func hcSentPath() string {
	if hcSentPathOverride != "" {
		return hcSentPathOverride
	}
	return filepath.Join(config.EnsureMuseHomeDir(), "muse-hc-sent.jsonl")
}

var hcSentMu sync.Mutex

// RecordHCSent notes that text is about to be sent via the hc
// terminal, so the TUI can label it when it syncs back. Best
// effort: a write failure only loses the label.
func RecordHCSent(text string) {
	fp := ContentFingerprint("user", text)
	from := ExtractHCFrom(text)
	now := time.Now()
	hcSentMu.Lock()
	defer hcSentMu.Unlock()
	records := readHCSentLocked()
	kept := records[:0]
	for _, r := range records {
		if now.Sub(time.Unix(r.TS, 0)) <= hcSentMaxAge {
			kept = append(kept, r)
		}
	}
	kept = append(kept, hcSentRecord{FP: fp, TS: now.Unix(), From: from})
	if len(kept) > hcSentMaxRecords {
		kept = kept[len(kept)-hcSentMaxRecords:]
	}
	f, err := os.OpenFile(hcSentPath(), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	for _, r := range kept {
		if b, err := json.Marshal(r); err == nil {
			w.Write(b)
			w.WriteByte('\n')
		}
	}
	w.Flush()
}

func readHCSentLocked() []hcSentRecord {
	f, err := os.Open(hcSentPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []hcSentRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		var r hcSentRecord
		if json.Unmarshal(sc.Bytes(), &r) == nil && r.FP != "" {
			out = append(out, r)
		}
	}
	return out
}

// HCSentSender reports whether a synced user message matches one
// the hc terminal sent from this machine, along with any recorded
// sender identity from <hc from="...">.
func HCSentSender(text string) (string, bool) {
	fp := ContentFingerprint("user", text)
	hcSentMu.Lock()
	defer hcSentMu.Unlock()
	now := time.Now()
	records := readHCSentLocked()
	for i := len(records) - 1; i >= 0; i-- {
		r := records[i]
		if r.FP == fp && now.Sub(time.Unix(r.TS, 0)) <= hcSentMaxAge {
			return r.From, true
		}
	}
	return "", false
}

// WasSentViaHC reports whether a synced user message matches one
// the hc terminal sent from this machine.
func WasSentViaHC(text string) bool {
	_, ok := HCSentSender(text)
	return ok
}
