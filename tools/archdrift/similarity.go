package main

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strings"
)

func shingles(shape []string, n int) map[string]bool {
	set := map[string]bool{}
	if len(shape) < n {
		if len(shape) > 0 {
			set[strings.Join(shape, " ")] = true
		}
		return set
	}
	for i := 0; i+n <= len(shape); i++ {
		set[strings.Join(shape[i:i+n], " ")] = true
	}
	return set
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 && len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	return float64(inter) / float64(len(a)+len(b)-inter)
}

func tokenSet(tokens []string) map[string]bool {
	set := make(map[string]bool, len(tokens))
	for _, t := range tokens {
		set[t] = true
	}
	return set
}

// nameSimilarity compares normalized name tokens; reordered token sets
// (e.g. containsString / stringContains) score 1.
func nameSimilarity(a, b []string) float64 {
	return jaccard(tokenSet(a), tokenSet(b))
}

// signatureSimilarity is 1 for identical ordered parameter and result types,
// 0.6 when only parameter order differs, 0.4 for equal arity and results.
func signatureSimilarity(paramsA, resultsA, paramsB, resultsB []string) float64 {
	if strings.Join(resultsA, ",") != strings.Join(resultsB, ",") {
		return 0
	}
	if strings.Join(paramsA, ",") == strings.Join(paramsB, ",") {
		return 1
	}
	if len(paramsA) != len(paramsB) {
		return 0
	}
	sa := append([]string(nil), paramsA...)
	sb := append([]string(nil), paramsB...)
	sort.Strings(sa)
	sort.Strings(sb)
	if strings.Join(sa, ",") == strings.Join(sb, ",") {
		return 0.6
	}
	return 0.4
}

func shortHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])[:10]
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100
}

func slug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
