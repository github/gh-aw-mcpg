package main

import (
	"fmt"
	"math"
	"path"
	"sort"
	"strings"
	"unicode"
)

const (
	tinyGoFileLines   = 60
	tinyRustFileLines = 80
	minExtractFiles   = 10
	minStemGroupFiles = 3
	godFileLines      = 600
)

// methodNameStoplist holds method names too generic to resolve by name.
var methodNameStoplist = map[string]bool{
	"String": true, "Error": true, "Close": true, "Lock": true, "Unlock": true, "Get": true,
	"Set": true, "Run": true, "Start": true, "Stop": true, "Read": true, "Write": true,
	"Name": true, "Len": true, "Reset": true, "Load": true, "Store": true, "Add": true,
	"Delete": true, "Init": true, "Validate": true, "Handle": true, "ServeHTTP": true,
}

// goFileGraph holds name-resolved references between files of one package.
type goFileGraph struct {
	files []*goFile
	// refs[i][j] lists names declared in files[j] that files[i] references.
	refs []map[int][]string
}

func buildGoFileGraph(pkg *goPackage) *goFileGraph {
	g := &goFileGraph{files: pkg.Files, refs: make([]map[int][]string, len(pkg.Files))}
	declOwner := map[string][]int{}
	methodOwners := map[string][]int{}
	for j, f := range pkg.Files {
		for name := range f.Decls {
			declOwner[name] = append(declOwner[name], j)
		}
		for name := range f.Methods {
			methodOwners[name] = append(methodOwners[name], j)
		}
	}
	for i, f := range pkg.Files {
		g.refs[i] = map[int][]string{}
		for name := range f.Uses {
			if strings.HasPrefix(name, ".") {
				method := name[1:]
				var matches []int
				for _, j := range methodOwners[method] {
					if pkg.Files[j].Constraint == f.Constraint {
						matches = append(matches, j)
					}
				}
				if len(matches) == 1 && matches[0] != i && len(method) >= 4 && !methodNameStoplist[method] {
					g.refs[i][matches[0]] = append(g.refs[i][matches[0]], method+"()")
				}
				continue
			}
			var matches []int
			for _, j := range declOwner[name] {
				if pkg.Files[j].Constraint == f.Constraint {
					matches = append(matches, j)
				}
			}
			if len(matches) == 1 && matches[0] != i {
				g.refs[i][matches[0]] = append(g.refs[i][matches[0]], name)
			}
		}
		for j := range g.refs[i] {
			sort.Strings(g.refs[i][j])
		}
	}
	return g
}

func (g *goFileGraph) weight(i, j int) int {
	return len(g.refs[i][j])
}

func analyzeBoundary(goProg *goProgram, rustProg *rustProgram) []Candidate {
	var cands []Candidate
	for _, pkg := range goProg.Packages {
		graph := buildGoFileGraph(pkg)
		cands = append(cands, goCoalesceCandidates(pkg, graph)...)
		cands = append(cands, goExtractCandidates(pkg, graph)...)
	}
	cands = append(cands, rustCoalesceCandidates(rustProg)...)
	cands = append(cands, rustExtractCandidates(rustProg)...)
	return cands
}

func goCoalesceCandidates(pkg *goPackage, g *goFileGraph) []Candidate {
	tiny := map[int]bool{}
	for i, f := range pkg.Files {
		if f.CodeLines <= tinyGoFileLines && len(f.Decls)+len(f.Methods) > 0 {
			tiny[i] = true
		}
	}
	visited := map[int]bool{}
	var cands []Candidate
	for i := range pkg.Files {
		if !tiny[i] || visited[i] {
			continue
		}
		group := []int{}
		stack := []int{i}
		visited[i] = true
		for len(stack) > 0 {
			cur := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			group = append(group, cur)
			for j := range pkg.Files {
				if !tiny[j] || visited[j] || pkg.Files[j].Constraint != pkg.Files[cur].Constraint {
					continue
				}
				forward, backward := g.weight(cur, j), g.weight(j, cur)
				if forward+backward > 0 && (len(pkg.Files) > 2 || forward > 0 && backward > 0) {
					visited[j] = true
					stack = append(stack, j)
				}
			}
		}
		if len(group) < 2 {
			continue
		}
		sort.Ints(group)
		if c, ok := goGroupCandidate(pkg, g, group, "coalesce-files"); ok {
			cands = append(cands, c)
		}
	}
	return cands
}

func goExtractCandidates(pkg *goPackage, g *goFileGraph) []Candidate {
	if len(pkg.Files) < minExtractFiles {
		return nil
	}
	stems := map[string][]int{}
	for i, f := range pkg.Files {
		base := strings.TrimSuffix(path.Base(f.Path), ".go")
		stem, _, _ := strings.Cut(base, "_")
		stems[stem] = append(stems[stem], i)
	}
	var cands []Candidate
	for _, group := range stems {
		if len(group) < minStemGroupFiles || float64(len(group)) > 0.7*float64(len(pkg.Files)) {
			continue
		}
		if c, ok := goGroupCandidate(pkg, g, group, "extract-subsystem"); ok {
			cands = append(cands, c)
		}
	}
	return cands
}

func goGroupCandidate(pkg *goPackage, g *goFileGraph, group []int, kind string) (Candidate, bool) {
	in := map[int]bool{}
	for _, i := range group {
		in[i] = true
	}
	internal, outbound, inbound := 0, 0, 0
	apiNames := map[string]bool{}
	depNames := map[string]bool{}
	var internalLinks []string
	lines := 0
	constraints := map[string]bool{}
	for _, i := range group {
		lines += pkg.Files[i].CodeLines
		if pkg.Files[i].Constraint != "" {
			constraints[pkg.Files[i].Constraint] = true
		}
		for j, names := range g.refs[i] {
			if in[j] {
				internal += len(names)
				internalLinks = append(internalLinks, fmt.Sprintf("`%s` uses %s from `%s`", path.Base(pkg.Files[i].Path), limitNames(names, 4), path.Base(pkg.Files[j].Path)))
			} else {
				outbound += len(names)
				for _, n := range names {
					depNames[n] = true
				}
			}
		}
	}
	for j := range pkg.Files {
		if in[j] {
			continue
		}
		for i, names := range g.refs[j] {
			if in[i] {
				inbound += len(names)
				for _, n := range names {
					apiNames[n] = true
				}
			}
		}
	}
	total := internal + outbound + inbound
	if total == 0 || internal < 2 {
		return Candidate{}, false
	}
	cohesion := float64(internal) / float64(total)
	unexportedAPI := countUnexported(apiNames)
	unexportedDeps := countUnexported(depNames)
	cycleRisk := len(apiNames) > 0 && len(depNames) > 0
	var score float64
	switch kind {
	case "coalesce-files":
		if cohesion < 0.4 {
			return Candidate{}, false
		}
		score = cohesion * math.Log2(1+float64(len(group)))
	default:
		if cohesion < 0.3 || internal < 3 {
			return Candidate{}, false
		}
		score = cohesion * math.Log2(1+float64(len(group))) / (1 + 0.1*float64(unexportedAPI+unexportedDeps))
		if cycleRisk {
			score *= 0.5
		}
	}
	sort.Strings(internalLinks)
	paths := make([]string, 0, len(group))
	c := Candidate{
		Language: "go",
		Kind:     kind,
		Score:    score,
		Metrics: map[string]float64{
			"files":                float64(len(group)),
			"package_files":        float64(len(pkg.Files)),
			"code_lines":           float64(lines),
			"internal_refs":        float64(internal),
			"outbound_refs":        float64(outbound),
			"inbound_refs":         float64(inbound),
			"cohesion":             cohesion,
			"api_names":            float64(len(apiNames)),
			"unexported_api_names": float64(unexportedAPI),
			"unexported_deps":      float64(unexportedDeps),
		},
	}
	for _, i := range group {
		f := pkg.Files[i]
		paths = append(paths, f.Path)
		c.Locations = append(c.Locations, Location{Path: f.Path, Line: 1, Symbol: fmt.Sprintf("%d code lines, %d decls", f.CodeLines, len(f.Decls)+len(f.Methods))})
	}
	c.Key = fmt.Sprintf("boundary:go:%s:%s:%s", kind, slug(pkg.Dir), shortHash(paths...))
	if kind == "coalesce-files" {
		c.Summary = fmt.Sprintf("%d tightly coupled small files in package %s (%s)", len(group), pkg.Name, pkg.Dir)
		if lines > godFileLines {
			c.Cautions = append(c.Cautions, fmt.Sprintf("merged file would have ~%d code lines; avoid creating a new god file", lines))
		}
	} else {
		c.Summary = fmt.Sprintf("cohesive %d-file subsystem inside flat package %s (%d files)", len(group), pkg.Dir, len(pkg.Files))
		c.Evidence = append(c.Evidence, fmt.Sprintf("names the rest of the package uses from this group (would become the extracted API): %s", limitNames(sortedKeys(apiNames), 10)))
		c.Evidence = append(c.Evidence, fmt.Sprintf("names this group uses from the rest of the package: %s", limitNames(sortedKeys(depNames), 10)))
		if cycleRisk {
			c.Cautions = append(c.Cautions, "references flow both ways; extracting a subpackage would create an import cycle unless dependencies are inverted behind a narrow interface")
		}
		if unexportedAPI+unexportedDeps > 0 {
			c.Cautions = append(c.Cautions, fmt.Sprintf("%d unexported names cross the proposed boundary; extraction would expand visibility", unexportedAPI+unexportedDeps))
		}
		if strings.HasPrefix(pkg.Dir, "internal/") {
			c.Evidence = append(c.Evidence, "a new subpackage under "+pkg.Dir+"/ stays within the internal/ visibility rule")
		}
	}
	c.Evidence = append(c.Evidence, internalLinks...)
	if len(constraints) > 0 {
		c.Cautions = append(c.Cautions, "build-constrained files in group: "+strings.Join(sortedKeys(constraints), "; ")+"; validate every tag configuration")
	}
	return c, true
}

func countUnexported(names map[string]bool) int {
	count := 0
	for n := range names {
		r := []rune(strings.TrimSuffix(n, "()"))
		if len(r) > 0 && !unicode.IsUpper(r[0]) {
			count++
		}
	}
	return count
}

func limitNames(names []string, n int) string {
	if len(names) == 0 {
		return "(none)"
	}
	quoted := make([]string, 0, n)
	for i, name := range names {
		if i == n {
			quoted = append(quoted, fmt.Sprintf("… +%d", len(names)-n))
			break
		}
		quoted = append(quoted, "`"+name+"`")
	}
	return strings.Join(quoted, ", ")
}

// rustModuleRefs returns, for each file, the item names of other modules it
// references (by identifier name).
func rustModuleRefs(prog *rustProgram) []map[int][]string {
	owner := map[string]int{}
	ambiguous := map[string]bool{}
	for j, f := range prog.Files {
		for _, item := range f.Items {
			if prev, ok := owner[item.Name]; ok && prev != j {
				ambiguous[item.Name] = true
			}
			owner[item.Name] = j
		}
	}
	refs := make([]map[int][]string, len(prog.Files))
	for i, f := range prog.Files {
		refs[i] = map[int][]string{}
		for name := range f.Refs {
			if j, ok := owner[name]; ok && j != i && !ambiguous[name] {
				refs[i][j] = append(refs[i][j], name)
			}
		}
		for j := range refs[i] {
			sort.Strings(refs[i][j])
		}
	}
	return refs
}

func rustCoalesceCandidates(prog *rustProgram) []Candidate {
	refs := rustModuleRefs(prog)
	var cands []Candidate
	for i, a := range prog.Files {
		if a.CodeLines > tinyRustFileLines {
			continue
		}
		for j := i + 1; j < len(prog.Files); j++ {
			b := prog.Files[j]
			if b.CodeLines > tinyRustFileLines || path.Dir(a.Path) != path.Dir(b.Path) {
				continue
			}
			internal := len(refs[i][j]) + len(refs[j][i])
			external := 0
			for k := range prog.Files {
				if k != i && k != j {
					external += len(refs[i][k]) + len(refs[j][k]) + len(refs[k][i]) + len(refs[k][j])
				}
			}
			if internal < 2 || float64(internal)/float64(internal+external) < 0.4 {
				continue
			}
			cohesion := float64(internal) / float64(internal+external)
			cands = append(cands, Candidate{
				Key:      fmt.Sprintf("boundary:rust:coalesce-files:%s", shortHash(a.Path, b.Path)),
				Language: "rust",
				Kind:     "coalesce-files",
				Score:    cohesion,
				Summary:  fmt.Sprintf("tightly coupled small modules %s and %s", a.Module, b.Module),
				Locations: []Location{
					{Path: a.Path, Line: 1, Symbol: fmt.Sprintf("%d code lines", a.CodeLines)},
					{Path: b.Path, Line: 1, Symbol: fmt.Sprintf("%d code lines", b.CodeLines)},
				},
				Metrics:  map[string]float64{"internal_refs": float64(internal), "external_refs": float64(external), "cohesion": cohesion},
				Evidence: []string{fmt.Sprintf("%s uses %s; %s uses %s", a.Module, limitNames(refs[i][j], 6), b.Module, limitNames(refs[j][i], 6))},
				Cautions: []string{"merging modules changes `mod` declarations and paths; preserve pub/pub(crate) visibility and re-exports"},
			})
		}
	}
	return cands
}

var rustPrefixStoplist = map[string]bool{
	"is": true, "get": true, "set": true, "new": true, "to": true, "from": true, "as": true,
	"with": true, "has": true, "make": true, "build": true, "parse": true, "default": true,
}

func rustExtractCandidates(prog *rustProgram) []Candidate {
	var cands []Candidate
	for _, f := range prog.Files {
		var free []*rustFn
		for _, fn := range f.Fns {
			if fn.Impl == "" {
				free = append(free, fn)
			}
		}
		if len(free) < 25 {
			continue
		}
		byName := map[string]int{}
		groups := map[string][]int{}
		for idx, fn := range free {
			byName[fn.Name] = idx
			if len(fn.NameTokens) > 1 && !rustPrefixStoplist[fn.NameTokens[0]] {
				groups[fn.NameTokens[0]] = append(groups[fn.NameTokens[0]], idx)
			}
		}
		calls := make([]map[int]bool, len(free))
		for idx, fn := range free {
			calls[idx] = map[int]bool{}
			for k := 0; k+1 < len(fn.Body); k++ {
				t := fn.Body[k]
				if t.Kind != rIdent || fn.Body[k+1].Text != "(" || (k > 0 && fn.Body[k-1].Text == ".") {
					continue
				}
				if target, ok := byName[t.Text]; ok && target != idx {
					calls[idx][target] = true
				}
			}
		}
		for prefix, group := range groups {
			if len(group) < 4 || len(group) > len(free)/2 {
				continue
			}
			in := map[int]bool{}
			for _, idx := range group {
				in[idx] = true
			}
			internal, outbound, inbound := 0, 0, 0
			api := map[string]bool{}
			for idx := range free {
				for target := range calls[idx] {
					switch {
					case in[idx] && in[target]:
						internal++
					case in[idx]:
						outbound++
					case in[target]:
						inbound++
						api[free[target].Name] = true
					}
				}
			}
			total := internal + outbound + inbound
			if internal < 3 || total == 0 || float64(internal)/float64(total) < 0.3 {
				continue
			}
			cohesion := float64(internal) / float64(total)
			c := Candidate{
				Language: "rust",
				Kind:     "extract-subsystem",
				Score:    cohesion * math.Log2(1+float64(len(group))),
				Summary:  fmt.Sprintf("%d `%s_*` functions in %s form a cohesive call cluster", len(group), prefix, f.Module),
				Metrics: map[string]float64{
					"functions": float64(len(group)), "module_functions": float64(len(free)),
					"internal_calls": float64(internal), "outbound_calls": float64(outbound),
					"inbound_calls": float64(inbound), "cohesion": cohesion, "api_functions": float64(len(api)),
				},
				Evidence: []string{
					fmt.Sprintf("functions called from the rest of the module (candidate API): %s", limitNames(sortedKeys(api), 8)),
					"calls are resolved by bare function name within this file only; methods, trait calls and macro-generated calls are not counted",
				},
				Cautions: []string{"a new module must not widen visibility beyond pub(crate) or create a new god module"},
			}
			var names []string
			for _, idx := range group {
				fn := free[idx]
				names = append(names, fn.Name)
				c.Locations = append(c.Locations, Location{Path: f.Path, Line: fn.Line, Symbol: fn.Name})
			}
			sort.Strings(names)
			c.Key = fmt.Sprintf("boundary:rust:extract-subsystem:%s:%s", slug(f.Module+"-"+prefix), shortHash(names...))
			if f.MacroRules > 0 {
				c.Cautions = append(c.Cautions, fmt.Sprintf("module defines %d macro_rules! macros whose expansions are not analyzed", f.MacroRules))
			}
			cands = append(cands, c)
		}
	}
	return cands
}
