package mcp

import (
	"fmt"
	"strings"
	"testing"
)

func anchorFor(lineNum int, line string) string {
	return fmt.Sprintf("%d:%s", lineNum, HashlineLineHash(line))
}

func TestHashlineSnapshotAndLineHash(t *testing.T) {
	snap := HashlineSnapshot(nil)
	if snap != "E3B0" {
		t.Fatalf("expected empty snapshot E3B0, got %q", snap)
	}
	if len(snap) != 4 || snap != strings.ToUpper(snap) {
		t.Fatalf("expected 4 uppercase hex chars, got %q", snap)
	}

	hLF := HashlineLineHash("hello")
	hCR := HashlineLineHash("hello\r")
	if hLF != hCR {
		t.Fatalf("trailing CR must be stripped: %q != %q", hLF, hCR)
	}
	if len(hLF) != 2 || hLF != strings.ToLower(hLF) {
		t.Fatalf("expected 2 lowercase hex chars, got %q", hLF)
	}
}

func TestFormatHashlineEmptyFile(t *testing.T) {
	snap, formatted, total := FormatHashline("empty.txt", nil, 1, 10)
	if snap != "E3B0" {
		t.Fatalf("expected snapshot E3B0, got %q", snap)
	}
	if total != 0 {
		t.Fatalf("expected totalLines 0, got %d", total)
	}
	want := "[empty.txt#E3B0]"
	if formatted != want {
		t.Fatalf("expected %q, got %q", want, formatted)
	}
}

func TestFormatHashlineTrailingNewlineNoPhantomLine(t *testing.T) {
	data := []byte("a\nb\n")
	snap, formatted, total := FormatHashline("two.txt", data, 1, 0)
	if total != 2 {
		t.Fatalf("expected totalLines 2 (no phantom line), got %d", total)
	}
	want := fmt.Sprintf("[two.txt#%s]\n1:%s|a\n2:%s|b", snap, HashlineLineHash("a"), HashlineLineHash("b"))
	if formatted != want {
		t.Fatalf("unexpected formatted output:\ngot:  %q\nwant: %q", formatted, want)
	}
}

func TestFormatHashlinePagination(t *testing.T) {
	data := []byte("l1\nl2\nl3\nl4\n")
	snap, formatted, total := FormatHashline("p.txt", data, 2, 2)
	if total != 4 {
		t.Fatalf("expected totalLines 4, got %d", total)
	}
	want := fmt.Sprintf("[p.txt#%s]\n2:%s|l2\n3:%s|l3", snap, HashlineLineHash("l2"), HashlineLineHash("l3"))
	if formatted != want {
		t.Fatalf("unexpected paginated output:\ngot:  %q\nwant: %q", formatted, want)
	}

	// Offset <= 0 treated as 1; limit <= 0 reads to end.
	_, allFromZero, _ := FormatHashline("p.txt", data, 0, -1)
	wantAll := fmt.Sprintf("[p.txt#%s]\n1:%s|l1\n2:%s|l2\n3:%s|l3\n4:%s|l4",
		snap, HashlineLineHash("l1"), HashlineLineHash("l2"), HashlineLineHash("l3"), HashlineLineHash("l4"))
	if allFromZero != wantAll {
		t.Fatalf("expected full file when offset=0, limit=-1:\ngot:  %q\nwant: %q", allFromZero, wantAll)
	}

	// Offset past end returns header only.
	_, pastEnd, totalPast := FormatHashline("p.txt", data, 10, 5)
	if totalPast != 4 {
		t.Fatalf("expected totalLines 4, got %d", totalPast)
	}
	wantHeader := fmt.Sprintf("[p.txt#%s]", snap)
	if pastEnd != wantHeader {
		t.Fatalf("expected header only %q, got %q", wantHeader, pastEnd)
	}
}

func TestFormatHashlineStripsCR(t *testing.T) {
	data := []byte("alpha\r\nbeta\r\n")
	snap, formatted, total := FormatHashline("crlf.txt", data, 1, 0)
	if total != 2 {
		t.Fatalf("expected totalLines 2, got %d", total)
	}
	if strings.Contains(formatted, "\r") {
		t.Fatalf("formatted output must not contain CR: %q", formatted)
	}
	want := fmt.Sprintf("[crlf.txt#%s]\n1:%s|alpha\n2:%s|beta", snap, HashlineLineHash("alpha"), HashlineLineHash("beta"))
	if formatted != want {
		t.Fatalf("unexpected output:\ngot:  %q\nwant: %q", formatted, want)
	}
}

func TestApplyHashlineEditsEmptyFile(t *testing.T) {
	cases := []struct {
		name  string
		op    string
		start string
		lines []string
		want  string
	}{
		{"replace empty start", "replace", "", []string{"hello", "world"}, "hello\nworld\n"},
		{"insert_before 0:00", "insert_before", "0:00", []string{"first"}, "first\n"},
		{"insert_after empty start", "insert_after", "", []string{"a", "b"}, "a\nb\n"},
		{"replace with empty lines stays empty", "replace", "0:00", []string{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, newSnap, applied, err := ApplyHashlineEdits(nil, "", []HashlineEdit{
				{Op: tc.op, Start: tc.start, Lines: tc.lines},
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(out) != tc.want {
				t.Fatalf("got %q, want %q", string(out), tc.want)
			}
			if applied != 1 {
				t.Fatalf("expected applied=1, got %d", applied)
			}
			if newSnap != HashlineSnapshot(out) {
				t.Fatalf("snapshot mismatch: got %q, want %q", newSnap, HashlineSnapshot(out))
			}
		})
	}

	// Delete on empty file must fail.
	if _, _, _, err := ApplyHashlineEdits([]byte{}, "", []HashlineEdit{{Op: "delete", Start: "0:00"}}); err == nil {
		t.Fatalf("expected error deleting from empty file")
	}
	// Multiple edits on empty file must fail.
	if _, _, _, err := ApplyHashlineEdits([]byte{}, "", []HashlineEdit{
		{Op: "insert_after", Start: "", Lines: []string{"a"}},
		{Op: "insert_after", Start: "0:00", Lines: []string{"b"}},
	}); err == nil {
		t.Fatalf("expected error for multiple edits on empty file")
	}
}

func TestApplyHashlineEditsOperations(t *testing.T) {
	src := []byte("one\ntwo\nthree\nfour\n")
	snap := HashlineSnapshot(src)

	// Single replace (with lowercase snapshot and leading '#').
	out, newSnap, applied, err := ApplyHashlineEdits(src, "#"+strings.ToLower(snap), []HashlineEdit{
		{Op: "replace", Start: strings.ToUpper(anchorFor(2, "two")), Lines: []string{"TWO"}},
	})
	if err != nil {
		t.Fatalf("single replace failed: %v", err)
	}
	if string(out) != "one\nTWO\nthree\nfour\n" || applied != 1 || newSnap != HashlineSnapshot(out) {
		t.Fatalf("unexpected single replace result: out=%q applied=%d snap=%q", string(out), applied, newSnap)
	}

	// Range replace.
	out, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "replace", Start: anchorFor(2, "two"), End: anchorFor(3, "three"), Lines: []string{"mid"}},
	})
	if err != nil {
		t.Fatalf("range replace failed: %v", err)
	}
	if string(out) != "one\nmid\nfour\n" {
		t.Fatalf("range replace got %q", string(out))
	}

	// Replace with empty slice behaves as delete.
	out, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "replace", Start: anchorFor(2, "two"), Lines: []string{}},
	})
	if err != nil {
		t.Fatalf("replace-as-delete failed: %v", err)
	}
	if string(out) != "one\nthree\nfour\n" {
		t.Fatalf("replace-as-delete got %q", string(out))
	}

	// insert_before.
	out, _, _, err = ApplyHashlineEdits(src, "", []HashlineEdit{
		{Op: "insert_before", Start: anchorFor(1, "one"), Lines: []string{"zero"}},
	})
	if err != nil {
		t.Fatalf("insert_before failed: %v", err)
	}
	if string(out) != "zero\none\ntwo\nthree\nfour\n" {
		t.Fatalf("insert_before got %q", string(out))
	}

	// insert_after.
	out, _, _, err = ApplyHashlineEdits(src, "", []HashlineEdit{
		{Op: "insert_after", Start: anchorFor(4, "four"), Lines: []string{"five"}},
	})
	if err != nil {
		t.Fatalf("insert_after failed: %v", err)
	}
	if string(out) != "one\ntwo\nthree\nfour\nfive\n" {
		t.Fatalf("insert_after got %q", string(out))
	}

	// insert_before / insert_after with empty slice are clean no-ops.
	out, _, applied, err = ApplyHashlineEdits(src, "", []HashlineEdit{
		{Op: "insert_before", Start: anchorFor(2, "two"), Lines: []string{}},
		{Op: "insert_after", Start: anchorFor(3, "three")},
	})
	if err != nil || string(out) != string(src) || applied != 2 {
		t.Fatalf("empty insert failed: out=%q applied=%d err=%v", string(out), applied, err)
	}

	// Single delete.
	out, _, _, err = ApplyHashlineEdits(src, "", []HashlineEdit{
		{Op: "delete", Start: anchorFor(3, "three")},
	})
	if err != nil {
		t.Fatalf("delete failed: %v", err)
	}
	if string(out) != "one\ntwo\nfour\n" {
		t.Fatalf("delete got %q", string(out))
	}

	// Delete all lines returns empty slice.
	out, newSnap, _, err = ApplyHashlineEdits(src, "", []HashlineEdit{
		{Op: "delete", Start: anchorFor(1, "one"), End: anchorFor(4, "four")},
	})
	if err != nil {
		t.Fatalf("delete all failed: %v", err)
	}
	if len(out) != 0 || newSnap != "E3B0" {
		t.Fatalf("expected empty output and E3B0, got %q %q", string(out), newSnap)
	}
}

func TestApplyHashlineEditsPreservesCRLFAndTrailingNewline(t *testing.T) {
	// CRLF with trailing newline.
	srcWith := []byte("a\r\nb\r\nc\r\n")
	out, _, _, err := ApplyHashlineEdits(srcWith, "", []HashlineEdit{
		{Op: "replace", Start: anchorFor(2, "b"), Lines: []string{"B1", "B2"}},
	})
	if err != nil {
		t.Fatalf("CRLF replace failed: %v", err)
	}
	if string(out) != "a\r\nB1\r\nB2\r\nc\r\n" {
		t.Fatalf("CRLF trailing newline not preserved: %q", string(out))
	}

	// CRLF without trailing newline.
	srcWithout := []byte("a\r\nb\r\nc")
	out, _, _, err = ApplyHashlineEdits(srcWithout, "", []HashlineEdit{
		{Op: "insert_after", Start: anchorFor(3, "c"), Lines: []string{"d"}},
	})
	if err != nil {
		t.Fatalf("CRLF no-trailing-LF insert failed: %v", err)
	}
	if string(out) != "a\r\nb\r\nc\r\nd" {
		t.Fatalf("CRLF without trailing LF not preserved: %q", string(out))
	}

	// LF without trailing newline.
	lfNoTrail := []byte("a\nb")
	out, _, _, err = ApplyHashlineEdits(lfNoTrail, "", []HashlineEdit{
		{Op: "replace", Start: anchorFor(1, "a"), Lines: []string{"A"}},
	})
	if err != nil {
		t.Fatalf("LF no-trailing-LF replace failed: %v", err)
	}
	if string(out) != "A\nb" {
		t.Fatalf("LF without trailing LF not preserved: %q", string(out))
	}
}

func TestApplyHashlineEditsMultipleOutOfOrder(t *testing.T) {
	src := []byte("l1\nl2\nl3\nl4\nl5\n")
	edits := []HashlineEdit{
		{Op: "replace", Start: anchorFor(1, "l1"), Lines: []string{"L1"}},
		{Op: "insert_after", Start: anchorFor(5, "l5"), Lines: []string{"L6"}},
		{Op: "delete", Start: anchorFor(3, "l3")},
		{Op: "insert_before", Start: anchorFor(4, "l4"), Lines: []string{"L3.5"}},
	}
	out, newSnap, applied, err := ApplyHashlineEdits(src, HashlineSnapshot(src), edits)
	if err != nil {
		t.Fatalf("multiple edits failed: %v", err)
	}
	want := "L1\nl2\nL3.5\nl4\nl5\nL6\n"
	if string(out) != want {
		t.Fatalf("got %q, want %q", string(out), want)
	}
	if applied != len(edits) {
		t.Fatalf("expected applied=%d, got %d", len(edits), applied)
	}
	if newSnap != HashlineSnapshot(out) {
		t.Fatalf("snapshot mismatch: got %q, want %q", newSnap, HashlineSnapshot(out))
	}
}

func TestApplyHashlineEditsErrors(t *testing.T) {
	src := []byte("alpha\nbeta\ngamma\ndelta\n")
	snap := HashlineSnapshot(src)

	// Empty edits.
	if _, _, _, err := ApplyHashlineEdits(src, snap, nil); err == nil {
		t.Fatalf("expected error for empty edits")
	}

	// Snapshot mismatch.
	_, _, _, err := ApplyHashlineEdits(src, "0000", []HashlineEdit{
		{Op: "delete", Start: anchorFor(1, "alpha")},
	})
	if err == nil || !strings.Contains(err.Error(), "0000") || !strings.Contains(err.Error(), snap) {
		t.Fatalf("expected snapshot mismatch showing expected and actual, got: %v", err)
	}

	// Line hash mismatch.
	actualBeta := HashlineLineHash("beta")
	wrongHash := "00"
	if actualBeta == wrongHash {
		wrongHash = "ff"
	}
	_, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "replace", Start: fmt.Sprintf("2:%s", wrongHash), Lines: []string{"BETA"}},
	})
	wantMsg := fmt.Sprintf("anchor mismatch at line 2: expected 2:%s, actual 2:%s", wrongHash, actualBeta)
	if err == nil || !strings.Contains(err.Error(), wantMsg) {
		t.Fatalf("expected error containing %q, got: %v", wantMsg, err)
	}

	// End anchor hash mismatch.
	actualGamma := HashlineLineHash("gamma")
	wrongEnd := "11"
	if actualGamma == wrongEnd {
		wrongEnd = "ee"
	}
	_, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "delete", Start: anchorFor(2, "beta"), End: fmt.Sprintf("3:%s", wrongEnd)},
	})
	wantEndMsg := fmt.Sprintf("anchor mismatch at line 3: expected 3:%s, actual 3:%s", wrongEnd, actualGamma)
	if err == nil || !strings.Contains(err.Error(), wantEndMsg) {
		t.Fatalf("expected error containing %q, got: %v", wantEndMsg, err)
	}

	// Overlapping range edits.
	_, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "replace", Start: anchorFor(1, "alpha"), End: anchorFor(3, "gamma"), Lines: []string{"x"}},
		{Op: "delete", Start: anchorFor(3, "gamma"), End: anchorFor(4, "delta")},
	})
	if err == nil {
		t.Fatalf("expected error for overlapping replace/delete edits")
	}

	// Insert targeting inside a deleted/replaced range.
	_, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "delete", Start: anchorFor(2, "beta"), End: anchorFor(4, "delta")},
		{Op: "insert_before", Start: anchorFor(3, "gamma"), Lines: []string{"x"}},
	})
	if err == nil {
		t.Fatalf("expected error for insert targeting inside deleted range")
	}

	// End line before start line.
	_, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "delete", Start: anchorFor(3, "gamma"), End: anchorFor(2, "beta")},
	})
	if err == nil {
		t.Fatalf("expected error when end line < start line")
	}

	// Out-of-range line.
	_, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "delete", Start: "5:00"},
	})
	if err == nil {
		t.Fatalf("expected error for out-of-range line")
	}

	// Invalid op.
	_, _, _, err = ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "append", Start: anchorFor(1, "alpha"), Lines: []string{"x"}},
	})
	if err == nil {
		t.Fatalf("expected error for invalid op")
	}

	// Invalid anchor syntax cases.
	badAnchors := []string{"", "1", "0:ab", "-1:ab", "1:a", "1:abc", "1:zz", "x:ab"}
	for _, bad := range badAnchors {
		if _, _, _, err := ApplyHashlineEdits(src, snap, []HashlineEdit{
			{Op: "delete", Start: bad},
		}); err == nil {
			t.Fatalf("expected error for invalid anchor %q", bad)
		}
	}

	// End anchor not allowed on insert_*.
	if _, _, _, err := ApplyHashlineEdits(src, snap, []HashlineEdit{
		{Op: "insert_before", Start: anchorFor(2, "beta"), End: anchorFor(3, "gamma"), Lines: []string{"x"}},
	}); err == nil {
		t.Fatalf("expected error for end anchor on insert_before")
	}
}
