package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"sort"
	"strings"
)

const (
	minGoTypedScore   = 4.0
	minRustTypedScore = 6.0
)

// intentionallyDynamicGoDirs hold generic JSON utilities or protocol
// pass-through code where dynamic values are usually by design.
var intentionallyDynamicGoDirs = []string{
	"internal/util", "internal/sanitize", "internal/jqutil", "internal/middleware",
	"internal/mcp", "internal/proxy", "internal/mcpresult",
}

func analyzeTyped(goProg *goProgram, rustProg *rustProgram) []Candidate {
	var cands []Candidate
	keyUse := map[string]map[string]map[string]bool{}
	type goResult struct {
		fn *goFunc
		ev goTypedEvidence
	}
	var results []goResult
	for _, fn := range goProg.Funcs {
		ev := collectGoTyped(fn)
		results = append(results, goResult{fn, ev})
		for _, k := range ev.keys {
			if keyUse[fn.File.Dir] == nil {
				keyUse[fn.File.Dir] = map[string]map[string]bool{}
			}
			if keyUse[fn.File.Dir][k] == nil {
				keyUse[fn.File.Dir][k] = map[string]bool{}
			}
			keyUse[fn.File.Dir][k][fn.Ident()] = true
		}
	}
	for _, r := range results {
		if c, ok := goTypedCandidate(r.fn, r.ev, keyUse[r.fn.File.Dir]); ok {
			cands = append(cands, c)
		}
	}
	for _, fn := range rustProg.Fns {
		if c, ok := rustTypedCandidate(fn); ok {
			cands = append(cands, c)
		}
	}
	return cands
}

type goTypedEvidence struct {
	indexAsserts   int
	otherAsserts   int
	typeSwitches   int
	dynamicTypes   int
	typedDecodes   int
	dynamicDecodes int
	rawMessages    int
	keys           []string
	firstLine      int
}

func isDynamicType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name == "any"
	case *ast.InterfaceType:
		return t.Methods == nil || len(t.Methods.List) == 0
	case *ast.MapType:
		key, ok := t.Key.(*ast.Ident)
		return ok && key.Name == "string" && isDynamicType(t.Value)
	case *ast.ArrayType:
		return isDynamicType(t.Elt)
	case *ast.StarExpr:
		return isDynamicType(t.X)
	}
	return false
}

func collectGoTyped(fn *goFunc) goTypedEvidence {
	var ev goTypedEvidence
	localTypes := map[string]ast.Expr{}
	recordLocal := func(name *ast.Ident, typ ast.Expr) {
		if name != nil && typ != nil {
			localTypes[name.Name] = typ
		}
	}
	for _, list := range []*ast.FieldList{fn.Decl.Type.Params, fn.Decl.Type.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			if isDynamicType(field.Type) {
				ev.dynamicTypes++
			}
			for _, name := range field.Names {
				recordLocal(name, field.Type)
			}
		}
	}
	keySet := map[string]bool{}
	ast.Inspect(fn.Decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			for _, name := range x.Names {
				if x.Type != nil {
					recordLocal(name, x.Type)
					if isDynamicType(x.Type) {
						ev.dynamicTypes++
					}
				}
			}
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE && len(x.Lhs) == len(x.Rhs) {
				for i, lhs := range x.Lhs {
					id, ok := lhs.(*ast.Ident)
					if !ok {
						continue
					}
					switch rhs := x.Rhs[i].(type) {
					case *ast.CompositeLit:
						recordLocal(id, rhs.Type)
						if isDynamicType(rhs.Type) {
							ev.dynamicTypes++
						}
					case *ast.CallExpr:
						if fid, ok := rhs.Fun.(*ast.Ident); ok && (fid.Name == "make" || fid.Name == "new") && len(rhs.Args) > 0 {
							recordLocal(id, rhs.Args[0])
							if isDynamicType(rhs.Args[0]) {
								ev.dynamicTypes++
							}
						}
					}
				}
			}
		case *ast.TypeAssertExpr:
			if x.Type == nil {
				return true
			}
			if idx, ok := x.X.(*ast.IndexExpr); ok {
				if lit, ok := idx.Index.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					ev.indexAsserts++
					keySet[strings.Trim(lit.Value, "`\"")] = true
					if ev.firstLine == 0 {
						ev.firstLine = fn.File.lineOf(x)
					}
					return true
				}
			}
			ev.otherAsserts++
			if ev.firstLine == 0 {
				ev.firstLine = fn.File.lineOf(x)
			}
		case *ast.TypeSwitchStmt:
			ev.typeSwitches++
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && fn.File.Imports[id.Name] == "encoding/json" && x.Sel.Name == "RawMessage" {
				ev.rawMessages++
			}
		case *ast.CallExpr:
			target := decodeTarget(fn.File, x)
			if target == nil {
				return true
			}
			if dynamicTarget(target, localTypes) {
				ev.dynamicDecodes++
			} else {
				ev.typedDecodes++
			}
		}
		return true
	})
	ev.keys = sortedKeys(keySet)
	return ev
}

// decodeTarget returns the destination argument of json.Unmarshal or
// (*json.Decoder).Decode calls.
func decodeTarget(gf *goFile, call *ast.CallExpr) ast.Expr {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	if id, ok := sel.X.(*ast.Ident); ok && gf.Imports[id.Name] == "encoding/json" && sel.Sel.Name == "Unmarshal" && len(call.Args) == 2 {
		return call.Args[1]
	}
	if sel.Sel.Name == "Decode" && len(call.Args) == 1 {
		if inner, ok := sel.X.(*ast.CallExpr); ok {
			if isel, ok := inner.Fun.(*ast.SelectorExpr); ok && isel.Sel.Name == "NewDecoder" {
				return call.Args[0]
			}
		}
	}
	return nil
}

func dynamicTarget(target ast.Expr, locals map[string]ast.Expr) bool {
	if u, ok := target.(*ast.UnaryExpr); ok && u.Op == token.AND {
		target = u.X
	}
	if id, ok := target.(*ast.Ident); ok {
		if typ, ok := locals[id.Name]; ok {
			return isDynamicType(typ)
		}
	}
	return false
}

func (gf *goFile) lineOf(n ast.Node) int {
	return gf.fset.Position(n.Pos()).Line
}

func goTypedCandidate(fn *goFunc, ev goTypedEvidence, keyUse map[string]map[string]bool) (Candidate, bool) {
	dual := ev.typedDecodes > 0 && (ev.dynamicDecodes > 0 || ev.indexAsserts > 0)
	score := 3*float64(ev.indexAsserts) + float64(ev.otherAsserts) + float64(ev.typeSwitches) +
		0.5*float64(ev.dynamicTypes) + float64(ev.dynamicDecodes)
	if dual {
		score += 4
	}
	if score < minGoTypedScore {
		return Candidate{}, false
	}
	var cautions []string
	for _, dir := range intentionallyDynamicGoDirs {
		if fn.File.Dir == dir || strings.HasPrefix(fn.File.Dir, dir+"/") {
			cautions = append(cautions, "package "+fn.File.Dir+" commonly handles generic JSON or protocol pass-through; confirm the value has a fixed internal contract before typing it")
			score *= 0.6
			break
		}
	}
	if ev.rawMessages > 0 {
		cautions = append(cautions, "uses json.RawMessage, suggesting deliberate pass-through of part of the payload")
	}
	line := fn.Line
	if ev.firstLine > 0 {
		line = ev.firstLine
	}
	c := Candidate{
		Key:       fmt.Sprintf("typed:go:%s:%s", slug(fn.File.Dir+"-"+strings.TrimPrefix(fn.Recv+"-"+fn.Name, "-")), shortHash(fn.Ident(), fn.File.Path, fn.File.Constraint)),
		Language:  "go",
		Kind:      "dynamic-value-in-core-logic",
		Score:     score,
		Summary:   fmt.Sprintf("%s retains dynamic values after parsing (%d keyed casts, %d other casts)", qualifiedGoName(fn), ev.indexAsserts, ev.otherAsserts),
		Locations: []Location{{Path: fn.File.Path, Line: line, Symbol: qualifiedGoName(fn)}},
		Metrics: map[string]float64{
			"keyed_type_assertions": float64(ev.indexAsserts), "other_type_assertions": float64(ev.otherAsserts),
			"type_switches": float64(ev.typeSwitches), "dynamic_type_mentions": float64(ev.dynamicTypes),
			"typed_decodes": float64(ev.typedDecodes), "dynamic_decodes": float64(ev.dynamicDecodes),
		},
		Cautions: cautions,
	}
	if dual {
		c.Evidence = append(c.Evidence, "decodes into a typed value and also inspects untyped data in the same function (typed-plus-untyped fallback path)")
	}
	if len(ev.keys) > 0 {
		c.Evidence = append(c.Evidence, "string keys cast at runtime: "+limitNames(ev.keys, 8))
		var shared []string
		for _, k := range ev.keys {
			if n := len(keyUse[k]); n > 1 {
				shared = append(shared, fmt.Sprintf("`%s` (%d functions)", k, n))
			}
		}
		if len(shared) > 0 {
			sort.Strings(shared)
			c.Evidence = append(c.Evidence, "the same keys are cast in other functions of this package: "+strings.Join(shared, ", "))
		}
	}
	c.Evidence = append(c.Evidence, "preserve wire compatibility: unknown fields, missing vs null, zero-value defaults and error messages must behave as before")
	return c, true
}

func qualifiedGoName(fn *goFunc) string {
	if fn.Recv != "" {
		return fn.Recv + "." + fn.Name
	}
	return fn.Name
}

var rustAccessors = map[string]bool{
	"as_str": true, "as_object": true, "as_array": true, "as_u64": true, "as_i64": true,
	"as_f64": true, "as_bool": true, "as_null": true, "is_null": true, "is_object": true,
	"is_array": true, "is_string": true, "as_object_mut": true, "as_array_mut": true,
}

func rustTypedCandidate(fn *rustFn) (Candidate, bool) {
	accessors, keyed, typedDecode := 0, 0, 0
	keys := map[string]bool{}
	body := fn.Body
	for i, t := range body {
		switch {
		case t.Kind == rIdent && rustAccessors[t.Text] && i > 0 && body[i-1].Text == ".":
			accessors++
		case t.Kind == rIdent && (t.Text == "get" || t.Text == "pointer") && i > 0 && body[i-1].Text == "." &&
			i+2 < len(body) && body[i+1].Text == "(" && body[i+2].Kind == rString:
			keyed++
			keys[strings.Trim(body[i+2].Text, "\"")] = true
		case t.Text == "[" && i+2 < len(body) && body[i+1].Kind == rString && body[i+2].Text == "]" && i > 0 && body[i-1].Kind != rPunct:
			keyed++
			keys[strings.Trim(body[i+1].Text, "\"")] = true
		case t.Kind == rIdent && (t.Text == "from_value" || t.Text == "from_str" || t.Text == "from_slice"):
			typedDecode++
		}
	}
	sigValue := false
	for _, p := range append(append([]string(nil), fn.Params...), fn.Ret) {
		if strings.Contains(p, "Value") {
			sigValue = true
		}
	}
	dual := typedDecode > 0 && keyed > 0
	score := float64(keyed) + 0.5*float64(accessors)
	if sigValue {
		score += 2
	}
	if dual {
		score += 4
	}
	if score < minRustTypedScore {
		return Candidate{}, false
	}
	c := Candidate{
		Key:       fmt.Sprintf("typed:rust:%s:%s", slug(fn.File.Module+"-"+strings.TrimPrefix(fn.Impl+"-"+fn.Name, "-")), shortHash(fn.Ident())),
		Language:  "rust",
		Kind:      "dynamic-value-in-core-logic",
		Score:     score,
		Summary:   fmt.Sprintf("%s navigates serde_json::Value dynamically (%d keyed lookups, %d accessor casts)", fn.Name, keyed, accessors),
		Locations: []Location{{Path: fn.File.Path, Line: fn.Line, Symbol: fn.Name}},
		Metrics: map[string]float64{
			"keyed_lookups": float64(keyed), "accessor_casts": float64(accessors), "typed_decodes": float64(typedDecode),
		},
		Evidence: []string{"signature `" + fn.Signature() + "`"},
		Cautions: []string{"if the value is an open-ended external payload (e.g. arbitrary MCP tool responses), keep it dynamic; type only fixed internal contracts"},
	}
	if len(keys) > 0 {
		c.Evidence = append(c.Evidence, "string keys: "+limitNames(sortedKeys(keys), 8))
	}
	if dual {
		c.Evidence = append(c.Evidence, "combines typed serde decoding with keyed Value lookups (typed-plus-untyped path)")
	}
	c.Evidence = append(c.Evidence, "preserve serde behavior: unknown fields, missing vs null, #[serde(default)] semantics and error results")
	return c, true
}
