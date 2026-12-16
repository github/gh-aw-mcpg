// Package containerargs parses Docker and Podman runtime options.
package containerargs

import "strings"

// RuntimeArgs returns the portion of a Docker-compatible command
// argument list preceding the image. It understands the runtime options used
// by gateway configuration; callers retain the original arguments if an image
// boundary cannot be derived.
func RuntimeArgs(args []string) ([]string, bool) {
	runIndex := -1
	for i, arg := range args {
		if strings.EqualFold(arg, "run") {
			runIndex = i
			break
		}
	}
	if runIndex == -1 {
		return nil, false
	}

	for i := runIndex + 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return args[:i+1], i+1 < len(args)
		}
		if strings.HasPrefix(arg, "--") {
			if !strings.Contains(arg, "=") && containerRunOptionTakesValue[arg] {
				i++
			}
			continue
		}
		if strings.HasPrefix(arg, "-") {
			_, _, needsNext := shortContainerOptionValue(arg)
			if needsNext {
				i++
			}
			continue
		}
		return args[:i], true
	}
	return nil, false
}

// shortContainerOptionValue finds the first value-taking flag in a short-option
// cluster. Everything after that flag is its value, not another option.
func shortContainerOptionValue(arg string) (option, value string, needsNext bool) {
	if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") {
		return "", "", false
	}
	for i := 1; i < len(arg); i++ {
		option = "-" + arg[i:i+1]
		if containerRunOptionTakesValue[option] {
			value = strings.TrimPrefix(arg[i+1:], "=")
			return option, value, i+1 == len(arg)
		}
	}
	return "", "", false
}

// WalkEnv visits raw environment assignments with their flag and value indexes
// (equal for attached values). It reports unbounded sources separately so callers
// need not read the host environment just to inspect arguments.
func WalkEnv(args []string, visit func(flag, index int, assignment string)) (file, host bool) {
	for i := 0; i < len(args); i++ {
		flag := i
		arg := args[i]
		if arg == "--" {
			break
		}
		option, value, attached := strings.Cut(arg, "=")
		needsNext := !attached && containerRunOptionTakesValue[option]
		if !strings.HasPrefix(arg, "--") {
			option, value, needsNext = shortContainerOptionValue(arg)
		}
		if needsNext && i+1 < len(args) {
			i++
			value = args[i]
		}
		switch option {
		case "--env-file":
			file = true
		case "--env-host":
			host = host || !strings.EqualFold(value, "false")
		case "--env", "-e":
			if !needsNext || flag != i {
				visit(flag, i, value)
			}
		}
	}
	return file, host
}

var containerRunOptionTakesValue = map[string]bool{
	"--add-host":           true,
	"--annotation":         true,
	"--attach":             true,
	"--blkio-weight":       true,
	"--cap-add":            true,
	"--cap-drop":           true,
	"--cgroup-parent":      true,
	"--cgroupns":           true,
	"--cidfile":            true,
	"--cpu-period":         true,
	"--cpu-quota":          true,
	"--cpu-shares":         true,
	"--cpus":               true,
	"--cpuset-cpus":        true,
	"--cpuset-mems":        true,
	"--detach-keys":        true,
	"--device":             true,
	"--dns":                true,
	"--dns-option":         true,
	"--dns-search":         true,
	"--entrypoint":         true,
	"--env":                true,
	"--env-file":           true,
	"--expose":             true,
	"--gpus":               true,
	"--group-add":          true,
	"--health-cmd":         true,
	"--hostname":           true,
	"--ipc":                true,
	"--label":              true,
	"--label-file":         true,
	"--log-driver":         true,
	"--log-opt":            true,
	"--mac-address":        true,
	"--memory":             true,
	"--memory-reservation": true,
	"--memory-swap":        true,
	"--mount":              true,
	"--name":               true,
	"--network":            true,
	"--oom-score-adj":      true,
	"--pid":                true,
	"--pids-limit":         true,
	"--platform":           true,
	"--publish":            true,
	"--restart":            true,
	"--rootfs":             true,
	"--runtime":            true,
	"--security-opt":       true,
	"--shm-size":           true,
	"--stop-signal":        true,
	"--stop-timeout":       true,
	"--sysctl":             true,
	"--tmpfs":              true,
	"--ulimit":             true,
	"--user":               true,
	"--userns":             true,
	"--uts":                true,
	"--volume":             true,
	"--volumes-from":       true,
	"--workdir":            true,
	"-a":                   true,
	"-c":                   true,
	"-e":                   true,
	"-h":                   true,
	"-l":                   true,
	"-m":                   true,
	"-n":                   true,
	"-p":                   true,
	"-u":                   true,
	"-v":                   true,
	"-w":                   true,
}
