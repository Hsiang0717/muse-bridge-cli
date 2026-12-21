package protocol

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// forbiddenWireTokens lists reverse-engineered upstream wire literals that
// must remain strictly isolated inside internal/protocol.
var forbiddenWireTokens = []string{
	"hatch_widget",
	"client_app_id",
	"delta.presentation",
	"browser_task",
	"reply_to_message_id",
	"event_name",
	"chat.stream",
	"chat.subscribe",
	"chat.history",
	"chat.cancel",
	"fs.write",
}

// aclAllowlist is reserved for strictly justified protocol-agnostic literals.
// Format: "<slash-relative-path-from-repo-root>:<token>".
var aclAllowlist = map[string]string{}

func TestACLBoundaryNoUpstreamWireLiterals(t *testing.T) {
	scanDirs := []string{
		"../../cmd",
		"../session",
		"../mcp",
		"../terminal",
		"../tui",
	}
	fset := token.NewFileSet()
	totalFiles := 0
	var violations []string

	for _, dir := range scanDirs {
		dirFiles := 0
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			dirFiles++
			totalFiles++

			file, perr := parser.ParseFile(fset, path, nil, 0) // comments ignored by default
			if perr != nil {
				t.Fatalf("parse %s: %v", path, perr)
			}
			rel := filepath.ToSlash(filepath.Clean(path))
			rel = strings.TrimPrefix(rel, "../../")
			rel = strings.TrimPrefix(rel, "../")
			if !strings.HasPrefix(rel, "cmd/") && !strings.HasPrefix(rel, "internal/") {
				rel = "internal/" + rel
			}

			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				val, uerr := strconv.Unquote(lit.Value)
				if uerr != nil {
					return true
				}
				for _, tok := range forbiddenWireTokens {
					if strings.Contains(val, tok) {
						key := rel + ":" + tok
						if _, allowed := aclAllowlist[key]; allowed {
							continue
						}
						pos := fset.Position(lit.Pos())
						violations = append(violations, pos.String()+": string literal contains forbidden upstream wire token "+strconv.Quote(tok))
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
		if dirFiles == 0 {
			t.Fatalf("ACL guard scanned 0 non-test .go files in %s", dir)
		}
	}

	if totalFiles == 0 {
		t.Fatal("ACL guard scanned 0 files")
	}
	if len(violations) > 0 {
		t.Fatalf("upstream wire literals leaked outside internal/protocol (scanned %d files):\n%s",
			totalFiles, strings.Join(violations, "\n"))
	}
	t.Logf("ACL guard passed: %d non-test .go files scanned, 0 violations", totalFiles)
}
