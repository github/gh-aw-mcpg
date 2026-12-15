package config

import (
	"encoding/base64"
	"strings"

	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logAuthorization = logger.ForFile()

// SplitAuthorizationHeader extracts the scheme and value from an authorization header.
func SplitAuthorizationHeader(name, header string) (scheme, value string, ok bool) {
	if !strings.EqualFold(name, "Authorization") && !strings.EqualFold(name, "Proxy-Authorization") {
		return "", "", false
	}
	fields := strings.Fields(header)
	if len(fields) != 2 {
		logAuthorization.Printf("Ignoring %s header: expected 2 fields, got %d", name, len(fields))
		return "", "", false
	}
	logAuthorization.Printf("Split %s header", name)
	return fields[0], fields[1], true
}

// DecodeBasicCredential decodes the value of a Basic authorization scheme.
func DecodeBasicCredential(scheme, value string) (string, bool) {
	if !strings.EqualFold(scheme, "Basic") {
		logAuthorization.Print("Skipping basic credential decode: non-Basic scheme")
		return "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		logAuthorization.Print("Failed to base64-decode basic credential")
		return "", false
	}
	return string(decoded), true
}
