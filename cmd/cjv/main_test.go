package main

import (
	"context"
	"log/slog"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMainHelpReturnsNormally(t *testing.T) {
	oldArgs := os.Args
	os.Args = []string{"cjv", "--help"}
	t.Cleanup(func() { os.Args = oldArgs })

	require.NotPanics(t, main)
}

func TestIsInitInvocation(t *testing.T) {
	assert.True(t, isInitInvocation("cjv-init"))
	assert.True(t, isInitInvocation("cjv-init(1)"))
	assert.True(t, isInitInvocation("cjv-init-2"))
	assert.True(t, isInitInvocation("cjv-setup"))
	assert.False(t, isInitInvocation("cjv"))
	assert.False(t, isInitInvocation("cjv-mirror"))
	assert.False(t, isInitInvocation("cjc"))
}

func TestInitLoggingLevels(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })

	t.Setenv("CJV_LOG", "")
	initLogging()
	assert.True(t, slog.Default().Enabled(context.Background(), slog.LevelWarn))
	assert.False(t, slog.Default().Enabled(context.Background(), slog.LevelInfo))

	t.Setenv("CJV_LOG", "debug")
	initLogging()
	assert.True(t, slog.Default().Enabled(context.Background(), slog.LevelDebug))

	t.Setenv("CJV_LOG", "invalid")
	initLogging()
	assert.True(t, slog.Default().Enabled(context.Background(), slog.LevelWarn))
}
