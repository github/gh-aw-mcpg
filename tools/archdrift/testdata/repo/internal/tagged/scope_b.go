//go:build fixture_b

package tagged

func prefixValueExists(items []string, value string) bool {
	for _, item := range items {
		if len(item) >= len(value) && item[:len(value)] == value {
			return true
		}
	}
	return false
}
