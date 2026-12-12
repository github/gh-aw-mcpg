package main

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// helper is a language-neutral view of a small function.
type helper struct {
	Lang     string
	Ident    string
	Name     string
	Path     string
	Line     int
	Unit     string
	Scope    string
	Params   []string
	Results  []string
	Tokens   []string
	Shingles map[string]bool
	Sig      string
	Size     int
	Flags    []string
}

const (
	maxHelperLines    = 30
	maxGoHelperStmts  = 12
	maxRustHelperToks = 160
	minHelperShape    = 6
)

func goHelpers(prog *goProgram) []helper {
	var out []helper
	for _, fn := range prog.Funcs {
		if fn.Recv != "" || fn.Name == "init" || fn.Name == "main" || fn.Name == "_" {
			continue
		}
		if fn.Stmts == 0 || fn.Stmts > maxGoHelperStmts || fn.EndLine-fn.Line > maxHelperLines || len(fn.Shape) < minHelperShape {
			continue
		}
		out = append(out, helper{
			Lang: "go", Ident: fn.Ident(), Name: fn.Name, Path: fn.File.Path, Line: fn.Line, Unit: fn.File.Dir, Scope: fn.File.Constraint,
			Params: fn.Params, Results: fn.Results, Tokens: fn.NameTokens, Shingles: fn.Shingles,
			Sig: fn.Signature(), Size: fn.Stmts, Flags: fn.Flags,
		})
	}
	return out
}

func rustHelpers(prog *rustProgram) []helper {
	var out []helper
	for _, fn := range prog.Fns {
		if fn.Impl != "" || fn.Name == "main" {
			continue
		}
		if len(fn.Body) == 0 || len(fn.Body) > maxRustHelperToks || fn.EndLine-fn.Line > maxHelperLines || len(fn.Shape) < minHelperShape {
			continue
		}
		results := []string{fn.Ret}
		out = append(out, helper{
			Lang: "rust", Ident: fn.Ident(), Name: fn.Name, Path: fn.File.Path, Line: fn.Line, Unit: fn.File.Module,
			Params: fn.Params, Results: results, Tokens: fn.NameTokens, Shingles: fn.Shingles,
			Sig: fn.Signature(), Size: len(fn.Body), Flags: fn.Flags,
		})
	}
	return out
}

type helperEdge struct {
	A, B                        int
	Name, Sig, Structure, Score float64
}

func scoreHelpers(a, b helper) helperEdge {
	e := helperEdge{
		Name:      nameSimilarity(a.Tokens, b.Tokens),
		Sig:       signatureSimilarity(a.Params, a.Results, b.Params, b.Results),
		Structure: jaccard(a.Shingles, b.Shingles),
	}
	e.Score = 0.35*e.Name + 0.25*e.Sig + 0.40*e.Structure
	return e
}

func qualifies(e helperEdge) bool {
	if e.Score >= 0.6 && e.Structure >= 0.45 {
		return true
	}
	return e.Name >= 0.67 && e.Sig >= 0.6 && e.Structure >= 0.25
}

func analyzeUtility(goProg *goProgram, rustProg *rustProgram) []Candidate {
	var cands []Candidate
	cands = append(cands, clusterHelpers(goHelpers(goProg), "internal/util")...)
	cands = append(cands, clusterHelpers(rustHelpers(rustProg), "helpers")...)
	return cands
}

func clusterHelpers(helpers []helper, sharedHint string) []Candidate {
	parent := make([]int, len(helpers))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	var edges []helperEdge
	for i := range helpers {
		for j := i + 1; j < len(helpers); j++ {
			if helpers[i].Path == helpers[j].Path || helpers[i].Scope != helpers[j].Scope {
				continue
			}
			e := scoreHelpers(helpers[i], helpers[j])
			if !qualifies(e) {
				continue
			}
			e.A, e.B = i, j
			edges = append(edges, e)
			parent[find(i)] = find(j)
		}
	}
	groups := map[int][]helperEdge{}
	for _, e := range edges {
		root := find(e.A)
		groups[root] = append(groups[root], e)
	}
	var cands []Candidate
	for _, group := range groups {
		cands = append(cands, helperCandidate(helpers, group, sharedHint))
	}
	return cands
}

func helperCandidate(helpers []helper, edges []helperEdge, sharedHint string) Candidate {
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Score != edges[j].Score {
			return edges[i].Score > edges[j].Score
		}
		return helpers[edges[i].A].Ident+helpers[edges[i].B].Ident < helpers[edges[j].A].Ident+helpers[edges[j].B].Ident
	})
	memberSet := map[int]bool{}
	sum := 0.0
	for _, e := range edges {
		memberSet[e.A] = true
		memberSet[e.B] = true
		sum += e.Score
	}
	members := make([]int, 0, len(memberSet))
	for m := range memberSet {
		members = append(members, m)
	}
	sort.Slice(members, func(i, j int) bool {
		a, b := helpers[members[i]], helpers[members[j]]
		if a.Ident != b.Ident {
			return a.Ident < b.Ident
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Scope != b.Scope {
			return a.Scope < b.Scope
		}
		return a.Line < b.Line
	})

	units := map[string]bool{}
	idents := make([]string, 0, len(members))
	anchor := ""
	shared := false
	flagSets := map[string][]string{}
	for _, m := range members {
		h := helpers[m]
		units[h.Unit] = true
		idents = append(idents, h.Ident+"@"+h.Path+"@"+h.Scope)
		norm := strings.Join(h.Tokens, "-")
		if anchor == "" || norm < anchor {
			anchor = norm
		}
		if strings.Contains(h.Path, sharedHint) {
			shared = true
		}
		flagSets[strings.Join(h.Flags, ",")] = append(flagSets[strings.Join(h.Flags, ",")], h.Name)
	}
	avg := sum / float64(len(edges))
	score := avg * (1 + 0.3*math.Log2(float64(len(members))))
	if len(units) > 1 {
		score += 0.15
	}
	if shared {
		score += 0.1
	}
	lang := helpers[members[0]].Lang
	c := Candidate{
		Key:      fmt.Sprintf("utility:%s:%s:%s", lang, slug(anchor), shortHash(idents...)),
		Language: lang,
		Kind:     "helper-cluster",
		Score:    score,
		Summary:  fmt.Sprintf("%d similar small helpers across %d %s", len(members), len(units), unitWord(lang, len(units))),
		Metrics: map[string]float64{
			"members":        float64(len(members)),
			"units":          float64(len(units)),
			"avg_pair_score": avg,
			"pairs":          float64(len(edges)),
		},
	}
	for _, m := range members {
		h := helpers[m]
		c.Locations = append(c.Locations, Location{Path: h.Path, Line: h.Line, Symbol: h.Name})
	}
	for idx, e := range edges {
		if idx == 4 {
			break
		}
		c.Evidence = append(c.Evidence, fmt.Sprintf("pair `%s` ↔ `%s`: name=%.2f signature=%.2f structure=%.2f",
			helpers[e.A].Name, helpers[e.B].Name, e.Name, e.Sig, e.Structure))
	}
	for _, m := range members {
		h := helpers[m]
		c.Evidence = append(c.Evidence, fmt.Sprintf("`%s` signature `%s`, size %d, flags [%s]", h.Name, h.Sig, h.Size, strings.Join(h.Flags, ",")))
	}
	if shared {
		c.Evidence = append(c.Evidence, "at least one member already lives in a shared helper location ("+sharedHint+"); prefer reusing it")
	}
	if len(flagSets) > 1 {
		c.Cautions = append(c.Cautions, "members differ in behavioral flags (error/locking/concurrency/panic); verify whether the difference is intentional before consolidating")
	}
	return c
}

func unitWord(lang string, n int) string {
	word := "package"
	if lang == "rust" {
		word = "module"
	}
	if n != 1 {
		word += "s"
	}
	return word
}
