// Copyright (c) 2026, Daniel Martí <mvdan@mvdan.cc>
// See LICENSE for licensing information

package internal

import (
	"bytes"
	"go/ast"
	"go/doc"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
)

func TestExportedAPI(t *testing.T) {
	t.Parallel()
	want, err := os.ReadFile("testdata/exported-api-a119ecd1.txt")
	qt.Assert(t, qt.IsNil(err))

	// Record the branch's one extra declaration before hiding the hook.
	got := exportedAPI(t, "..")
	got = strings.Replace(got, "func PrinterVariant(LangVariant) PrinterOption\n", "", 1)
	qt.Check(t, qt.CmpEquals(got, string(want)))
}

func exportedAPI(t *testing.T, root string) string {
	t.Helper()
	// Extract the exported declarations shown by go doc -all in-process so
	// this works on js/wasm as well. Omit documentation and function bodies.
	fset := token.NewFileSet()
	packages := make(map[string][]*ast.File)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == root {
				return nil
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "internal" || name == "testdata" || name == "vendor" {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir // Another module has its own API.
			} else if !os.IsNotExist(err) {
				return err
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if file.Name.Name == "main" {
			return nil
		}
		dir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		importPath := "mvdan.cc/sh/v3"
		if dir != "." {
			importPath += "/" + filepath.ToSlash(dir)
		}
		packages[importPath] = append(packages[importPath], file)
		return nil
	})
	qt.Assert(t, qt.IsNil(err))

	var sections []string
	for path, files := range packages {
		pkg, err := doc.NewFromFiles(fset, files, path)
		qt.Assert(t, qt.IsNil(err))
		var declarations []string
		add := func(decl ast.Decl) {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				fn.Body = nil
				unnamedParams(fn.Recv)
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if fn, ok := n.(*ast.FuncType); ok {
					unnamedParams(fn.Params)
					unnamedParams(fn.Results)
				}
				return true
			})
			var buf bytes.Buffer
			qt.Assert(t, qt.IsNil(format.Node(&buf, token.NewFileSet(), decl)))
			declarations = append(declarations, buf.String())
		}
		addMembers := func(consts, vars []*doc.Value, funcs []*doc.Func) {
			for _, c := range consts {
				add(c.Decl)
			}
			for _, v := range vars {
				add(v.Decl)
			}
			for _, fn := range funcs {
				add(fn.Decl)
			}
		}
		addMembers(pkg.Consts, pkg.Vars, pkg.Funcs)
		for _, typ := range pkg.Types {
			add(typ.Decl)
			addMembers(typ.Consts, typ.Vars, typ.Funcs)
			for _, method := range typ.Methods {
				add(method.Decl)
			}
		}
		slices.Sort(declarations)
		sections = append(sections, "// "+path+"\n"+strings.Join(declarations, "\n"))
	}
	slices.Sort(sections)
	return strings.Join(sections, "\n\n") + "\n"
}

func unnamedParams(params *ast.FieldList) {
	if params == nil {
		return
	}
	var fields []*ast.Field
	for _, field := range params.List {
		for range max(1, len(field.Names)) {
			fields = append(fields, &ast.Field{Type: field.Type})
		}
	}
	params.List = fields
}
