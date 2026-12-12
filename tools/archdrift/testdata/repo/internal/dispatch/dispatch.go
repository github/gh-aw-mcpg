package dispatch

import "fmt"

func handlerFor(name string) (string, error) {
	switch name {
	case "alpha":
		return "handle-alpha", nil
	case "beta":
		return "handle-beta", nil
	case "gamma":
		return "handle-gamma", nil
	case "delta":
		return "handle-delta", nil
	case "epsilon":
		return "handle-epsilon", nil
	case "zeta":
		return "handle-zeta", nil
	default:
		return "", fmt.Errorf("unknown handler %q", name)
	}
}

func small(name string) int {
	switch name {
	case "a":
		return 1
	case "b":
		return 2
	}
	return 0
}
