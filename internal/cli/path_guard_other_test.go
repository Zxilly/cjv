//go:build !windows

package cli

import "testing"

func runWithPathGuard(m *testing.M) int {
	return m.Run()
}
