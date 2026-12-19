//go:build !openharmony

// Package ohos prepares downloaded native payloads for OpenHarmony execution.
package ohos

import "context"

// PrepareTree is a no-op on non-OpenHarmony hosts.
func PrepareTree(context.Context, string) error { return nil }
