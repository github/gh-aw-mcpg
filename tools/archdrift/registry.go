package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

const (
	minDispatchArms   = 6
	minChainBranches  = 5
	minRepeatedStmts  = 5
	minArmUniformity  = 0.5
	minChainSameSubj  = 0.8
	minRepeatedTokens = 4
)

func analyzeRegistry(goProg *goProgram, rustProg *rustProgram) []Candidate {
	var cands []Candidate
	for _, fn := range goProg.Funcs {
		cands = append(cands, goRegistryCandidates(goProg.Fset, fn)...)
	}
	for _, fn := range rustProg.Fns {
		cands = append(cands, rustRegistryCandidates(fn)...)
	}
	counts := make(map[string]int)
	for _, c := range cands {
		counts[c.Key]++
	}
	ordinals := make(map[string]int)
	for i := range cands {
		key := cands[i].Key
		if counts[key] > 1 {
			ordinals[key]++
			cands[i].Key = fmt.Sprintf("%s:%d", key, ordinals[key])
		}
	}
	return cands
}

// uniformity returns the share of the most common fingerprint.
func uniformity(prints []string) (float64, int) {
	counts := map[string]int{}
	best := 0
	for _, p := range prints {
		counts[p]++
		if counts[p] > best {
			best = counts[p]
		}
	}
	if len(prints) == 0 {
		return 0, 0
	}
	return float64(best) / float64(len(prints)), len(counts)
}

// dispatchQualifies accepts wide dispatch points whose arms are mostly
// uniform, or that contain a uniform subset of at least minDispatchArms arms.
func dispatchQualifies(arms int, uni float64) bool {
	if arms < minDispatchArms {
		return false
	}
	return uni >= minArmUniformity || uniformArms(arms, uni) >= minDispatchArms
}

func uniformArms(arms int, uni float64) int {
	return int(uni*float64(arms) + 0.5)
}

func dispatchScore(arms int, uni, literalFrac float64) float64 {
	return float64(uniformArms(arms, uni)) * (0.5 + 0.5*literalFrac) * (0.5 + 0.5*uni)
}

func goStmtsPrint(gf *goFile, stmts []ast.Stmt) string {
	var parts []string
	for _, s := range stmts {
		parts = append(parts, strings.Join(goShape(gf, s), " "))
	}
	return strings.Join(parts, " ; ")
}

func goRegistryCandidates(fset *token.FileSet, fn *goFunc) []Candidate {
	var cands []Candidate
	gf := fn.File
	seenIf := map[*ast.IfStmt]bool{}
	ast.Inspect(fn.Decl.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SwitchStmt:
			if c, ok := goSwitchCandidate(fset, fn, x); ok {
				cands = append(cands, c)
			}
		case *ast.IfStmt:
			if seenIf[x] {
				return true
			}
			if c, ok := goIfChainCandidate(fset, fn, x, seenIf); ok {
				cands = append(cands, c)
			}
		case *ast.BlockStmt:
			cands = append(cands, goRepeatedStmtCandidates(fset, fn, gf, x.List)...)
		case *ast.CaseClause:
			cands = append(cands, goRepeatedStmtCandidates(fset, fn, gf, x.Body)...)
		}
		return true
	})
	return cands
}

func goSwitchCandidate(fset *token.FileSet, fn *goFunc, sw *ast.SwitchStmt) (Candidate, bool) {
	var prints []string
	literalKeys, keys := 0, 0
	hasDefault, fallthroughs, concurrency, earlyReturns := false, 0, false, 0
	defaultSummary := ""
	for _, stmt := range sw.Body.List {
		clause := stmt.(*ast.CaseClause)
		if clause.List == nil {
			hasDefault = true
			defaultSummary = summarizeDefault(fn.File, clause.Body)
			continue
		}
		for _, e := range clause.List {
			keys++
			if isConstantish(e) {
				literalKeys++
			}
		}
		prints = append(prints, goStmtsPrint(fn.File, clause.Body))
		ast.Inspect(clause, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.BranchStmt:
				if n.Tok == token.FALLTHROUGH {
					fallthroughs++
				}
			case *ast.GoStmt, *ast.DeferStmt, *ast.SelectStmt:
				concurrency = true
			case *ast.ReturnStmt:
				earlyReturns++
			}
			return true
		})
	}
	arms := len(prints)
	uni, distinct := uniformity(prints)
	if !dispatchQualifies(arms, uni) {
		return Candidate{}, false
	}
	literalFrac := float64(literalKeys) / float64(max(keys, 1))
	subject := "(none)"
	if sw.Tag != nil {
		subject = types.ExprString(sw.Tag)
	}
	line := fset.Position(sw.Pos()).Line
	c := Candidate{
		Key:       fmt.Sprintf("registry:go:switch:%s:%s", slug(fn.File.Dir+"-"+fn.Name), shortHash(fn.Ident(), fn.File.Path, fn.File.Constraint, "switch", subject)),
		Language:  "go",
		Kind:      "switch-dispatch",
		Score:     dispatchScore(arms, uni, literalFrac),
		Summary:   fmt.Sprintf("switch on `%s` in %s has %d arms, %.0f%% structurally identical", subject, fn.Name, arms, uni*100),
		Locations: []Location{{Path: fn.File.Path, Line: line, Symbol: fn.Name}},
		Metrics: map[string]float64{
			"arms": float64(arms), "uniformity": uni, "distinct_arm_shapes": float64(distinct),
			"constant_key_fraction": literalFrac, "fallthroughs": float64(fallthroughs),
		},
		Evidence: []string{fmt.Sprintf("%d of %d case keys are constants or literals", literalKeys, keys)},
	}
	c.Evidence = append(c.Evidence, defaultEvidence(hasDefault, defaultSummary))
	if earlyReturns > 0 {
		c.Evidence = append(c.Evidence, fmt.Sprintf("%d return statements inside arms (short-circuit behavior to preserve)", earlyReturns))
	}
	if fallthroughs > 0 {
		c.Cautions = append(c.Cautions, "uses fallthrough; ordering semantics must be preserved")
	}
	if concurrency {
		c.Cautions = append(c.Cautions, "arms contain go/defer/select; preserve concurrency semantics")
	}
	if distinct > 1 {
		c.Cautions = append(c.Cautions, fmt.Sprintf("%d distinct arm shapes (%d arms share the dominant shape); keep materially different arms explicit", distinct, uniformArms(arms, uni)))
	}
	return c, true
}

func summarizeDefault(gf *goFile, body []ast.Stmt) string {
	text := goStmtsPrint(gf, body)
	switch {
	case strings.Contains(text, "fmt.Errorf") || strings.Contains(text, "errors.New"):
		return "returns/creates an error (fail-closed)"
	case strings.Contains(text, "false") && strings.Contains(text, "ReturnStmt"):
		return "returns false"
	case strings.Contains(text, "nil") && strings.Contains(text, "ReturnStmt"):
		return "returns nil"
	case len(body) == 0:
		return "is empty"
	}
	return "has custom logic"
}

func defaultEvidence(hasDefault bool, summary string) string {
	if !hasDefault {
		return "no default arm: unmatched keys fall through to code after the dispatch"
	}
	return "default arm " + summary + "; a table must keep the same fallback"
}

func isConstantish(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		return true
	case *ast.SelectorExpr:
		_, ok := x.X.(*ast.Ident)
		return ok
	case *ast.ParenExpr:
		return isConstantish(x.X)
	}
	return false
}

// chainSubject returns the compared expression for `x == lit`,
// `lit == x` or `pkg.Func(x, lit)` conditions.
func chainSubject(cond ast.Expr) string {
	switch x := cond.(type) {
	case *ast.BinaryExpr:
		if x.Op == token.EQL {
			if isConstantish(x.Y) && !isConstantish(x.X) {
				return types.ExprString(x.X)
			}
			if isConstantish(x.X) && !isConstantish(x.Y) {
				return types.ExprString(x.Y)
			}
			if _, ok := x.Y.(*ast.BasicLit); ok {
				return types.ExprString(x.X)
			}
		}
		if x.Op == token.LOR {
			left := chainSubject(x.X)
			if left != "" && left == chainSubject(x.Y) {
				return left
			}
		}
	case *ast.CallExpr:
		if len(x.Args) == 2 {
			if _, ok := x.Args[1].(*ast.BasicLit); ok {
				return types.ExprString(x.Fun) + "(" + types.ExprString(x.Args[0]) + ")"
			}
		}
	}
	return ""
}

func goIfChainCandidate(fset *token.FileSet, fn *goFunc, first *ast.IfStmt, seen map[*ast.IfStmt]bool) (Candidate, bool) {
	var subjects []string
	var prints []string
	hasElse := false
	for cur := first; cur != nil; {
		seen[cur] = true
		subjects = append(subjects, chainSubject(cur.Cond))
		prints = append(prints, goStmtsPrint(fn.File, cur.Body.List))
		switch next := cur.Else.(type) {
		case *ast.IfStmt:
			cur = next
		case *ast.BlockStmt:
			hasElse = true
			cur = nil
		default:
			cur = nil
		}
	}
	if len(subjects) < minChainBranches {
		return Candidate{}, false
	}
	counts := map[string]int{}
	best, subject := 0, ""
	for _, s := range subjects {
		if s == "" {
			continue
		}
		counts[s]++
		if counts[s] > best || (counts[s] == best && s < subject) {
			best, subject = counts[s], s
		}
	}
	same := float64(best) / float64(len(subjects))
	if same < minChainSameSubj {
		return Candidate{}, false
	}
	uni, distinct := uniformity(prints)
	line := fset.Position(first.Pos()).Line
	c := Candidate{
		Key:       fmt.Sprintf("registry:go:if-chain:%s:%s", slug(fn.File.Dir+"-"+fn.Name), shortHash(fn.Ident(), fn.File.Path, fn.File.Constraint, "if", subject)),
		Language:  "go",
		Kind:      "if-chain-dispatch",
		Score:     float64(len(subjects)) * same * (0.5 + 0.5*uni),
		Summary:   fmt.Sprintf("%d-branch if/else-if chain on `%s` in %s", len(subjects), subject, fn.Name),
		Locations: []Location{{Path: fn.File.Path, Line: line, Symbol: fn.Name}},
		Metrics:   map[string]float64{"branches": float64(len(subjects)), "same_subject": same, "uniformity": uni, "distinct_branch_shapes": float64(distinct)},
		Evidence:  []string{"branches are evaluated in order; the first match wins (short-circuit)"},
	}
	if hasElse {
		c.Evidence = append(c.Evidence, "final else branch provides the fallback")
	} else {
		c.Evidence = append(c.Evidence, "no final else: unmatched values continue after the chain")
	}
	if distinct > 1 {
		c.Cautions = append(c.Cautions, fmt.Sprintf("%d distinct branch shapes; keep materially different branches explicit", distinct))
	}
	return c, true
}

func goRepeatedStmtCandidates(fset *token.FileSet, fn *goFunc, gf *goFile, stmts []ast.Stmt) []Candidate {
	if len(stmts) > 0 {
		switch stmts[0].(type) {
		case *ast.CaseClause, *ast.CommClause:
			// switch/select bodies are ranked as dispatch, not statement runs.
			return nil
		}
	}
	var cands []Candidate
	for i := 0; i < len(stmts); {
		fp := strings.Join(goShape(gf, stmts[i]), " ")
		j := i + 1
		for j < len(stmts) && strings.Join(goShape(gf, stmts[j]), " ") == fp {
			j++
		}
		run := j - i
		if run >= minRepeatedStmts && strings.Count(fp, " ")+1 >= minRepeatedTokens && strings.Contains(fp, "lit:STRING") {
			start := fset.Position(stmts[i].Pos()).Line
			end := fset.Position(stmts[j-1].End()).Line
			callee := firstCallee(stmts[i])
			c := Candidate{
				Key:       fmt.Sprintf("registry:go:repeated:%s:%s", slug(fn.File.Dir+"-"+fn.Name), shortHash(fn.Ident(), fn.File.Path, fn.File.Constraint, "repeat", callee, fp)),
				Language:  "go",
				Kind:      "repeated-registration",
				Score:     float64(run) * 0.9,
				Summary:   fmt.Sprintf("%d consecutive structurally identical statements (callee `%s`) in %s", run, callee, fn.Name),
				Locations: []Location{{Path: fn.File.Path, Line: start, Symbol: fmt.Sprintf("%s lines %d-%d", fn.Name, start, end)}},
				Metrics:   map[string]float64{"statements": float64(run)},
				Evidence:  []string{"statements differ only in identifiers and literal values; execution order is sequential"},
			}
			if strings.Contains(fp, "IfStmt") || strings.Contains(fp, "ReturnStmt") {
				c.Evidence = append(c.Evidence, "each statement can short-circuit (if/return); a loop must stop at the same point and return the same error")
			}
			cands = append(cands, c)
		}
		i = j
	}
	return cands
}

func firstCallee(stmt ast.Stmt) string {
	callee := ""
	ast.Inspect(stmt, func(n ast.Node) bool {
		if callee != "" {
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			callee = types.ExprString(call.Fun)
			return false
		}
		return true
	})
	if callee == "" {
		return "(none)"
	}
	return callee
}

// rustRegistryCandidates scans a function body for wide match expressions,
// if/else-if chains and runs of repeated statements.
func rustRegistryCandidates(fn *rustFn) []Candidate {
	var cands []Candidate
	body := fn.Body
	for i := 0; i < len(body); i++ {
		if body[i].Kind == rIdent && body[i].Text == "match" {
			if c, ok := rustMatchCandidate(fn, i); ok {
				cands = append(cands, c)
			}
		}
	}
	cands = append(cands, rustRepeatedCandidates(fn)...)
	return cands
}

func matchBracket(toks []rTok, i int) int {
	depth := 0
	for j := i; j < len(toks); j++ {
		if toks[j].Kind != rPunct {
			continue
		}
		switch toks[j].Text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
			if depth == 0 {
				return j + 1
			}
		}
	}
	return len(toks)
}

type rustArm struct {
	pattern []rTok
	expr    []rTok
}

func rustMatchArms(toks []rTok) []rustArm {
	var arms []rustArm
	i := 0
	for i < len(toks) {
		start := i
		depth := 0
		for i < len(toks) && (depth != 0 || toks[i].Text != "=>") {
			switch toks[i].Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
			i++
		}
		if i >= len(toks) {
			break
		}
		pattern := toks[start:i]
		i++
		exprStart := i
		if i < len(toks) && toks[i].Text == "{" {
			i = matchBracket(toks, i)
			expr := toks[exprStart:i]
			if i < len(toks) && toks[i].Text == "," {
				i++
			}
			arms = append(arms, rustArm{pattern, expr})
			continue
		}
		depth = 0
		for i < len(toks) && (depth != 0 || toks[i].Text != ",") {
			switch toks[i].Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				depth--
			}
			i++
		}
		arms = append(arms, rustArm{pattern, toks[exprStart:i]})
		if i < len(toks) {
			i++
		}
	}
	return arms
}

func rustMatchCandidate(fn *rustFn, at int) (Candidate, bool) {
	body := fn.Body
	j := at + 1
	depth := 0
	for j < len(body) && (depth != 0 || body[j].Text != "{") {
		switch body[j].Text {
		case "(", "[":
			depth++
		case ")", "]":
			depth--
		}
		j++
	}
	if j >= len(body) {
		return Candidate{}, false
	}
	scrutinee := joinRust(body[at+1 : j])
	close := matchBracket(body, j)
	arms := rustMatchArms(body[j+1 : close-1])
	var prints []string
	literal, wildcard := 0, ""
	for _, arm := range arms {
		pat := joinRust(arm.pattern)
		if pat == "_" {
			wildcard = joinRust(arm.expr)
			continue
		}
		if rustPatternConstantish(arm.pattern) {
			literal++
		}
		prints = append(prints, strings.Join(rustShape(arm.expr), " "))
	}
	uni, distinct := uniformity(prints)
	if !dispatchQualifies(len(prints), uni) {
		return Candidate{}, false
	}
	literalFrac := float64(literal) / float64(len(prints))
	c := Candidate{
		Key:       fmt.Sprintf("registry:rust:match:%s:%s", slug(fn.File.Module+"-"+fn.Name), shortHash(fn.Ident(), "match", scrutinee)),
		Language:  "rust",
		Kind:      "match-dispatch",
		Score:     dispatchScore(len(prints), uni, literalFrac),
		Summary:   fmt.Sprintf("match on `%s` in %s has %d arms, %.0f%% structurally identical", scrutinee, fn.Name, len(prints), uni*100),
		Locations: []Location{{Path: fn.File.Path, Line: body[at].Line, Symbol: fn.Name}},
		Metrics: map[string]float64{
			"arms": float64(len(prints)), "uniformity": uni, "distinct_arm_shapes": float64(distinct),
			"constant_pattern_fraction": literalFrac,
		},
	}
	if wildcard != "" {
		c.Evidence = append(c.Evidence, "wildcard arm `_ => "+truncate(wildcard, 60)+"` defines the fallback; a table must keep it")
	} else {
		c.Evidence = append(c.Evidence, "no wildcard arm (exhaustive enum match): an enum-based dispatch keeps compiler exhaustiveness checks")
	}
	if distinct > 1 {
		c.Cautions = append(c.Cautions, fmt.Sprintf("%d distinct arm shapes (%d arms share the dominant shape); keep materially different arms explicit", distinct, uniformArms(len(prints), uni)))
	}
	return c, true
}

func rustPatternConstantish(pattern []rTok) bool {
	for _, t := range pattern {
		switch t.Kind {
		case rString, rNumber, rChar:
			continue
		case rPunct:
			if t.Text == "|" || t.Text == "::" {
				continue
			}
			return false
		case rIdent:
			continue
		default:
			return false
		}
	}
	return len(pattern) > 0
}

func rustRepeatedCandidates(fn *rustFn) []Candidate {
	var stmts [][]rTok
	depth, start := 0, 0
	for i, t := range fn.Body {
		switch t.Text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		case ";":
			if depth == 0 {
				stmts = append(stmts, fn.Body[start:i+1])
				start = i + 1
			}
		}
	}
	var cands []Candidate
	for i := 0; i < len(stmts); {
		fp := strings.Join(rustShape(stmts[i]), " ")
		j := i + 1
		for j < len(stmts) && strings.Join(rustShape(stmts[j]), " ") == fp {
			j++
		}
		run := j - i
		if run >= minRepeatedStmts && len(stmts[i]) >= minRepeatedTokens && strings.Contains(fp, "str") {
			c := Candidate{
				Key:       fmt.Sprintf("registry:rust:repeated:%s:%s", slug(fn.File.Module+"-"+fn.Name), shortHash(fn.Ident(), "repeat", fp)),
				Language:  "rust",
				Kind:      "repeated-registration",
				Score:     float64(run) * 0.9,
				Summary:   fmt.Sprintf("%d consecutive structurally identical statements in %s", run, fn.Name),
				Locations: []Location{{Path: fn.File.Path, Line: stmts[i][0].Line, Symbol: fmt.Sprintf("%s lines %d-%d", fn.Name, stmts[i][0].Line, stmts[j-1][len(stmts[j-1])-1].Line)}},
				Metrics:   map[string]float64{"statements": float64(run)},
				Evidence:  []string{"statements differ only in identifiers and literal values; sequential evaluation order"},
			}
			if strings.Contains(fp, "?") || strings.Contains(fp, "return") {
				c.Evidence = append(c.Evidence, "statements can short-circuit (`?`/return); preserve the stop point and error")
			}
			cands = append(cands, c)
		}
		i = j
	}
	return cands
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
