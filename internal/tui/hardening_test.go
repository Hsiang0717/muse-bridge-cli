package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadAndExpandCustomCommands(t *testing.T) {
	proj := t.TempDir()
	cmdDir := filepath.Join(proj, ".muse", "commands")
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cmdDir, "review.md"),
		[]byte("# 檢視變更\n請幫我 review：$ARGUMENTS\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Built-in collision should be ignored.
	if err := os.WriteFile(filepath.Join(cmdDir, "help.md"),
		[]byte("should not override builtin"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmds := loadCustomCommands(proj)
	if len(cmds) != 1 || cmds[0].Name != "review" {
		t.Fatalf("unexpected custom commands: %+v", cmds)
	}
	if !cmds[0].HasArgs {
		t.Fatalf("expected HasArgs=true for review.md")
	}
	expanded := expandCustomCommand(cmds[0], "main.go")
	if !strings.Contains(expanded, "請幫我 review：main.go") {
		t.Fatalf("unexpected expansion: %q", expanded)
	}
}
