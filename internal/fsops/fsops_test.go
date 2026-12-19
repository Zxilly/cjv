package fsops

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRetryDo(t *testing.T) {
	t.Run("succeeds immediately", func(t *testing.T) {
		attempts := 0
		err := retryDo(3, func(error) bool { return true }, func() error {
			attempts++
			return nil
		})
		assert.NoError(t, err)
		assert.Equal(t, 1, attempts)
	})

	t.Run("recovers from transient failure", func(t *testing.T) {
		attempts := 0
		err := retryDo(5, func(error) bool { return true }, func() error {
			attempts++
			if attempts < 3 {
				return errors.New("file locked")
			}
			return nil
		})
		assert.NoError(t, err)
		assert.Equal(t, 3, attempts)
	})

	t.Run("stops on permanent error", func(t *testing.T) {
		attempts := 0
		permErr := errors.New("file not found")
		err := retryDo(10, func(error) bool { return false }, func() error {
			attempts++
			return permErr
		})
		assert.ErrorIs(t, err, permErr)
		assert.Equal(t, 1, attempts)
	})

	t.Run("exhausts all attempts", func(t *testing.T) {
		attempts := 0
		err := retryDo(3, func(error) bool { return true }, func() error {
			attempts++
			return errors.New("still locked")
		})
		assert.Error(t, err)
		assert.Equal(t, 3, attempts)
	})
}

func TestLockFileSerializesAndSupportsCancellation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, err := LockFile(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close() })

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = LockFile(ctx, path)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	other, err := LockFile(t.Context(), filepath.Join(t.TempDir(), "lock"))
	require.NoError(t, err)
	require.NoError(t, other.Close())
	require.NoError(t, first.Close())

	next, err := LockFile(t.Context(), path)
	require.NoError(t, err)
	require.NoError(t, next.Close())
	require.FileExists(t, path)
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.toml")
	data := []byte("[toolchain]\nchannel = \"lts\"\n")

	require.NoError(t, WriteFileAtomic(path, data, 0o644))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, data, got)

	require.NoError(t, WriteFileAtomic(path, []byte("new content"), 0o644))
	got, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new content", string(got))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.Contains(e.Name(), ".partial-"), "temp file %q left behind", e.Name())
	}

	emptyPath := filepath.Join(dir, "empty.toml")
	require.NoError(t, WriteFileAtomic(emptyPath, []byte{}, 0o644))
	got, err = os.ReadFile(emptyPath)
	require.NoError(t, err)
	assert.Empty(t, got)
}

type cancelOnSecondRead struct {
	reader io.Reader
	cancel context.CancelFunc
	reads  int
}

func (r *cancelOnSecondRead) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 2 {
		r.cancel()
	}
	return r.reader.Read(p)
}

func TestAtomicCopyCancellationPreservesDestination(t *testing.T) {
	directory := t.TempDir()
	dest := filepath.Join(directory, "archive")
	require.NoError(t, os.WriteFile(dest, []byte("previous contents"), 0o600))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	src := &cancelOnSecondRead{reader: bytes.NewReader(make([]byte, 128<<10)), cancel: cancel}
	err := writeFileAtomicContext(ctx, dest, 0o600, src)
	require.ErrorIs(t, err, context.Canceled)
	require.GreaterOrEqual(t, src.reads, 2)
	data, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "previous contents", string(data))
	entries, err := os.ReadDir(directory)
	require.NoError(t, err)
	require.Len(t, entries, 1)
}

func TestCopyContextCancellationStopsHashing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	payload := make([]byte, 128<<10)
	src := &cancelOnSecondRead{reader: bytes.NewReader(payload), cancel: cancel}
	n, err := CopyContext(ctx, io.Discard, src)
	require.ErrorIs(t, err, context.Canceled)
	require.Positive(t, n)
	require.Less(t, n, int64(len(payload)))
}

func TestCopyFileAtomicContextPublishesCompleteFile(t *testing.T) {
	directory := t.TempDir()
	src, dest := filepath.Join(directory, "source"), filepath.Join(directory, "dest")
	require.NoError(t, os.WriteFile(src, []byte("complete contents"), 0o600))
	require.NoError(t, os.WriteFile(dest, []byte("previous contents"), 0o600))
	require.NoError(t, CopyFileAtomicContext(t.Context(), src, dest, 0o600))
	data, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, "complete contents", string(data))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, CopyFileAtomicContext(ctx, src, dest, 0o600), context.Canceled)
	entries, err := os.ReadDir(directory)
	require.NoError(t, err)
	require.Len(t, entries, 2)
}
