package config

import (
	"encoding/base64"
	"strings"
)

// SplitAuthorizationHeader extracts the scheme and value from an authorization header.
func SplitAuthorizationHeader(name, header string) (scheme, value string, ok bool) {
	if !strings.EqualFold(name, "Authorization") && !strings.EqualFold(name, "Proxy-Authorization") {
		return "", "", false
	}
	fields := strings.Fields(header)
	if len(fields) != 2 {
		return "", "", false
	}
	return fields[0], fields[1], true
}

// DecodeBasicCredential decodes the value of a Basic authorization scheme.
func DecodeBasicCredential(scheme, value string) (string, bool) {
	if !strings.EqualFold(scheme, "Basic") {
		return "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return "", false
	}
	return string(decoded), true
}
