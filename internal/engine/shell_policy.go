package engine

import (
	"fmt"
	"sort"
	"strings"
)

// ValidateShellEnv checks per-profile shellEnv entries at config load.
func ValidateShellEnv(env map[string]string) error {
	for k, v := range env {
		if k == "" || strings.ContainsAny(k, "=\x00 \t\r\n") {
			return fmt.Errorf("config: shellEnv key %q must be a non-empty variable name without '=', whitespace or NUL", k)
		}
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("config: shellEnv value for %q must not contain NUL", k)
		}
	}
	return nil
}

func mergeShellEnv(defaults, overrides map[string]string) map[string]string {
	if len(defaults) == 0 {
		return overrides
	}
	merged := make(map[string]string, len(defaults)+len(overrides))
	for k, v := range defaults {
		merged[k] = v
	}
	for k, v := range overrides {
		merged[k] = v
	}
	return merged
}

// kernelEnvironment returns the extra KEY=value entries passed to a profile's
// Python kernel: configured ShellEnv first, followed by host KernelEnv so
// STEAD_HOME/STEAD_ROOT keep precedence.
func kernelEnvironment(cfg Config) []string {
	if len(cfg.ShellEnv) == 0 {
		return cfg.KernelEnv
	}
	keys := make([]string, 0, len(cfg.ShellEnv))
	for k := range cfg.ShellEnv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	env := make([]string, 0, len(cfg.ShellEnv)+len(cfg.KernelEnv))
	for _, k := range keys {
		env = append(env, k+"="+cfg.ShellEnv[k])
	}
	return append(env, cfg.KernelEnv...)
}
