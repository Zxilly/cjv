package dist

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/fsops"
	"github.com/Zxilly/cjv/internal/progress"
)

const maxProgressNameWidth = 48

// Preparation owns shared downloads and private scratch for one installation.
// Keep it open through publication: its lock excludes other installations and
// purges, while the separate home lock can be released during network work.
type Preparation struct {
	directory string
	lock      *os.File
	scratch   []string
	archives  map[string]bool // whether each owned download has a verified digest
	complete  bool
}

// BeginPreparation acquires the installation lock beside the downloads
// directory. A canceled wait leaves existing downloads and scratch untouched.
func BeginPreparation(ctx context.Context, downloadsDir string) (*Preparation, error) {
	if downloadsDir == "" {
		return nil, fmt.Errorf("downloads directory is empty")
	}
	directory, err := filepath.Abs(downloadsDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(directory), 0o755); err != nil {
		return nil, err
	}
	lock, err := fsops.LockFile(ctx, filepath.Join(filepath.Dir(directory), ".install.lock"))
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		_ = lock.Close() //nolint:errcheck // preserve the directory error
		return nil, err
	}
	return &Preparation{directory: directory, lock: lock, archives: make(map[string]bool)}, nil
}

// TempDir creates private scratch removed on Close regardless of the outcome.
func (p *Preparation) TempDir(pattern string) (string, error) {
	dir, err := os.MkdirTemp(p.directory, pattern)
	if err != nil {
		return "", err
	}
	p.scratch = append(p.scratch, dir)
	return dir, nil
}

// Download retains a verified archive for retries until the entire operation
// completes. Local user-supplied archives never enter this ownership set.
func (p *Preparation) Download(ctx context.Context, url, sha256, displayName string, sink progress.Sink) (string, error) {
	archive, err := downloadPersistent(ctx, filepath.Join(filepath.Dir(p.directory), "cache"), p.directory, url, sha256, displayName, sink)
	if err != nil {
		return "", err
	}
	p.archives[archive] = sha256 != ""
	return archive, nil
}

// RejectArchive propagates a preparation failure and discards an owned download
// without a digest so a corrected response at the same URL can be fetched next
// time. Local inputs and digest-verified downloads are retained, as are
// downloads whose preparation was only canceled.
func (p *Preparation) RejectArchive(archive string, cause error) error {
	verified, owned := p.archives[archive]
	if cause == nil || !owned || verified || errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		return cause
	}
	if err := CleanupDownload(archive); err != nil {
		return errors.Join(cause, fmt.Errorf("discard rejected download: %w", err))
	}
	delete(p.archives, archive)
	return cause
}

// Complete marks successful publication. Close will now discard the downloads;
// without Complete, verified archives and resumable partials remain for retry.
func (p *Preparation) Complete() { p.complete = true }

// Close removes private scratch and releases the installation lock last.
// It is safe to call more than once.
func (p *Preparation) Close() error {
	if p == nil || p.lock == nil {
		return nil
	}
	var errs []error
	for _, dir := range p.scratch {
		errs = append(errs, removeScratchDir(p.directory, dir))
	}
	if p.complete {
		for archive := range p.archives {
			errs = append(errs, CleanupDownload(archive))
		}
	}
	errs = append(errs, p.lock.Close())
	p.lock = nil
	return errors.Join(errs...)
}

func removeScratchDir(parent, dir string) error {
	if filepath.Dir(dir) != parent {
		return nil
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fsops.Retry(func() error {
			if rmErr := os.Remove(dir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
				return rmErr
			}
			return nil
		})
	}
	return fsops.RemoveAllRetry(dir)
}

func cacheKey(url, sha256Hex string) string {
	if sha256Hex != "" {
		return sha256Hex
	}
	h := sha256.Sum256([]byte(url))
	return hex.EncodeToString(h[:])
}

// DownloadCached stages url under cacheDir as a hash-keyed file and returns its
// path. displayName labels the transfer in progress events when non-empty.
func DownloadCached(ctx context.Context, url, sha256Hex, cacheDir, displayName string, sink progress.Sink) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sha256Hex = strings.ToLower(sha256Hex)
	if sha256Hex != "" {
		digest, err := hex.DecodeString(sha256Hex)
		if err != nil || len(digest) != sha256.Size {
			return "", fmt.Errorf("invalid SHA256 checksum %q", sha256Hex)
		}
	}
	key := cacheKey(url, sha256Hex)
	stagedPath := filepath.Join(cacheDir, key)
	if err := os.MkdirAll(cacheDir+".locks", 0o755); err != nil {
		return "", err
	}
	lock, err := fsops.LockFile(ctx, filepath.Join(cacheDir+".locks", key))
	if err != nil {
		return "", err
	}
	defer lock.Close() //nolint:errcheck

	if reused, err := tryReuseStaged(ctx, stagedPath, sha256Hex); err != nil {
		return "", err
	} else if reused {
		return stagedPath, nil
	}

	partialPath := stagedPath + ".partial"
	if sha256Hex != "" {
		if info, err := os.Lstat(partialPath); err == nil {
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("partial download %s is not a regular file", partialPath)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		if err := verifyStagedFileContext(ctx, partialPath, sha256Hex); err == nil {
			if err := fsops.RenameRetry(partialPath, stagedPath); err != nil {
				return "", err
			}
			return stagedPath, nil
		} else if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	if Offline(ctx) {
		return "", &cjverr.OfflineCacheMissError{Kind: "artifact", URL: redactURL(url)}
	}
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return "", err
	}
	if sha256Hex == "" {
		if err := removeLegacyPartial(partialPath); err != nil {
			return "", err
		}
		partialPath, err = newDownloadTempPath(stagedPath)
		if err != nil {
			return "", err
		}
	}

	err = retryTransfer(ctx, func() error {
		if sha256Hex == "" {
			if err := os.Truncate(partialPath, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
				return &nonRetriableError{err: err}
			}
		}
		return downloadOnce(ctx, url, partialPath, displayName, sha256Hex, progress.Or(sink))
	})
	if err == nil {
		if sha256Hex == "" {
			if err := verifyStagedFileContext(ctx, partialPath, sha256Hex); err != nil {
				cleanupDownloadTemp(partialPath)
				return "", fmt.Errorf("downloaded file is not a valid archive: %w", err)
			}
		}
		if err := fsops.RenameRetry(partialPath, stagedPath); err != nil {
			return "", fmt.Errorf("promote staged file %s: %w", stagedPath, err)
		}
		return stagedPath, nil
	}
	var permanent *nonRetriableError
	if sha256Hex == "" || errors.As(err, &permanent) {
		cleanupDownloadTemp(partialPath)
	}
	return "", err
}

func downloadDisplayName(rawURL, explicitName string) string {
	name := strings.TrimSpace(explicitName)
	if name == "" {
		if u, err := url.Parse(rawURL); err == nil {
			base := path.Base(u.Path)
			if base != "." && base != "/" {
				name = base
			}
		}
	}
	if name == "" {
		name = "download"
	}
	return fitProgressLabel(name)
}

func fitProgressLabel(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "download"
	}
	runes := []rune(name)
	if len(runes) <= maxProgressNameWidth {
		return name
	}
	return string(runes[:maxProgressNameWidth-3]) + "..."
}

func tryReuseStaged(ctx context.Context, stagedPath, sha256Hex string) (bool, error) {
	if _, err := os.Stat(stagedPath); err != nil {
		return false, nil
	}
	slog.Info("staged download already present", "path", stagedPath)
	verifyErr := verifyStagedFileContext(ctx, stagedPath, sha256Hex)
	if verifyErr == nil {
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	var mismatchErr *cjverr.ChecksumMismatchError
	if !errors.As(verifyErr, &mismatchErr) && sha256Hex != "" {
		return false, verifyErr
	}
	if mismatchErr != nil {
		slog.Warn("staged download checksum mismatch; redownloading", "path", stagedPath, "expected", mismatchErr.Expected, "actual", mismatchErr.Actual)
	} else {
		slog.Warn("staged download is invalid; redownloading", "path", stagedPath, "error", verifyErr)
	}
	if err := fsops.RemoveAllRetry(stagedPath); err != nil {
		return false, fmt.Errorf("remove corrupt staged file %s: %w", stagedPath, err)
	}
	return false, nil
}

func removeLegacyPartial(path string) error {
	if err := fsops.RemoveAllRetry(path); err != nil {
		return fmt.Errorf("remove stale partial download %s: %w", path, err)
	}
	return nil
}

func verifyChecksum(hasher hash.Hash, expected string) error {
	if expected == "" {
		return nil
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if actual != expected {
		return &cjverr.ChecksumMismatchError{Expected: expected, Actual: actual}
	}
	return nil
}

// CleanupDownload removes a staged download once its archive has been extracted.
func CleanupDownload(stagedPath string) error {
	return fsops.RemoveAllRetry(stagedPath)
}

// VerifyArchiveContext validates a local archive against sha256Hex when
// non-empty, or checks that it carries a recognized archive magic header while
// honoring cancellation.
func VerifyArchiveContext(ctx context.Context, path, sha256Hex string) error {
	return verifyStagedFileContext(ctx, path, strings.ToLower(sha256Hex))
}

func verifyStagedFileContext(ctx context.Context, path, sha256Hex string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if sha256Hex == "" {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if info.Size() == 0 {
			return fmt.Errorf("staged file %s is empty", path)
		}
		if err := verifyArchiveMagic(path); err != nil {
			return fmt.Errorf("staged file %s is not a valid archive: %w", path, err)
		}
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only

	hasher := sha256.New()
	if _, err := fsops.CopyContext(ctx, hasher, f); err != nil {
		return fmt.Errorf("hash staged file %s: %w", path, err)
	}
	return verifyChecksum(hasher, sha256Hex)
}

// DownloadFile downloads url to dest, optionally verifying the SHA256 checksum.
func DownloadFile(ctx context.Context, url, dest, sha256Hex string, sink progress.Sink) error {
	return retryTransfer(ctx, func() error {
		tmpPath, err := newDownloadTempPath(dest)
		if err != nil {
			return &nonRetriableError{err: err}
		}

		err = downloadOnce(ctx, url, tmpPath, filepath.Base(dest), sha256Hex, progress.Or(sink))
		if err == nil {
			err = promoteDownloadedFile(tmpPath, dest)
		}
		if err == nil {
			return nil
		}

		cleanupDownloadTemp(tmpPath)
		return err
	})
}

func newDownloadTempPath(dest string) (string, error) {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	f, err := os.CreateTemp(dir, "."+filepath.Base(dest)+".partial-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		return "", errors.Join(err, os.Remove(path))
	}
	return path, nil
}

func cleanupDownloadTemp(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("failed to clean up temporary file", "path", path, "error", err)
	}
}

func promoteDownloadedFile(tmpPath, dest string) error {
	if err := fsops.RenameRetry(tmpPath, dest); err != nil {
		return &nonRetriableError{err: fmt.Errorf("promote downloaded file to %s: %w", dest, err)}
	}
	return nil
}

func downloadOnce(ctx context.Context, url, tmpPath, displayName, sha256Hex string, sink progress.Sink) error {
	client := HTTPClient()
	displayName = downloadDisplayName(url, displayName)

	var existingSize int64
	if info, err := os.Stat(tmpPath); err == nil {
		existingSize = info.Size()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return &nonRetriableError{err: fmt.Errorf("create request: %w", err)}
	}

	if existingSize > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", existingSize))
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download request: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort cleanup

	var f *os.File
	resumed := false
	var rangeEnd, rangeTotal int64

	switch resp.StatusCode {
	case http.StatusPartialContent:
		if existingSize == 0 {
			return fmt.Errorf("unsolicited partial response for %s", redactURL(url))
		}
		rangeEnd, rangeTotal, err = parseContentRange(resp.Header.Get("Content-Range"), existingSize)
		if err != nil {
			cleanupDownloadTemp(tmpPath)
			return fmt.Errorf("invalid resume response for %s: %w", redactURL(url), err)
		}
		resumed = true
	case http.StatusOK:
		existingSize = 0
	case http.StatusRequestedRangeNotSatisfiable:
		cleanupDownloadTemp(tmpPath)
		if _, statErr := os.Stat(tmpPath); statErr == nil {
			return fmt.Errorf("cannot resume download: failed to remove stale partial file %s", tmpPath)
		}
		return fmt.Errorf("cannot resume download: server rejected range for %s", url)
	default:
		return transferResponseError(resp, url)
	}

	hasher := sha256.New()

	if resumed && sha256Hex != "" {
		existing, err := os.Open(tmpPath)
		if err != nil {
			return fmt.Errorf("open partial for hashing: %w", err)
		}
		if _, err := fsops.CopyContext(ctx, hasher, existing); err != nil {
			existing.Close() //nolint:errcheck
			return fmt.Errorf("hash existing partial: %w", err)
		}
		existing.Close() //nolint:errcheck
	}

	if resumed {
		f, err = os.OpenFile(tmpPath, os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return fmt.Errorf("open partial file for append: %w", err)
		}
	} else {
		f, err = os.Create(tmpPath)
		if err != nil {
			return fmt.Errorf("create temp file: %w", err)
		}
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	var totalSize int64 = -1
	if resp.ContentLength > 0 {
		totalSize = resp.ContentLength + existingSize
	}
	if resumed && rangeTotal >= 0 {
		totalSize = rangeTotal
	}
	sink.Report(progress.Event{Kind: progress.DownloadStarted, Subject: displayName, Bytes: existingSize, Total: totalSize})

	reader := io.TeeReader(&advancingReader{r: resp.Body, sink: sink}, hasher)
	written, err := fsops.CopyContext(ctx, f, reader)
	if err != nil {
		sink.Report(progress.Event{Kind: progress.DownloadFinished, Err: err})
		return fmt.Errorf("download write: %w", err)
	}
	if resumed {
		expected := rangeEnd - existingSize + 1
		if written > expected {
			closed = true
			_ = f.Close()
			cleanupDownloadTemp(tmpPath)
			err = fmt.Errorf("resume body exceeds Content-Range")
		} else if written < expected || rangeTotal >= 0 && existingSize+written < rangeTotal {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			sink.Report(progress.Event{Kind: progress.DownloadFinished, Err: err})
			return fmt.Errorf("incomplete resume response for %s: %w", redactURL(url), err)
		}
	}
	closed = true
	if closeErr := f.Close(); closeErr != nil {
		sink.Report(progress.Event{Kind: progress.DownloadFinished, Err: closeErr})
		return fmt.Errorf("close download file: %w", closeErr)
	}
	if err := verifyChecksum(hasher, sha256Hex); err != nil {
		sink.Report(progress.Event{Kind: progress.DownloadFinished, Err: err})
		return &nonRetriableError{err: err}
	}

	sink.Report(progress.Event{Kind: progress.DownloadFinished})
	return nil
}

type advancingReader struct {
	r    io.Reader
	sink progress.Sink
}

func (a *advancingReader) Read(p []byte) (int, error) {
	n, err := a.r.Read(p)
	if n > 0 {
		a.sink.Report(progress.Event{Kind: progress.DownloadAdvanced, Bytes: int64(n)})
	}
	return n, err
}

func parseContentRange(header string, expectedStart int64) (end, total int64, err error) {
	if header == "" {
		return 0, 0, fmt.Errorf("missing Content-Range header")
	}
	unit, spec, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(unit, "bytes") {
		return 0, 0, fmt.Errorf("invalid Content-Range header %q", header)
	}
	rangeSpec, totalText, ok := strings.Cut(spec, "/")
	if !ok {
		return 0, 0, fmt.Errorf("invalid Content-Range header %q", header)
	}
	startText, endText, ok := strings.Cut(rangeSpec, "-")
	if !ok || startText == "" || endText == "" {
		return 0, 0, fmt.Errorf("invalid Content-Range header %q", header)
	}
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid Content-Range start %q: %w", startText, err)
	}
	if start != expectedStart {
		return 0, 0, fmt.Errorf("Content-Range starts at %d, expected %d", start, expectedStart)
	}
	end, err = strconv.ParseInt(endText, 10, 64)
	if err != nil || end < start {
		return 0, 0, fmt.Errorf("invalid Content-Range end %q", endText)
	}
	total = -1
	if totalText != "*" {
		total, err = strconv.ParseInt(totalText, 10, 64)
		if err != nil || total <= end {
			return 0, 0, fmt.Errorf("invalid Content-Range total %q", totalText)
		}
	}
	return end, total, nil
}

func verifyArchiveMagic(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only

	var magic [4]byte
	n, err := f.Read(magic[:])
	if err != nil {
		return fmt.Errorf("read header: %w", err)
	}
	if n < 2 {
		return fmt.Errorf("file too small to be a valid archive")
	}

	if magic[0] == 0x50 && magic[1] == 0x4B && n >= 4 && magic[2] == 0x03 && magic[3] == 0x04 {
		return nil
	}
	if magic[0] == 0x1f && magic[1] == 0x8b {
		return nil
	}

	return fmt.Errorf("unrecognized archive header: %#x %#x", magic[0], magic[1])
}
