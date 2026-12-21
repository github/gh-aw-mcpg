package difc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseArrayIndex(t *testing.T) {
	for _, segment := range []string{"1", "01", "+1"} {
		index, err := parseArrayIndex(segment, 2)
		require.NoError(t, err)
		assert.Equal(t, 1, index)
	}

	for _, segment := range []string{"", "x", "-1", "2", "9223372036854775808"} {
		_, err := parseArrayIndex(segment, 2)
		assert.EqualError(t, err, `invalid array index "`+segment+`"`)
	}
}

func TestCanonicalJSONPointer(t *testing.T) {
	tests := []struct {
		name      string
		path      string
		canonical string
	}{
		{name: "empty", path: "", canonical: ""},
		{name: "slash has no segments", path: "/", canonical: ""},
		{name: "plain", path: "/items/0", canonical: "/items/0"},
		{name: "relative", path: "items/0", canonical: "/items/0"},
		{name: "escaped slash and tilde", path: "/a~1b~0c/0", canonical: "/a~1b~0c/0"},
		{name: "escape-like text", path: "/~01", canonical: "/~01"},
		{name: "unknown escape", path: "/a~2b", canonical: "/a~02b"},
		{name: "bare tilde", path: "/a~", canonical: "/a~0"},
		{name: "empty first token", path: "//a", canonical: "//a"},
		{name: "empty middle token", path: "/a//b", canonical: "/a//b"},
		{name: "empty final token", path: "/a/", canonical: "/a/"},
		{name: "Unicode", path: "/café~1🌍", canonical: "/café~1🌍"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			canonical := canonicalJSONPointer(tt.path)
			assert.Equal(t, tt.canonical, canonical)
			assert.Equal(t, canonical, canonicalJSONPointer(canonical), "canonicalization must be idempotent")
		})
	}
}

func TestEscapeJSONPointerToken(t *testing.T) {
	tests := []struct {
		name    string
		token   string
		escaped string
	}{
		{name: "empty", token: "", escaped: ""},
		{name: "plain", token: "items", escaped: "items"},
		{name: "tilde", token: "~", escaped: "~0"},
		{name: "slash", token: "/", escaped: "~1"},
		{name: "mixed escapes", token: "~/~1", escaped: "~0~1~01"},
		{name: "escape-like text", token: "~01", escaped: "~001"},
		{name: "Unicode", token: "café/🌍", escaped: "café~1🌍"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			escaped := escapeJSONPointerToken(tt.token)
			assert.Equal(t, tt.escaped, escaped)
			assert.Equal(t, []string{"items", tt.token}, splitJSONPointer("/items/"+escaped))
		})
	}
}
