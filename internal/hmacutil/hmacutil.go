// Package hmacutil provides HMAC-SHA256 signing and verification helpers.
package hmacutil

import (
	"crypto/hmac"
	"crypto/sha256"

	"github.com/github/gh-aw-mcpg/internal/logger"
)

var logHMACUtil = logger.ForFile()

// Sign returns the HMAC-SHA256 signature for message using key.
func Sign(key []byte, message string) []byte {
	return SignBytes(key, []byte(message))
}

// SignBytes returns the HMAC-SHA256 signature for message using key.
func SignBytes(key, message []byte) []byte {
	logHMACUtil.Printf("Signing message: keyLen=%d, messageLen=%d", len(key), len(message))
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(message)
	sum := mac.Sum(nil)
	logHMACUtil.Printf("Signature computed: sigLen=%d", len(sum))
	return sum
}

// Verify reports whether providedMAC is a valid HMAC-SHA256 signature for message using key.
func Verify(key []byte, message string, providedMAC []byte) bool {
	return VerifyBytes(key, []byte(message), providedMAC)
}

// VerifyBytes reports whether providedMAC is a valid HMAC-SHA256 signature for message using key.
func VerifyBytes(key, message, providedMAC []byte) bool {
	logHMACUtil.Printf("Verifying signature: keyLen=%d, messageLen=%d, providedMACLen=%d", len(key), len(message), len(providedMAC))
	valid := hmac.Equal(providedMAC, SignBytes(key, message))
	if valid {
		logHMACUtil.Print("Signature verification succeeded")
	} else {
		logHMACUtil.Print("Signature verification failed: MAC mismatch")
	}
	return valid
}
