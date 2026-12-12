package main

import (
	"bufio"
	"bytes"
	"go/build/constraint"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// skippedDirs are never treated as production source.
var skippedDirs = map[string]bool{
	"vendor":       true,
	"node_modules": true,
	"testdata":     true,
	"target":       true,
	"docs":         true,
}

// skippedRootDirs are repository-relative directories that contain tests or
// tooling rather than production code.
var skippedRootDirs = []string{
	"test/",
	"tools/",
	"internal/testutil/",
}

var generatedGoPattern = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.$`)

// Inventory lists production sources and what was excluded.
type Inventory struct {
	GoFiles       []string            `json:"go_files"`
	RustFiles     []string            `json:"rust_files"`
	Excluded      map[string][]string `json:"excluded"`
	BuildTags     []string            `json:"go_build_tags"`
	CargoFeatures []string            `json:"cargo_features"`
}

func (inv *Inventory) exclude(reason, path string) {
	inv.Excluded[reason] = append(inv.Excluded[reason], path)
}

// discover walks root and classifies Go and Rust files.
func discover(root string) (*Inventory, error) {
	inv := &Inventory{Excluded: map[string][]string{}}
	tags := map[string]bool{}
	features := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			if skippedDirs[d.Name()] || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			for _, prefix := range skippedRootDirs {
				if rel+"/" == prefix {
					return filepath.SkipDir
				}
			}
			return nil
		}
		switch {
		case strings.HasSuffix(rel, ".go"):
			return classifyGo(inv, root, rel, tags)
		case strings.HasSuffix(rel, ".rs"):
			return classifyRust(inv, root, rel)
		case d.Name() == "Cargo.toml":
			return collectCargoFeatures(path, features)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(inv.GoFiles)
	sort.Strings(inv.RustFiles)
	for reason := range inv.Excluded {
		sort.Strings(inv.Excluded[reason])
	}
	inv.BuildTags = sortedKeys(tags)
	inv.CargoFeatures = sortedKeys(features)
	return inv, nil
}

func classifyGo(inv *Inventory, root, rel string, tags map[string]bool) error {
	if strings.HasSuffix(rel, "_test.go") {
		inv.exclude("test", rel)
		return nil
	}
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return err
	}
	header := goHeader(data)
	for _, line := range header {
		if generatedGoPattern.MatchString(line) {
			inv.exclude("generated", rel)
			return nil
		}
	}
	if expr := goBuildConstraint(header); expr != nil {
		var names []string
		collectTags(expr, &names)
		for _, name := range names {
			if name == "tools" || name == "ignore" {
				inv.exclude("tooling-build-tag", rel)
				return nil
			}
		}
		for _, name := range names {
			tags[name] = true
		}
	}
	inv.GoFiles = append(inv.GoFiles, rel)
	return nil
}

func classifyRust(inv *Inventory, root, rel string) error {
	parts := strings.Split(rel, "/")
	for _, part := range parts[:len(parts)-1] {
		if part == "tests" || part == "benches" || part == "examples" {
			inv.exclude("test", rel)
			return nil
		}
	}
	if parts[len(parts)-1] == "build.rs" {
		inv.exclude("build-script", rel)
		return nil
	}
	data, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		return err
	}
	if len(data) > 1024 {
		data = data[:1024]
	}
	if bytes.Contains(data, []byte("@generated")) {
		inv.exclude("generated", rel)
		return nil
	}
	inv.RustFiles = append(inv.RustFiles, rel)
	return nil
}

// goHeader returns the trimmed lines that precede the package clause.
func goHeader(data []byte) []string {
	var lines []string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "package ") {
			break
		}
		lines = append(lines, line)
	}
	return lines
}

func goBuildConstraint(header []string) constraint.Expr {
	for _, line := range header {
		if constraint.IsGoBuild(line) {
			if expr, err := constraint.Parse(line); err == nil {
				return expr
			}
		}
	}
	return nil
}

func collectTags(expr constraint.Expr, out *[]string) {
	switch e := expr.(type) {
	case *constraint.TagExpr:
		*out = append(*out, e.Tag)
	case *constraint.NotExpr:
		collectTags(e.X, out)
	case *constraint.AndExpr:
		collectTags(e.X, out)
		collectTags(e.Y, out)
	case *constraint.OrExpr:
		collectTags(e.X, out)
		collectTags(e.Y, out)
	}
}

func collectCargoFeatures(path string, features map[string]bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	inFeatures := false
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inFeatures = trimmed == "[features]"
			continue
		}
		if !inFeatures || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if name, _, ok := strings.Cut(trimmed, "="); ok {
			features[strings.TrimSpace(name)] = true
		}
	}
	return nil
}

func sortedKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
