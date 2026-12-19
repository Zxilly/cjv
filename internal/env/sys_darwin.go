//go:build darwin

package env

import (
	"fmt"
	"os/exec"
	"strings"
	"sync"
)

var (
	darwinSDKRootOnce  sync.Once
	darwinSDKRootValue string
	errDarwinSDKRoot   error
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

func queryDarwinSDKRoot() (string, error) {
	darwinSDKRootOnce.Do(func() {
		out, err := exec.Command("xcrun", "--sdk", "macosx", "--show-sdk-path").Output()
		if err != nil {
			errDarwinSDKRoot = err
			return
		}
		darwinSDKRootValue = strings.TrimSpace(string(out))
	})
	return darwinSDKRootValue, errDarwinSDKRoot
}

func applyPlatformVars(vars map[string]string, baseEnv []string) {
	current, _ := LookupValue(baseEnv, "SDKROOT")
	applyDarwinSDKRoot(vars, current, queryDarwinSDKRoot)
}
