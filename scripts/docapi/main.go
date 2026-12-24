// Command docapi prints the exported API of the module in the current
// directory, and the types of the Go declarations read from standard input, in
// one form so that scripts/doc-api-check.py can compare them.
//
// Signatures carry parameter and result types only, and names from this module
// are printed as a user writes them, without a package qualifier.
package main

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"io"
	"os"
	"strings"
)

const module = "ublk.ehrlich.dev/go-ublk"

// Type is one exported type.
type Type struct {
	Underlying string            `json:"underlying"`
	Fields     map[string]string `json:"fields"`
	Methods    map[string]string `json:"methods"`
}

// API is the exported surface of the package.
type API struct {
	Funcs  map[string]string `json:"funcs"`
	Values map[string]string `json:"values"`
	Types  map[string]Type   `json:"types"`
}

// Decl is one declaration found in documentation.
type Decl struct {
	Kind    string            `json:"kind"` // func, method or type
	Name    string            `json:"name"`
	Recv    string            `json:"recv"`
	Sig     string            `json:"sig"`
	Named   bool              `json:"named"` // parameters were written "name Type"
	Fields  map[string]string `json:"fields"`
	Methods map[string]string `json:"methods"`
	Body    bool              `json:"body"`
}

func qualifier(p *types.Package) string {
	if p.Path() == module || strings.HasPrefix(p.Path(), module+"/") {
		return ""
	}
	return p.Name()
}

func typeString(t types.Type) string {
	return strings.ReplaceAll(types.TypeString(t, qualifier), "interface{}", "any")
}

func signature(s *types.Signature) string {
	var in, out []string
	for i := range s.Params().Len() {
		t := s.Params().At(i).Type()
		if s.Variadic() && i == s.Params().Len()-1 {
			in = append(in, "..."+typeString(t.(*types.Slice).Elem()))
			continue
		}
		in = append(in, typeString(t))
	}
	for i := range s.Results().Len() {
		out = append(out, typeString(s.Results().At(i).Type()))
	}
	return "(" + strings.Join(in, ", ") + ") (" + strings.Join(out, ", ") + ")"
}

func load() (API, error) {
	api := API{Funcs: map[string]string{}, Values: map[string]string{}, Types: map[string]Type{}}
	pkg, err := importer.ForCompiler(token.NewFileSet(), "source", nil).Import(module)
	if err != nil {
		return api, err
	}
	for _, name := range pkg.Scope().Names() {
		object := pkg.Scope().Lookup(name)
		if !object.Exported() {
			continue
		}
		switch object := object.(type) {
		case *types.Func:
			api.Funcs[name] = signature(object.Type().(*types.Signature))
		case *types.Const, *types.Var:
			api.Values[name] = typeString(object.Type())
		case *types.TypeName:
			t := types.Unalias(object.Type())
			entry := Type{Fields: map[string]string{}, Methods: map[string]string{}}
			switch u := t.Underlying().(type) {
			case *types.Struct:
				entry.Underlying = "struct"
				for i := range u.NumFields() {
					if f := u.Field(i); f.Exported() {
						entry.Fields[f.Name()] = typeString(f.Type())
					}
				}
			case *types.Interface:
				entry.Underlying = "interface"
			case *types.Signature:
				entry.Underlying = "func"
			default:
				entry.Underlying = typeString(u)
			}
			receiver := t
			if !types.IsInterface(t) {
				receiver = types.NewPointer(t)
			}
			methods := types.NewMethodSet(receiver)
			for i := range methods.Len() {
				if m := methods.At(i).Obj(); m.Exported() {
					entry.Methods[m.Name()] = signature(m.Type().(*types.Signature))
				}
			}
			api.Types[name] = entry
		}
	}
	return api, nil
}

func expression(e ast.Expr) string {
	var b bytes.Buffer
	_ = printer.Fprint(&b, token.NewFileSet(), e)
	s := strings.ReplaceAll(b.String(), "ublk.", "")
	return strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "interface{}", "any")
}

func fields(list *ast.FieldList) (out []string, named bool) {
	if list == nil {
		return nil, false
	}
	for _, f := range list.List {
		n := max(len(f.Names), 1)
		named = named || len(f.Names) > 0
		for range n {
			out = append(out, expression(f.Type))
		}
	}
	return out, named
}

func funcSignature(t *ast.FuncType) (string, bool) {
	in, named := fields(t.Params)
	out, _ := fields(t.Results)
	return "(" + strings.Join(in, ", ") + ") (" + strings.Join(out, ", ") + ")", named
}

// declarations parses one snippet, which may lack a package clause. A snippet
// that does not parse as declarations yields none: statements declare nothing
// to compare.
func declarations(source string) []Decl {
	if !strings.HasPrefix(strings.TrimSpace(source), "package ") {
		source = "package p\n" + source
	}
	file, err := parser.ParseFile(token.NewFileSet(), "snippet.go", source, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var out []Decl
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			decl := Decl{Kind: "func", Name: d.Name.Name, Body: d.Body != nil}
			decl.Sig, decl.Named = funcSignature(d.Type)
			if d.Recv != nil && len(d.Recv.List) == 1 {
				decl.Kind = "method"
				decl.Recv = strings.TrimPrefix(expression(d.Recv.List[0].Type), "*")
			}
			out = append(out, decl)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				t, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				decl := Decl{Kind: "type", Name: t.Name.Name, Fields: map[string]string{}, Methods: map[string]string{}}
				switch u := t.Type.(type) {
				case *ast.StructType:
					decl.Sig = "struct"
					for _, f := range u.Fields.List {
						for _, n := range f.Names {
							if n.IsExported() {
								decl.Fields[n.Name] = expression(f.Type)
							}
						}
					}
				case *ast.InterfaceType:
					decl.Sig = "interface"
					for _, f := range u.Methods.List {
						if method, ok := f.Type.(*ast.FuncType); ok && len(f.Names) == 1 {
							decl.Methods[f.Names[0].Name], _ = funcSignature(method)
						}
					}
				default:
					decl.Sig = expression(t.Type)
				}
				out = append(out, decl)
			}
		}
	}
	return out
}

func run() error {
	var snippets []string
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	if len(input) > 0 {
		if err := json.Unmarshal(input, &snippets); err != nil {
			return err
		}
	}
	api, err := load()
	if err != nil {
		return err
	}
	decls := make([][]Decl, len(snippets))
	for i, s := range snippets {
		decls[i] = declarations(s)
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		API   API      `json:"api"`
		Decls [][]Decl `json:"decls"`
	}{api, decls})
}

func main() {
	if err := run(); err != nil {
		os.Stderr.WriteString("docapi: " + err.Error() + "\n")
		os.Exit(1)
	}
}
