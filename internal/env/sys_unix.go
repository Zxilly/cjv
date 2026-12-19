//go:build !windows && !darwin

package env

import (
	"fmt"
	"os/exec"
	"strings"
)

func processName(pid int) (string, error) {
	out, err := exec.Command("ps", "-p", fmt.Sprintf("%d", pid), "-o", "comm=").Output()
	if err != nil {
		return "", err
	}
	name := strings.TrimSpace(string(out))
	if name == "" {
		return "", fmt.Errorf("empty process name for pid %d", pid)
	}
	return name, nil
}

func applyPlatformVars(_ map[string]string, _ []string) {}
