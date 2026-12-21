package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"muse/internal/i18n"
)

// i18nAllowlist holds zh literals that must stay zh in every locale:
// prompt-injection text sent to the model, internal protocol tags
// compared by value, and markers detected in our own output.
var i18nAllowlist = map[string]string{
	"背景":                    "internal source tag, compared by value; display goes through tr in displaySourceLabel",
	"[AGENTS.md 已載入: %d 檔]": "indicator injected into message text and detected by prefix",
	"[AGENTS.md 已載入:":       "detection prefix for the injected indicator",
	"以下是本機的常駐指令":            "resident-instructions injection prefix/detection",
	"以下是本機的常駐指令（AGENTS.md / CLAUDE.md），請在這個 session 遵守；後面的檔案較接近專案，衝突時以後者為準。\n": "prompt injection text",
	"（內容超過 32KiB 上限，已截斷）\n":       "prompt injection text",
	"[Agent Skill: %s]\n來源: %s\n": "prompt injection text",
	"以下 <skill> 區塊是使用者選用的 Agent Skill 指示，請依此執行本次任務。\n\n": "prompt injection text",
	"\n使用者參數/任務:\n%s\n": "prompt injection text",
	"\n使用者未提供參數，請依 skill 指示執行（需要資訊時先問使用者）。\n":                             "prompt injection text",
	"你目前所在的 Muse session 的 notify_session 值是 %q。":                         "prompt injection text",
	"經本機 file MCP 派背景 job 時（muse.job_start，或可能 auto-detach 的 muse.exec），": "prompt injection text",
	"請帶 notify_session: %q，完成事件才會回到這個 session；":                           "prompt injection text",
	"不帶的話事件會送到專案預設 session，不一定是你。\n%s\n":                                  "prompt injection text",
	"[選項按鈕，請在 App 點選或直接打字回覆]":                                             "const source text; display sites wrap tr()",
	"[內部標記]": "marker detected in our own output",
	"，。、；：": "punctuation trim set for parsing, not display text",
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || strings.ContainsRune("（）：；，。、！？", r) {
			return true
		}
	}
	return false
}

// TestNoHardcodedUIStrings fails when a zh UI literal is added
// without tr() wrapping and an enBySource entry. Static registries
// (package-level vars: placeholder hints, slash commands, themes)
// are translated at display sites, so their literals only need an
// en entry. Comparison/detection literals are protocol values.
func TestNoHardcodedUIStrings(t *testing.T) {
	var files []string
	roots := []string{
		filepath.Join("..", "..", "cmd"),
		filepath.Join("..", "..", "internal"),
	}
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				slash := filepath.ToSlash(path)
				if strings.HasSuffix(slash, "/internal/i18n") || slash == "internal/i18n" {
					return filepath.SkipDir
				}
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			files = append(files, path)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) == 0 {
		t.Fatal("i18n guard walked zero Go files")
	}
	for _, name := range files {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		type rng struct{ a, b int }
		var pkgRanges []rng
		for _, d := range file.Decls {
			if gd, ok := d.(*ast.GenDecl); ok {
				pkgRanges = append(pkgRanges, rng{fset.Position(gd.Pos()).Offset, fset.Position(gd.End()).Offset})
			}
		}
		inPkg := func(off int) bool {
			for _, r := range pkgRanges {
				if off >= r.a && off < r.b {
					return true
				}
			}
			return false
		}
		var stack []ast.Node
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			defer func() { stack = append(stack, n) }()
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil || !hasHan(val) {
				return true
			}
			if _, allowed := i18nAllowlist[val]; allowed {
				return true
			}
			line := fset.Position(lit.Pos()).Line
			wrapped, protocol := false, false
			for _, p := range stack {
				switch par := p.(type) {
				case *ast.CaseClause:
					for _, e := range par.List {
						if e == lit {
							protocol = true
						}
					}
				case *ast.BinaryExpr:
					if (par.Op == token.EQL || par.Op == token.NEQ) && (par.X == lit || par.Y == lit) {
						protocol = true
					}
				case *ast.KeyValueExpr:
					if par.Key == lit {
						protocol = true
					}
				case *ast.CallExpr:
					if id, ok := par.Fun.(*ast.Ident); ok && (id.Name == "tr" || id.Name == "trf") {
						wrapped = true
					}
					if sel, ok := par.Fun.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && id.Name == "i18n" && (sel.Sel.Name == "T" || sel.Sel.Name == "Tf") {
							wrapped = true
						}
						switch sel.Sel.Name {
						case "Contains", "HasPrefix", "HasSuffix", "TrimPrefix", "TrimSuffix", "EqualFold", "Index", "LastIndex", "Count":
							if id, ok := sel.X.(*ast.Ident); ok && id.Name == "strings" {
								protocol = true
							}
						}
					}
				}
			}
			_, hasEN := i18n.EnBySource[val]
			switch {
			case wrapped:
				if !hasEN {
					t.Errorf("%s:%d tr(%q) has no enBySource entry", name, line, val)
				}
			case protocol:
				// compared/detected by value; not display text
			case inPkg(fset.Position(lit.Pos()).Offset):
				if !hasEN {
					t.Errorf("%s:%d static registry literal %q has no enBySource entry", name, line, val)
				}
			default:
				t.Errorf("%s:%d hardcoded zh UI string %q: wrap in tr() and add enBySource entry, or allowlist with reason", name, line, val)
			}
			return true
		})
	}
}
