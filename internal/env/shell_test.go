package env

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClassifyShellName(t *testing.T) {
	tests := []struct {
		name     string
		expected ShellType
		ok       bool
	}{
		{"bash", ShellPosix, true},
		{"zsh", ShellPosix, true},
		{"sh", ShellPosix, true},
		{"mksh", ShellPosix, true},
		{"fish", ShellFish, true},
		{"powershell", ShellPowerShell, true},
		{"pwsh", ShellPowerShell, true},
		{"cmd", ShellCmd, true},
		{"unknown-shell", ShellPosix, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			shell, ok := classifyShellName(tt.name)
			assert.Equal(t, tt.expected, shell)
			assert.Equal(t, tt.ok, ok)
		})
	}

	if runtime.GOOS == "windows" {
		winTests := []struct {
			name     string
			expected ShellType
			ok       bool
		}{
			{"powershell.exe", ShellPowerShell, true},
			{"pwsh.exe", ShellPowerShell, true},
			{"cmd.exe", ShellCmd, true},
			{"explorer.exe", ShellPosix, false},
		}

		for _, tt := range winTests {
			t.Run(tt.name, func(t *testing.T) {
				shell, ok := classifyShellName(tt.name)
				assert.Equal(t, tt.expected, shell)
				assert.Equal(t, tt.ok, ok)
			})
		}
	}
}

func TestFormatEnvDiff_Posix(t *testing.T) {
	diff := []envDiff{
		{Key: "PATH", Value: "/new/path:/old/path"},
		{Key: "LD_LIBRARY_PATH", Value: "/sdk/lib"},
	}
	assert.Equal(t, "export PATH=\"/new/path:/old/path\"\nexport LD_LIBRARY_PATH=\"/sdk/lib\"\n", formatEnvDiff(diff, ShellPosix))
}

func TestFormatEnvDiff_Fish(t *testing.T) {
	diff := []envDiff{{Key: "PATH", Value: "/new/path:/old/path"}}
	assert.Equal(t, "set -gx PATH \"/new/path:/old/path\"\n", formatEnvDiff(diff, ShellFish))
}

func TestFormatEnvDiff_PowerShell(t *testing.T) {
	diff := []envDiff{{Key: "PATH", Value: "C:\\new;C:\\old"}}
	assert.Equal(t, "$env:PATH = 'C:\\new;C:\\old'\n", formatEnvDiff(diff, ShellPowerShell))
}

func TestFormatEnvDiff_Cmd(t *testing.T) {
	diff := []envDiff{{Key: "PATH", Value: "C:\\new;C:\\old"}}
	assert.Equal(t, "set \"PATH=C:\\new;C:\\old\"\n", formatEnvDiff(diff, ShellCmd))
}

func TestFormatEnvDiff_PosixEscaping(t *testing.T) {
	diff := []envDiff{{Key: "FOO", Value: `value with "quotes" and $dollar`}}
	assert.Equal(t, "export FOO=\"value with \\\"quotes\\\" and \\$dollar\"\n", formatEnvDiff(diff, ShellPosix))
}

func TestFormatEnvDiff_PowerShellEscaping(t *testing.T) {
	diff := []envDiff{{Key: "FOO", Value: `value with "quotes"`}}
	assert.Equal(t, "$env:FOO = 'value with \"quotes\"'\n", formatEnvDiff(diff, ShellPowerShell))
}

func TestFormatEnvDiff_EscapesShellExpansion(t *testing.T) {
	assert.Equal(t,
		"$env:FOO = '$(throw ''pwn'')'\n",
		formatEnvDiff([]envDiff{{Key: "FOO", Value: `$(throw 'pwn')`}}, ShellPowerShell),
	)
	assert.Equal(t,
		"set -gx FOO \"\\$HOME\"\n",
		formatEnvDiff([]envDiff{{Key: "FOO", Value: `$HOME`}}, ShellFish),
	)
	assert.Equal(t,
		"set \"FOO=%USERNAME%\"\n",
		formatEnvDiff([]envDiff{{Key: "FOO", Value: `%USERNAME%`}}, ShellCmd),
	)
	assert.Equal(t,
		"set \"FOO=A^B\"\n",
		formatEnvDiff([]envDiff{{Key: "FOO", Value: `A^B`}}, ShellCmd),
	)
	assert.Equal(t,
		"set \"FOO=C:\\Program Files\\Tool& echo injected\"\n",
		formatEnvDiff([]envDiff{{Key: "FOO", Value: `"C:\Program Files\Tool"& echo injected`}}, ShellCmd),
	)
	assert.Equal(t,
		"set \"FOO=good& echo injected\"\n",
		formatEnvDiff([]envDiff{{Key: "FOO", Value: `good& echo injected`}}, ShellCmd),
	)
}

func TestFormatEnvDiff_UnsetAcrossShells(t *testing.T) {
	diff := []envDiff{{Key: "CANGJIE_STDX_PATH_DYNAMIC", Unset: true}}
	assert.Equal(t, "unset CANGJIE_STDX_PATH_DYNAMIC\n", formatEnvDiff(diff, ShellPosix))
	assert.Equal(t, "set -e CANGJIE_STDX_PATH_DYNAMIC\n", formatEnvDiff(diff, ShellFish))
	assert.Equal(t, "Remove-Item -Path Env:CANGJIE_STDX_PATH_DYNAMIC -ErrorAction SilentlyContinue\n", formatEnvDiff(diff, ShellPowerShell))
	assert.Equal(t, "set \"CANGJIE_STDX_PATH_DYNAMIC=\"\n", formatEnvDiff(diff, ShellCmd))
}

func TestFormatEnvDiffSkipsUnsafeKeys(t *testing.T) {
	diff := []envDiff{
		{Key: "BAD; touch /tmp/pwn", Value: "x"},
		{Key: "SAFE_KEY", Value: "ok"},
	}

	assert.Equal(t, "export SAFE_KEY=\"ok\"\n", formatEnvDiff(diff, ShellPosix))
	assert.Equal(t, "set -gx SAFE_KEY \"ok\"\n", formatEnvDiff(diff, ShellFish))
	assert.Equal(t, "$env:SAFE_KEY = 'ok'\n", formatEnvDiff(diff, ShellPowerShell))
	assert.Equal(t, "set \"SAFE_KEY=ok\"\n", formatEnvDiff(diff, ShellCmd))
}

func TestComputeEnvDiff(t *testing.T) {
	base := []string{"PATH=/usr/bin", "HOME=/home/user", "UNCHANGED=same"}
	modified := []string{"PATH=/new:/usr/bin", "HOME=/home/user", "UNCHANGED=same", "NEW_VAR=hello"}
	diff := computeEnvDiff(base, modified)

	assert.Len(t, diff, 2)
	keys := make(map[string]string)
	for _, d := range diff {
		keys[d.Key] = d.Value
	}
	assert.Equal(t, "/new:/usr/bin", keys["PATH"])
	assert.Equal(t, "hello", keys["NEW_VAR"])

	removedDiff := computeEnvDiff([]string{"KEEP=1", "OLD_VAR=stale"}, []string{"KEEP=1"})
	assert.Equal(t, []envDiff{{Key: "OLD_VAR", Unset: true}}, removedDiff)
}

func TestParseShellFlagAndDefaultShellType(t *testing.T) {
	tests := map[string]ShellType{
		"bash":       ShellPosix,
		"zsh":        ShellPosix,
		"sh":         ShellPosix,
		"mksh":       ShellPosix,
		"dash":       ShellPosix,
		"ksh":        ShellPosix,
		"posix":      ShellPosix,
		"fish":       ShellFish,
		"powershell": ShellPowerShell,
		"pwsh":       ShellPowerShell,
		"cmd":        ShellCmd,
	}
	for input, want := range tests {
		got, err := ParseShellFlag(input)
		assert.NoError(t, err)
		assert.Equal(t, want, got)
	}

	_, err := ParseShellFlag("unknown")
	assert.Error(t, err)
	assert.Contains(t, []ShellType{ShellPosix, ShellPowerShell}, DefaultShellType())
}
