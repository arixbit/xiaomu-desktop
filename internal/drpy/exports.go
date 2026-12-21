package drpy

import (
	"cmp"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/js"
)

// ES imports must be bound before QuickJS can evaluate the default export.
// Inspect only exported bindings, so comments, strings and unrelated classes
// cannot change the asset loader. For unresolved or external bindings,
// keep the site's original classification without following imports.
func usesDrpyAssets(source string, fallback bool, host map[string]string) bool {
	module, err := js.Parse(parse.NewInputString(source), js.Options{})
	if err != nil {
		return fallback
	}
	bindings := make(map[string]js.IExpr)
	hostImports := make(map[string]string)
	var hasDefault bool
	var def js.IExpr
	var name string
	for _, stmt := range module.List {
		if imp, ok := stmt.(*js.ImportStmt); ok {
			// Module is the quoted string token, including its delimiters.
			if len(imp.Module) < 2 {
				continue
			}
			if _, ok := host[string(imp.Module[1:len(imp.Module)-1])]; ok {
				for _, alias := range imp.List {
					local := string(alias.Binding)
					hostImports[local] = cmp.Or(string(alias.Name), local)
				}
			}
			continue
		}
		decl, exported := stmt.(*js.ExportStmt)
		var expr js.IExpr
		if exported {
			for _, alias := range decl.List {
				switch string(alias.Binding) {
				case "__jsEvalReturn":
					return false
				case "default":
					hasDefault = true
					if decl.Module == nil {
						name = string(alias.Name)
					}
				}
			}
			expr = decl.Decl
			if decl.Default {
				hasDefault = true
				def = expr
			}
		} else {
			expr, _ = stmt.(js.IExpr)
		}
		switch d := expr.(type) {
		case *js.FuncDecl:
			if exported && !decl.Default && d.Name != nil && string(d.Name.Name()) == "__jsEvalReturn" {
				return false
			}
		case *js.ClassDecl:
			if d.Name != nil {
				bindings[string(d.Name.Name())] = d
			}
		case *js.VarDecl:
			for _, item := range d.List {
				if v, ok := item.Binding.(*js.Var); ok {
					if exported && string(v.Name()) == "__jsEvalReturn" {
						return false
					}
					bindings[string(v.Name())] = item.Default
				}
			}
		}
	}
	// A star re-export forwards named exports, never the drpy default.
	if !hasDefault {
		return false
	}
	if v, ok := def.(*js.Var); ok {
		name = string(v.Name())
	}
	if name != "" {
		def = bindings[name]
	}
	switch d := def.(type) {
	case *js.ClassDecl:
		// Static methods may be inherited from different local classes.
		var init, home bool
		for d != nil {
			for _, member := range d.List {
				m := member.Method
				if m == nil || !m.Static {
					continue
				}
				switch string(m.Name.Literal.Data) {
				case "init":
					init = true
				case "home":
					home = true
				}
			}
			if init && home {
				return true
			}
			switch base := d.Extends.(type) {
			case *js.Var:
				key := string(base.Name())
				if hostImports[key] == "Spider" {
					return false
				}
				d, _ = bindings[key].(*js.ClassDecl)
				delete(bindings, key) // Visit each local base at most once, even in cycles.
			case *js.DotExpr:
				if ns, ok := base.X.(*js.Var); ok && hostImports[string(ns.Name())] == "*" && string(base.Y.Data) == "Spider" {
					return false
				}
				return fallback
			default:
				return fallback
			}
		}
	case *js.ObjectExpr:
		// A named object can acquire methods after its declaration.
		return len(d.List) != 0 || (name != "" && fallback)
	}
	return fallback
}
