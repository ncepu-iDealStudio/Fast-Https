package arch_test

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// TestNoExecInProduction 守住「管理命令不执行任意 Shell」。
// 只允许 Unix、Windows 后台启动及服务重启路径按约定重新执行自身。
func TestNoExecInProduction(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, dir := range []string{"cmd", "management"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Errorf("解析 %s: %v", path, err)
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if err := checkExec(fset, filepath.ToSlash(rel), file); err != nil {
				t.Error(err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func checkExec(fset *token.FileSet, path string, file *ast.File) error {
	var importsExec, importsOS bool
	for _, imp := range file.Imports {
		name, _ := strconv.Unquote(imp.Path.Value)
		switch name {
		case "os/exec":
			if imp.Name != nil {
				return fmt.Errorf("%s: os/exec must not be aliased", path)
			}
			importsExec = true
		case "os":
			importsOS = imp.Name == nil
		}
	}
	if !importsExec {
		return nil
	}
	var function string
	var allowed []string
	switch path {
	case "cmd/internal/servicecmd/daemon_unix.go", "cmd/internal/servicecmd/daemon_windows.go":
		function, allowed = "Daemonize", []string{"exec.Command(exe, os.Args[1:]...)"}
	case "cmd/internal/cli/restart_windows.go":
		function, allowed = "restartService", []string{`exec.Command(self, "stop")`, `exec.Command(self, "start")`}
	default:
		return fmt.Errorf("%s: unexpected os/exec import", path)
	}
	if !importsOS {
		return fmt.Errorf("%s: self-exec requires os.Executable", path)
	}
	// Track the actual local binding, not just its spelling. Reject any other
	// use (including reassignment or taking its address) of the executable path.
	approved := map[*ast.Ident]bool{}
	paths := map[*ast.Object]bool{}
	commands := map[*ast.Object]bool{}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != function {
			continue
		}
		for n := range ast.Preorder(fn.Body) {
			switch n := n.(type) {
			case *ast.AssignStmt:
				if n.Tok != token.DEFINE || len(n.Rhs) != 1 {
					break
				}
				id, ok := n.Lhs[0].(*ast.Ident)
				call, isCall := n.Rhs[0].(*ast.CallExpr)
				if !ok || !isCall {
					break
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					break
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Obj != nil {
					break
				}
				if pkg.Name == "os" && sel.Sel.Name == "Executable" && len(n.Lhs) == 2 && len(call.Args) == 0 && id.Obj != nil && id.Obj.Decl == n {
					paths[id.Obj], approved[id] = true, true
				}
				if pkg.Name != "exec" || len(call.Args) != 2 || len(n.Lhs) != 1 {
					break
				}
				arg, ok := call.Args[0].(*ast.Ident)
				if !ok || !paths[arg.Obj] {
					break
				}
				var text bytes.Buffer
				if format.Node(&text, fset, call) == nil && slices.Contains(allowed, text.String()) {
					approved[pkg], approved[arg], approved[id] = true, true, true
					commands[id.Obj] = true
				}
			case *ast.SelectorExpr:
				// Do not let the Cmd escape or rewrite its Path/Args after construction.
				if id, ok := n.X.(*ast.Ident); ok && commands[id.Obj] {
					switch n.Sel.Name {
					case "Dir", "Run", "Start", "Wait":
						approved[id] = true
					case "Env", "ExtraFiles", "SysProcAttr", "Stdin", "Stdout", "Stderr", "Process":
						approved[id] = function == "Daemonize"
					}
				}
			}
		}
	}
	for n := range ast.Preorder(file) {
		id, ok := n.(*ast.Ident)
		if ok && !approved[id] && (id.Name == "exec" || paths[id.Obj] || commands[id.Obj]) {
			return fmt.Errorf("%s: unapproved process invocation or variable use: %s", fset.Position(id.Pos()), id.Name)
		}
	}
	return nil
}

func TestDaemonSelfExecOnly(t *testing.T) {
	for _, platform := range []string{"unix", "windows"} {
		path := "cmd/internal/servicecmd/daemon_" + platform + ".go"
		for _, tc := range []struct {
			body   string
			wantOK bool
		}{
			{`command := exec.Command(exe, os.Args[1:]...); command.Start()`, true},
			{`command := exec.Command(exe, os.Args[1:]...); command.Path = other; command.Start()`, false},
			{`command := exec.Command(other, os.Args[1:]...); command.Start()`, false},
			{`command := exec.Command(exe, other); command.Start()`, false},
		} {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, path, `package servicecmd
import ("os"; "os/exec")
func Daemonize(other string) { exe, _ := os.Executable(); `+tc.body+` }`, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkExec(fset, path, file); (err == nil) != tc.wantOK {
				t.Errorf("%s: %s: want allowed=%v, got %v", platform, tc.body, tc.wantOK, err)
			}
		}
	}
}

func TestRejectUnsafeExec(t *testing.T) {
	for name, body := range map[string]string{
		"shell":                 `cmd := exec.Command("sh", "-c", userInput)`,
		"dynamic subcommand":    `cmd := exec.Command(self, userInput)`,
		"reassigned executable": `self = userInput; cmd := exec.Command(self, "stop")`,
		"shadowed executable":   `{ self := userInput; cmd := exec.Command(self, "stop"); cmd.Run() }`,
		"command alias":         `run := exec.Command; cmd := run(self, "stop")`,
		"rewritten executable":  `cmd := exec.Command(self, "start"); cmd.Path = userInput`,
	} {
		t.Run(name, func(t *testing.T) {
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "restart_windows.go", `package cli
import ("os"; "os/exec")
func restartService(userInput string) { self, _ := os.Executable(); `+body+` }`, 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkExec(fset, "cmd/internal/cli/restart_windows.go", file); err == nil {
				t.Fatal("unsafe exec was accepted")
			}
		})
	}
}
