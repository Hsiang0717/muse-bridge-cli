package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// HashlineEdit represents a single content-hash anchored edit operation.
type HashlineEdit struct {
	Op    string   `json:"op"`
	Start string   `json:"start"`
	End   string   `json:"end,omitempty"`
	Lines []string `json:"lines,omitempty"`
}

type resolvedHashlineEdit struct {
	origIndex int
	op        string
	startLine int // 1-based
	endLine   int // 1-based, inclusive
	lines     []string
}

// HashlineSnapshot returns the first 4 UPPERCASE hex characters of the SHA-256
// digest of raw data.
func HashlineSnapshot(data []byte) string {
	sum := sha256.Sum256(data)
	return strings.ToUpper(hex.EncodeToString(sum[:2]))
}

// HashlineLineHash strips a single trailing '\r' if present and returns the
// first 2 lowercase hex characters of the SHA-256 digest of that line.
func HashlineLineHash(line string) string {
	line = strings.TrimSuffix(line, "\r")
	sum := sha256.Sum256([]byte(line))
	return hex.EncodeToString(sum[:1])
}

// FormatHashline formats a byte slice as content-hash anchored lines with a
// snapshot header "[<path>#<snapshot>]". offset is 1-based (<=1 treated as 1);
// limit <= 0 means read until end of file.
func FormatHashline(path string, data []byte, offset, limit int) (snapshot string, formatted string, totalLines int) {
	snapshot = HashlineSnapshot(data)
	header := fmt.Sprintf("[%s#%s]", path, snapshot)
	if len(data) == 0 {
		return snapshot, header, 0
	}

	lines, _, _ := splitHashlineLines(data)
	totalLines = len(lines)

	if offset <= 1 {
		offset = 1
	}
	if offset > totalLines {
		return snapshot, header, totalLines
	}

	startIdx := offset - 1
	endIdx := totalLines
	if limit > 0 && limit < endIdx-startIdx {
		endIdx = startIdx + limit
	}

	var b strings.Builder
	b.WriteString(header)
	for i := startIdx; i < endIdx; i++ {
		b.WriteByte('\n')
		fmt.Fprintf(&b, "%d:%s|%s", i+1, HashlineLineHash(lines[i]), lines[i])
	}
	return snapshot, b.String(), totalLines
}

// ApplyHashlineEdits validates and atomically applies content-hash anchored
// edits against src. All edits are verified against the original content before
// any edit is applied.
func ApplyHashlineEdits(src []byte, wantSnapshot string, edits []HashlineEdit) (out []byte, newSnapshot string, applied int, err error) {
	actualSnapshot := HashlineSnapshot(src)
	if trimmed := strings.TrimSpace(wantSnapshot); trimmed != "" {
		want := strings.ToUpper(strings.TrimPrefix(trimmed, "#"))
		if want != actualSnapshot {
			return nil, "", 0, fmt.Errorf("snapshot mismatch: expected %s, actual %s", want, actualSnapshot)
		}
	}

	if len(edits) == 0 {
		return nil, "", 0, errors.New("edits must not be empty")
	}

	if len(src) == 0 {
		return applyHashlineEditsEmpty(edits)
	}

	lines, hasTrailingLF, lineEnding := splitHashlineLines(src)
	resolved := make([]resolvedHashlineEdit, 0, len(edits))

	for i, e := range edits {
		op := strings.TrimSpace(e.Op)
		switch op {
		case "replace", "insert_before", "insert_after", "delete":
		default:
			return nil, "", 0, fmt.Errorf("edit %d: invalid op %q (expected replace, insert_before, insert_after, or delete)", i, e.Op)
		}

		startLine, startHash, perr := parseHashlineAnchor(e.Start)
		if perr != nil {
			return nil, "", 0, fmt.Errorf("edit %d: %w", i, perr)
		}
		if startLine > len(lines) {
			return nil, "", 0, fmt.Errorf("edit %d: anchor line %d out of range (1..%d)", i, startLine, len(lines))
		}
		if actualHash := HashlineLineHash(lines[startLine-1]); startHash != actualHash {
			return nil, "", 0, fmt.Errorf("anchor mismatch at line %d: expected %d:%s, actual %d:%s", startLine, startLine, startHash, startLine, actualHash)
		}

		endLine := startLine
		if endRaw := strings.TrimSpace(e.End); endRaw != "" {
			if op != "replace" && op != "delete" {
				return nil, "", 0, fmt.Errorf("edit %d: end anchor is only valid for replace and delete operations", i)
			}
			var endHash string
			endLine, endHash, perr = parseHashlineAnchor(endRaw)
			if perr != nil {
				return nil, "", 0, fmt.Errorf("edit %d: %w", i, perr)
			}
			if endLine > len(lines) {
				return nil, "", 0, fmt.Errorf("edit %d: end anchor line %d out of range (1..%d)", i, endLine, len(lines))
			}
			if endLine < startLine {
				return nil, "", 0, fmt.Errorf("edit %d: end line %d must be >= start line %d", i, endLine, startLine)
			}
			if actualHash := HashlineLineHash(lines[endLine-1]); endHash != actualHash {
				return nil, "", 0, fmt.Errorf("anchor mismatch at line %d: expected %d:%s, actual %d:%s", endLine, endLine, endHash, endLine, actualHash)
			}
		}

		resolved = append(resolved, resolvedHashlineEdit{
			origIndex: i,
			op:        op,
			startLine: startLine,
			endLine:   endLine,
			lines:     e.Lines,
		})
	}

	if err := detectHashlineOverlaps(resolved); err != nil {
		return nil, "", 0, err
	}

	slices.SortFunc(resolved, compareHashlineEditsDesc)

	outLines := slices.Clone(lines)
	for _, re := range resolved {
		switch re.op {
		case "replace":
			outLines = slices.Replace(outLines, re.startLine-1, re.endLine, re.lines...)
		case "delete":
			outLines = slices.Replace(outLines, re.startLine-1, re.endLine)
		case "insert_before":
			outLines = slices.Insert(outLines, re.startLine-1, re.lines...)
		case "insert_after":
			outLines = slices.Insert(outLines, re.startLine, re.lines...)
		}
	}

	if len(outLines) == 0 {
		out = []byte{}
	} else {
		joined := strings.Join(outLines, lineEnding)
		if hasTrailingLF {
			joined += lineEnding
		}
		out = []byte(joined)
	}
	return out, HashlineSnapshot(out), len(edits), nil
}

func applyHashlineEditsEmpty(edits []HashlineEdit) (out []byte, newSnapshot string, applied int, err error) {
	if len(edits) > 1 {
		return nil, "", 0, errors.New("overlapping edits on empty file: only a single edit is allowed")
	}

	e := edits[0]
	op := strings.TrimSpace(e.Op)
	switch op {
	case "replace", "insert_before", "insert_after":
	case "delete":
		return nil, "", 0, errors.New("edit 0: cannot delete from empty file")
	default:
		return nil, "", 0, fmt.Errorf("edit 0: invalid op %q (expected replace, insert_before, insert_after, or delete)", e.Op)
	}

	start := strings.TrimSpace(e.Start)
	if start != "" && start != "0:00" {
		line, _, perr := parseHashlineAnchor(start)
		if perr != nil {
			return nil, "", 0, fmt.Errorf("edit 0: %w", perr)
		}
		return nil, "", 0, fmt.Errorf("edit 0: anchor line %d out of range (file is empty)", line)
	}

	end := strings.TrimSpace(e.End)
	if end != "" && end != "0:00" {
		if op != "replace" {
			return nil, "", 0, fmt.Errorf("edit 0: end anchor is only valid for replace and delete operations")
		}
		line, _, perr := parseHashlineAnchor(end)
		if perr != nil {
			return nil, "", 0, fmt.Errorf("edit 0: %w", perr)
		}
		return nil, "", 0, fmt.Errorf("edit 0: end anchor line %d out of range (file is empty)", line)
	}

	if len(e.Lines) == 0 {
		out = []byte{}
	} else {
		out = []byte(strings.Join(e.Lines, "\n") + "\n")
	}
	return out, HashlineSnapshot(out), 1, nil
}

func splitHashlineLines(data []byte) (lines []string, hasTrailingLF bool, lineEnding string) {
	lineEnding = "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		lineEnding = "\r\n"
	}
	if len(data) == 0 {
		return nil, false, lineEnding
	}

	hasTrailingLF = bytes.HasSuffix(data, []byte("\n"))
	text := string(data)
	if hasTrailingLF {
		text = strings.TrimSuffix(text, "\n")
	}

	lines = strings.Split(text, "\n")
	for i := range lines {
		lines[i] = strings.TrimSuffix(lines[i], "\r")
	}
	return lines, hasTrailingLF, lineEnding
}

func parseHashlineAnchor(raw string) (line int, hash string, err error) {
	s := strings.TrimSpace(raw)
	lineStr, hashStr, ok := strings.Cut(s, ":")
	if !ok {
		return 0, "", fmt.Errorf("invalid anchor %q: expected LINE:HASH", raw)
	}

	line, err = strconv.Atoi(lineStr)
	if err != nil || line <= 0 {
		return 0, "", fmt.Errorf("invalid anchor %q: line number must be a positive integer", raw)
	}

	hash = strings.ToLower(hashStr)
	if len(hash) != 2 || !isHashlineHexDigit(hash[0]) || !isHashlineHexDigit(hash[1]) {
		return 0, "", fmt.Errorf("invalid anchor %q: hash must be 2 hex characters", raw)
	}
	return line, hash, nil
}

func isHashlineHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')
}

func isRangeHashlineOp(op string) bool {
	return op == "replace" || op == "delete"
}

func detectHashlineOverlaps(edits []resolvedHashlineEdit) error {
	for i := 0; i < len(edits); i++ {
		a := edits[i]
		for j := i + 1; j < len(edits); j++ {
			b := edits[j]
			if !isRangeHashlineOp(a.op) && !isRangeHashlineOp(b.op) {
				continue
			}
			if a.startLine <= b.endLine && b.startLine <= a.endLine {
				return fmt.Errorf("overlapping edits: edit %d (%s %d..%d) conflicts with edit %d (%s %d..%d)",
					a.origIndex, a.op, a.startLine, a.endLine,
					b.origIndex, b.op, b.startLine, b.endLine)
			}
		}
	}
	return nil
}

func hashlineSortKey(e resolvedHashlineEdit) (pos int, kindRank int) {
	switch e.op {
	case "insert_after":
		return e.startLine, 0
	case "insert_before":
		return e.startLine - 1, 0
	default: // replace, delete
		return e.startLine - 1, 1
	}
}

func compareHashlineEditsDesc(a, b resolvedHashlineEdit) int {
	aPos, aRank := hashlineSortKey(a)
	bPos, bRank := hashlineSortKey(b)
	if aPos != bPos {
		if aPos > bPos {
			return -1
		}
		return 1
	}
	if aRank != bRank {
		if aRank > bRank {
			return -1
		}
		return 1
	}
	if a.origIndex > b.origIndex {
		return -1
	}
	if a.origIndex < b.origIndex {
		return 1
	}
	return 0
}
