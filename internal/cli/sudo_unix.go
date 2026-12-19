//go:build !windows

package cli

import (
	"log/slog"
	"os"
	"os/user"
	"syscall"
)

func checkSudoSafety() {
	sudoUser := os.Getenv("SUDO_USER")
	if sudoUser == "" || syscall.Geteuid() != 0 {
		return
	}
	sudoUID := os.Getenv("SUDO_UID")
	if sudoUID == "" {
		return
	}
	u, err := user.LookupId(sudoUID)
	if err != nil {
		return
	}
	if os.Getenv("HOME") != u.HomeDir {
		slog.Warn("running cjv under sudo may install toolchains to root's home directory", "user", sudoUser)
	}
}
