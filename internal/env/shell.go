package env

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ShellType represents a shell environment type.
type ShellType int

const (
	ShellPosix      ShellType = iota // bash, zsh, sh
	ShellFish                        // fish
	ShellPowerShell                  // powershell, pwsh
	ShellCmd                         // cmd.exe
)

func classifyShellName(name string) (ShellType, bool) {
	base := filepath.Base(name)
	if runtime.GOOS == "windows" {
		base = strings.TrimSuffix(strings.ToLower(base), ".exe")
	}

	switch base {
	case "bash", "zsh", "sh", "dash", "ksh", "mksh":
		return ShellPosix, true
	case "fish":
		return ShellFish, true
	case "powershell", "pwsh":
		return ShellPowerShell, true
	case "cmd":
		return ShellCmd, true
	default:
		return ShellPosix, false
	}
}

// DetectShell attempts to detect the shell type from the parent process.
// Falls back to DefaultShellType() if detection fails.
func DetectShell() (ShellType, bool) {
	ppid := os.Getppid()
	name, err := processName(ppid)
	if err != nil {
		return DefaultShellType(), false
	}
	return classifyShellName(name)
}

// ParseShellFlag parses the --shell flag value into a ShellType.
func ParseShellFlag(s string) (ShellType, error) {
	switch strings.ToLower(s) {
	case "bash", "zsh", "sh", "dash", "ksh", "mksh", "posix":
		return ShellPosix, nil
	case "fish":
		return ShellFish, nil
	case "powershell", "pwsh":
		return ShellPowerShell, nil
	case "cmd":
		return ShellCmd, nil
	default:
		return ShellPosix, fmt.Errorf("unknown shell type: %s (supported: bash, fish, powershell, cmd)", s)
	}
}

// DefaultShellType returns the default shell type for the current platform.
func DefaultShellType() ShellType {
	if runtime.GOOS == "windows" {
		return ShellPowerShell
	}
	return ShellPosix
}

type envDiff struct {
	Key   string
	Value string
	Unset bool
}

func computeEnvDiff(base, modified []string) []envDiff {
	baseMap := make(map[string]string, len(base))
	baseDisplayKeys := make(map[string]string, len(base))
	var baseOrder []string
	for _, e := range base {
		k, v, ok := strings.Cut(e, "=")
		if !ok || k == "" {
			continue
		}
		canonical := canonicalEnvKey(k)
		if _, exists := baseDisplayKeys[canonical]; !exists {
			baseDisplayKeys[canonical] = k
			baseOrder = append(baseOrder, canonical)
		}
		baseMap[canonical] = v
	}

	modPresent := make(map[string]bool, len(modified))
	var diffs []envDiff
	for _, e := range modified {
		k, v, ok := strings.Cut(e, "=")
		if !ok || k == "" {
			continue
		}
		canonical := canonicalEnvKey(k)
		modPresent[canonical] = true
		if oldVal, exists := baseMap[canonical]; exists && oldVal == v {
			continue
		}
		diffs = append(diffs, envDiff{Key: k, Value: v})
	}
	for _, canonical := range baseOrder {
		if !modPresent[canonical] {
			diffs = append(diffs, envDiff{Key: baseDisplayKeys[canonical], Unset: true})
		}
	}
	return diffs
}

func formatEnvDiff(diffs []envDiff, shell ShellType) string {
	var b strings.Builder
	for _, d := range diffs {
		if !isSafeShellEnvKey(d.Key) {
			continue
		}
		if d.Unset {
			switch shell {
			case ShellFish:
				fmt.Fprintf(&b, "set -e %s\n", d.Key)
			case ShellPowerShell:
				fmt.Fprintf(&b, "Remove-Item -Path Env:%s -ErrorAction SilentlyContinue\n", d.Key)
			case ShellCmd:
				fmt.Fprintf(&b, "set \"%s=\"\n", d.Key)
			default: // ShellPosix
				fmt.Fprintf(&b, "unset %s\n", d.Key)
			}
			continue
		}
		switch shell {
		case ShellFish:
			fmt.Fprintf(&b, "set -gx %s %s\n", d.Key, shellQuote(d.Value, shell))
		case ShellPowerShell:
			fmt.Fprintf(&b, "$env:%s = %s\n", d.Key, shellQuote(d.Value, shell))
		case ShellCmd:
			fmt.Fprintf(&b, "set \"%s=%s\"\n", d.Key, shellQuote(d.Value, shell))
		default: // ShellPosix
			fmt.Fprintf(&b, "export %s=%s\n", d.Key, shellQuote(d.Value, shell))
		}
	}
	return b.String()
}

func isSafeShellEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i, r := range key {
		if i == 0 {
			if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
				return false
			}
			continue
		}
		if r != '_' && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func shellQuote(value string, shell ShellType) string {
	switch shell {
	case ShellCmd:
		return batchLiteral(value)
	case ShellPowerShell:
		return powerShellSingleQuote(value)
	case ShellFish:
		escaped := strings.ReplaceAll(value, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		escaped = strings.ReplaceAll(escaped, `$`, `\$`)
		return `"` + escaped + `"`
	default: // ShellPosix
		escaped := strings.ReplaceAll(value, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		escaped = strings.ReplaceAll(escaped, `$`, `\$`)
		escaped = strings.ReplaceAll(escaped, "`", "\\`")
		return `"` + escaped + `"`
	}
}

func powerShellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func batchLiteral(value string) string {
	return strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(value)
}
