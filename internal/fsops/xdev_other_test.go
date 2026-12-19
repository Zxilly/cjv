//go:build !linux

package fsops

import "testing"

func crossDeviceDir(t *testing.T) string {
	t.Helper()
	t.Skip("no known second filesystem on this platform")
	return ""
}
