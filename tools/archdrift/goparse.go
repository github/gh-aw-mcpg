package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// goFile is one parsed production Go file.
type goFile struct {
	Path       string
	Dir        string
	fset       *token.FileSet
	Pkg        string
	Constraint string
	CodeLines  int
	AST        *ast.File
	// Imports maps the local package name to its import path.
	Imports map[string]string
	// Decls are package-level names declared in the file (methods use their bare name).
	Decls map[string]bool
	// Methods are method names declared in the file.
	Methods map[string]bool
	// Uses counts identifier and selector names referenced in the file.
	Uses map[string]int
}

// goFunc is one function or method declaration.
type goFunc struct {
	File       *goFile
	Decl       *ast.FuncDecl
	Name       string
	Recv       string
	Line       int
	EndLine    int
	Stmts      int
	Params     []string
	Results    []string
	NameTokens []string
	Shape      []string
	Shingles   map[string]bool
	Flags      []string
}

// Ident returns a package-qualified, stable identity for the function.
func (f *goFunc) Ident() string {
	if f.Recv != "" {
		return f.File.Dir + "." + f.Recv + "." + f.Name
	}
	return f.File.Dir + "." + f.Name
}

// Signature renders the normalized parameter and result types.
func (f *goFunc) Signature() string {
	return "(" + strings.Join(f.Params, ", ") + ") -> (" + strings.Join(f.Results, ", ") + ")"
}

type goPackage struct {
	Dir   string
	Name  string
	Files []*goFile
}

type goProgram struct {
	Fset     *token.FileSet
	Files    []*goFile
	Packages []*goPackage
	Funcs    []*goFunc
	Errors   []string
}

func loadGo(root string, paths []string) *goProgram {
	prog := &goProgram{Fset: token.NewFileSet()}
	byDir := map[string]*goPackage{}
	for _, rel := range paths {
		file, err := parser.ParseFile(prog.Fset, filepath.Join(root, rel), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			prog.Errors = append(prog.Errors, rel+": "+err.Error())
			continue
		}
		gf := &goFile{
			Path:    rel,
			fset:    prog.Fset,
			Dir:     path.Dir(rel),
			Pkg:     file.Name.Name,
			AST:     file,
			Imports: map[string]string{},
			Decls:   map[string]bool{},
			Methods: map[string]bool{},
			Uses:    map[string]int{},
		}
		if expr := goBuildConstraint(fileHeaderComments(file)); expr != nil {
			gf.Constraint = expr.String()
		}
		gf.CodeLines = codeLines(prog.Fset, file)
		indexGoFile(gf)
		prog.Files = append(prog.Files, gf)
		pkg := byDir[gf.Dir]
		if pkg == nil {
			pkg = &goPackage{Dir: gf.Dir, Name: gf.Pkg}
			byDir[gf.Dir] = pkg
			prog.Packages = append(prog.Packages, pkg)
		}
		pkg.Files = append(pkg.Files, gf)
		for _, decl := range file.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
				prog.Funcs = append(prog.Funcs, newGoFunc(prog.Fset, gf, fd))
			}
		}
	}
	sort.Slice(prog.Packages, func(i, j int) bool { return prog.Packages[i].Dir < prog.Packages[j].Dir })
	return prog
}

func fileHeaderComments(file *ast.File) []string {
	var lines []string
	for _, group := range file.Comments {
		if group.Pos() >= file.Package {
			break
		}
		for _, c := range group.List {
			lines = append(lines, strings.TrimSpace(c.Text))
		}
	}
	return lines
}

// codeLines counts lines that carry at least one non-comment token.
func codeLines(fset *token.FileSet, file *ast.File) int {
	lines := map[int]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			return false
		}
		if _, ok := n.(*ast.CommentGroup); ok {
			return false
		}
		lines[fset.Position(n.Pos()).Line] = true
		if end := n.End(); end.IsValid() {
			lines[fset.Position(end-1).Line] = true
		}
		return true
	})
	return len(lines)
}

func indexGoFile(gf *goFile) {
	for _, imp := range gf.AST.Imports {
		importPath, _ := strconv.Unquote(imp.Path.Value)
		name := path.Base(importPath)
		if len(name) > 1 && name[0] == 'v' {
			if version, err := strconv.Atoi(name[1:]); err == nil && version >= 2 && strconv.Itoa(version) == name[1:] {
				name = path.Base(path.Dir(importPath))
			}
		}
		if imp.Name != nil {
			name = imp.Name.Name
		}
		gf.Imports[name] = importPath
	}
	declared := map[*ast.Ident]bool{gf.AST.Name: true}
	for _, decl := range gf.AST.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			declared[d.Name] = true
			if d.Recv != nil {
				gf.Methods[d.Name.Name] = true
			} else if d.Name.Name != "init" && d.Name.Name != "_" {
				gf.Decls[d.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					declared[s.Name] = true
					gf.Decls[s.Name.Name] = true
				case *ast.ValueSpec:
					for _, name := range s.Names {
						declared[name] = true
						if name.Name != "_" {
							gf.Decls[name.Name] = true
						}
					}
				}
			}
		}
	}
	ast.Inspect(gf.AST, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if _, isPkg := gf.Imports[id.Name]; isPkg {
					return false
				}
			}
			gf.Uses["."+x.Sel.Name]++
			ast.Inspect(x.X, func(inner ast.Node) bool {
				if id, ok := inner.(*ast.Ident); ok {
					gf.Uses[id.Name]++
				}
				return true
			})
			return false
		case *ast.Ident:
			if !declared[x] {
				gf.Uses[x.Name]++
			}
		}
		return true
	})
}

func newGoFunc(fset *token.FileSet, gf *goFile, fd *ast.FuncDecl) *goFunc {
	fn := &goFunc{
		File:    gf,
		Decl:    fd,
		Name:    fd.Name.Name,
		Line:    fset.Position(fd.Pos()).Line,
		EndLine: fset.Position(fd.End()).Line,
	}
	if fd.Recv != nil && len(fd.Recv.List) > 0 {
		fn.Recv = receiverName(fd.Recv.List[0].Type)
	}
	fn.Params = fieldTypes(fd.Type.Params)
	fn.Results = fieldTypes(fd.Type.Results)
	fn.NameTokens = nameTokens(fn.Name)
	fn.Shape = goShape(gf, fd.Body)
	fn.Shingles = shingles(fn.Shape, 3)
	fn.Stmts = countStmts(fd.Body)
	fn.Flags = goFlags(gf, fd, fn.Results)
	return fn
}

func receiverName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return receiverName(t.X)
	case *ast.IndexExpr:
		return receiverName(t.X)
	case *ast.IndexListExpr:
		return receiverName(t.X)
	case *ast.Ident:
		return t.Name
	}
	return types.ExprString(expr)
}

func fieldTypes(list *ast.FieldList) []string {
	if list == nil {
		return nil
	}
	var out []string
	for _, field := range list.List {
		typ := types.ExprString(field.Type)
		count := len(field.Names)
		if count == 0 {
			count = 1
		}
		for range count {
			out = append(out, typ)
		}
	}
	return out
}

func countStmts(body *ast.BlockStmt) int {
	count := 0
	ast.Inspect(body, func(n ast.Node) bool {
		if _, ok := n.(ast.Stmt); ok {
			if _, isBlock := n.(*ast.BlockStmt); !isBlock {
				count++
			}
		}
		return true
	})
	return count
}

var predeclared = map[string]bool{
	"nil": true, "true": true, "false": true, "iota": true,
	"append": true, "cap": true, "clear": true, "close": true, "copy": true, "delete": true,
	"len": true, "make": true, "max": true, "min": true, "new": true, "panic": true,
	"recover": true, "error": true, "string": true, "bool": true, "int": true, "any": true,
	"byte": true, "rune": true, "int64": true, "uint64": true, "float64": true,
}

// goShape linearizes an AST into abstract node tokens. Local identifiers and
// literal values are abstracted; imported package selectors and predeclared
// identifiers are kept because they carry behavior.
func goShape(gf *goFile, root ast.Node) []string {
	var out []string
	ast.Inspect(root, func(n ast.Node) bool {
		switch x := n.(type) {
		case nil:
			return false
		case *ast.Ident:
			if predeclared[x.Name] {
				out = append(out, x.Name)
			} else {
				out = append(out, "id")
			}
		case *ast.BasicLit:
			out = append(out, "lit:"+x.Kind.String())
		case *ast.BinaryExpr:
			out = append(out, "bin"+x.Op.String())
		case *ast.UnaryExpr:
			out = append(out, "un"+x.Op.String())
		case *ast.AssignStmt:
			out = append(out, "assign"+x.Tok.String())
		case *ast.BranchStmt:
			out = append(out, x.Tok.String())
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if _, isPkg := gf.Imports[id.Name]; isPkg {
					out = append(out, id.Name+"."+x.Sel.Name)
					return false
				}
			}
			out = append(out, "sel")
		default:
			out = append(out, strings.TrimPrefix(reflect.TypeOf(n).String(), "*ast."))
		}
		return true
	})
	return out
}

func goFlags(gf *goFile, fd *ast.FuncDecl, results []string) []string {
	flags := map[string]bool{}
	for _, r := range results {
		if r == "error" {
			flags["returns-error"] = true
		}
	}
	for _, p := range fieldTypes(fd.Type.Params) {
		if p == "context.Context" {
			flags["context"] = true
		}
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt:
			flags["goroutine"] = true
		case *ast.DeferStmt:
			flags["defer"] = true
		case *ast.SelectStmt:
			flags["select"] = true
		case *ast.SendStmt:
			flags["channel-send"] = true
		case *ast.SelectorExpr:
			switch x.Sel.Name {
			case "Lock", "Unlock", "RLock", "RUnlock":
				flags["locking"] = true
			}
			if id, ok := x.X.(*ast.Ident); ok {
				switch gf.Imports[id.Name] {
				case "unsafe":
					flags["unsafe"] = true
				case "sync/atomic":
					flags["atomic"] = true
				case "crypto/subtle", "crypto/hmac", "crypto/sha256", "crypto/rand":
					flags["crypto"] = true
				}
			}
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && (id.Name == "panic" || id.Name == "recover") {
				flags[id.Name] = true
			}
		}
		return true
	})
	return sortedKeys(flags)
}

// nameTokens splits camelCase, PascalCase, snake_case and acronyms into
// lowercase tokens.
func nameTokens(name string) []string {
	var tokens []string
	var current []rune
	runes := []rune(name)
	flush := func() {
		if len(current) > 0 {
			tokens = append(tokens, strings.ToLower(string(current)))
			current = current[:0]
		}
	}
	for i, r := range runes {
		switch {
		case r == '_' || r == '-':
			flush()
			continue
		case unicode.IsUpper(r):
			prevLower := i > 0 && (unicode.IsLower(runes[i-1]) || unicode.IsDigit(runes[i-1]))
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			prevUpper := i > 0 && unicode.IsUpper(runes[i-1])
			if prevLower || (prevUpper && nextLower) {
				flush()
			}
		}
		current = append(current, r)
	}
	flush()
	return tokens
}
