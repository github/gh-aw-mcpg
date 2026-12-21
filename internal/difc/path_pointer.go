package difc

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logPathPointer = logger.ForFile()

func escapeJSONPointerToken(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}

func canonicalJSONPointer(path string) string {
	canonical := ""
	for _, part := range splitJSONPointer(path) {
		canonical += "/" + escapeJSONPointerToken(part)
	}
	return canonical
}

func parseArrayIndex(segment string, length int) (int, error) {
	index, err := strconv.Atoi(segment)
	if err != nil || index < 0 || index >= length {
		return -1, fmt.Errorf("invalid array index %q", segment)
	}
	return index, nil
}

// splitJSONPointer splits a JSON Pointer path into segments
// Handles RFC 6901 escaping (~0 = ~, ~1 = /)
func splitJSONPointer(path string) []string {
	if path == "" || path == "/" {
		logPathPointer.Printf("Empty JSON pointer path, no segments: path=%q", path)
		return nil
	}

	// Remove leading slash
	path = strings.TrimPrefix(path, "/")

	parts := strings.Split(path, "/")
	logPathPointer.Printf("Splitting JSON pointer: segments=%d", len(parts))
	result := make([]string, len(parts))

	for i, part := range parts {
		// Unescape JSON Pointer special characters
		part = strings.ReplaceAll(part, "~1", "/")
		part = strings.ReplaceAll(part, "~0", "~")
		result[i] = part
	}

	return result
}
