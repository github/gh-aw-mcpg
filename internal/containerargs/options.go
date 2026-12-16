// Package containerargs parses Docker and Podman runtime options.
package containerargs

import "strings"

// RuntimeArgs returns the portion of a Docker-compatible command
// argument list preceding the image. It understands the runtime options used
// by gateway configuration; callers retain the original arguments if an image
// boundary cannot be derived.
func RuntimeArgs(args []string) ([]string, bool) {
	runIndex := -1
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.EqualFold(arg, "run") {
			runIndex = i
			break
		}
		option, _, attached := strings.Cut(arg, "=")
		if !attached && globalOptionTakesValue[option] {
			i++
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
		if strings.HasPrefix(arg, "-") {
			_, _, needsNext := ParseOption(arg)
			if needsNext {
				i++
			}
			continue
		}
		return args[:i], true
	}
	return nil, false
}

// ParseOption returns a long option or the first value-taking flag in a short
// cluster, its attached value, and whether it consumes the next argument.
func ParseOption(arg string) (option, value string, needsNext bool) {
	if strings.HasPrefix(arg, "--") {
		option, value, attached := strings.Cut(arg, "=")
		return option, value, !attached && (containerRunOptionTakesValue[option] || globalOptionTakesValue[option])
	}
	if !strings.HasPrefix(arg, "-") {
		return "", "", false
	}
	for i := 1; i < len(arg); i++ {
		option = "-" + arg[i:i+1]
		if containerRunOptionTakesValue[option] || globalOptionTakesValue[option] {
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
		option, value, needsNext := ParseOption(arg)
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
	"--add-host":                true,
	"--annotation":              true,
	"--arch":                    true,
	"--attach":                  true,
	"--authfile":                true,
	"--blkio-weight-device":     true,
	"--cgroup-conf":             true,
	"--cgroup-parent":           true,
	"--cgroups":                 true,
	"--config":                  true,
	"--conmon":                  true,
	"--connection":              true,
	"--context":                 true,
	"--cpu-rt-period":           true,
	"--cpu-rt-runtime":          true,
	"--cpu-count":               true,
	"--cpu-percent":             true,
	"--decryption-key":          true,
	"--detach-keys":             true,
	"--device-cgroup-rule":      true,
	"--device-read-bps":         true,
	"--device-read-iops":        true,
	"--device-write-bps":        true,
	"--device-write-iops":       true,
	"--dns-opt":                 true,
	"--env-merge":               true,
	"--gidmap":                  true,
	"--health-interval":         true,
	"--health-on-failure":       true,
	"--health-retries":          true,
	"--health-start-interval":   true,
	"--health-start-period":     true,
	"--health-startup-cmd":      true,
	"--health-startup-interval": true,
	"--health-startup-retries":  true,
	"--health-startup-success":  true,
	"--health-startup-timeout":  true,
	"--health-timeout":          true,
	"--host":                    true,
	"--init-path":               true,
	"--io-maxbandwidth":         true,
	"--io-maxiops":              true,
	"--ip":                      true,
	"--ip6":                     true,
	"--isolation":               true,
	"--kernel-memory":           true,
	"--link":                    true,
	"--link-local-ip":           true,
	"--log-level":               true,
	"--memory-swappiness":       true,
	"--net":                     true,
	"--network-alias":           true,
	"--os":                      true,
	"--passwd-entry":            true,
	"--personality":             true,
	"--pod":                     true,
	"--pod-id-file":             true,
	"--preserve-fd":             true,
	"--preserve-fds":            true,
	"--pull":                    true,
	"--requires":                true,
	"--sdnotify":                true,
	"--secret":                  true,
	"--stop-timeout":            true,
	"--subgidname":              true,
	"--subuidname":              true,
	"--timeout":                 true,
	"--tz":                      true,
	"--uidmap":                  true,
	"--umask":                   true,
	"--unsetenv":                true,
	"--variant":                 true,
	"--volume-driver":           true,
	"--blkio-weight":            true,
	"--cap-add":                 true,
	"--cap-drop":                true,
	"--cgroupns":                true,
	"--cidfile":                 true,
	"--cpu-period":              true,
	"--cpu-quota":               true,
	"--cpu-shares":              true,
	"--cpus":                    true,
	"--cpuset-cpus":             true,
	"--cpuset-mems":             true,
	"--device":                  true,
	"--dns":                     true,
	"--dns-option":              true,
	"--dns-search":              true,
	"--entrypoint":              true,
	"--env":                     true,
	"--env-file":                true,
	"--expose":                  true,
	"--gpus":                    true,
	"--group-add":               true,
	"--health-cmd":              true,
	"--hostname":                true,
	"--ipc":                     true,
	"--label":                   true,
	"--label-file":              true,
	"--log-driver":              true,
	"--log-opt":                 true,
	"--mac-address":             true,
	"--memory":                  true,
	"--memory-reservation":      true,
	"--memory-swap":             true,
	"--mount":                   true,
	"--name":                    true,
	"--network":                 true,
	"--oom-score-adj":           true,
	"--pid":                     true,
	"--pids-limit":              true,
	"--platform":                true,
	"--publish":                 true,
	"--restart":                 true,
	"--rootfs":                  true,
	"--runtime":                 true,
	"--security-opt":            true,
	"--shm-size":                true,
	"--stop-signal":             true,
	"--sysctl":                  true,
	"--tmpfs":                   true,
	"--ulimit":                  true,
	"--user":                    true,
	"--userns":                  true,
	"--uts":                     true,
	"--volume":                  true,
	"--volumes-from":            true,
	"--workdir":                 true,
	"-a":                        true,
	"-c":                        true,
	"-e":                        true,
	"-h":                        true,
	"-H":                        true,
	"-l":                        true,
	"-m":                        true,
	"-n":                        true,
	"-p":                        true,
	"-u":                        true,
	"-v":                        true,
	"-w":                        true,
}

var globalOptionTakesValue = map[string]bool{
	"--config": true, "--context": true, "--host": true, "--log-level": true,
	"--connection": true, "--identity": true, "--url": true, "--root": true,
	"--runroot": true, "--storage-driver": true, "--storage-opt": true,
	"--runtime": true, "--events-backend": true, "--tmpdir": true,
	"-c": true, "-H": true, "-l": true,
}
