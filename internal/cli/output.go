package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Zxilly/cjv/internal/cjverr"
	"github.com/Zxilly/cjv/internal/progress"
)

// renderer owns the text/JSON output mode of one CLI invocation.
type renderer struct {
	json  bool
	quiet bool
}

func (r *renderer) setJSONMode(on bool) { r.json = on }

func (r *renderer) isJSON() bool { return r.json }

type textResult interface {
	Text() string
}

func (r *renderer) progress(out io.Writer) progress.Sink {
	return r.progressTo(out, os.Stderr)
}

func (r *renderer) progressTo(out, stderr io.Writer) progress.Sink {
	if r.json || r.quiet {
		return progress.Discard
	}
	return progress.NewText(out, stderr)
}

func (r *renderer) note(stderr io.Writer, msg string) {
	if r.json || r.quiet {
		return
	}
	_, _ = fmt.Fprintln(stderr, msg)
}

func (r *renderer) encodeJSON(w io.Writer, payload any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(payload)
}

// renderJSON emits payload in JSON mode and writes nothing in text mode (for
// commands whose text-mode output was already reported via progress events).
func (r *renderer) renderJSON(w io.Writer, payload any) error {
	if !r.json {
		return nil
	}
	return r.encodeJSON(w, payload)
}

func (r *renderer) renderText(w io.Writer, text string) error {
	if text == "" {
		return nil
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	_, err := io.WriteString(w, text)
	return err
}

func (r *renderer) renderTo(w io.Writer, res textResult) error {
	if r.json {
		return r.encodeJSON(w, res)
	}
	return r.renderText(w, res.Text())
}

// renderOutcome writes res for an operation that ended with err, then returns
// err. Text mode shows partial outcomes before the error; JSON mode renders res
// only when err is nil so the error envelope stays the sole JSON document.
func (r *renderer) renderOutcome(w io.Writer, res textResult, err error) error {
	if err != nil && r.json {
		return err
	}
	if renderErr := r.renderTo(w, res); renderErr != nil {
		return errors.Join(err, renderErr)
	}
	return err
}

// renderErrorTo writes err once: a JSON error envelope on stdout, or
// "cjv: <message>" on stderr. ExitCodeError is passed through silently.
func (r *renderer) renderErrorTo(stdout, stderr io.Writer, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*cjverr.ExitCodeError](err); ok {
		return err
	}
	if !r.json {
		_, _ = fmt.Fprintln(stderr, "cjv:", err)
		return err
	}
	envelope := struct {
		Error cjverr.ErrorInfo `json:"error"`
	}{Error: cjverr.Describe(err)}
	if encErr := r.encodeJSON(stdout, envelope); encErr != nil {
		_, _ = fmt.Fprintln(stderr, "cjv: failed to encode error envelope:", encErr)
	}
	return err
}
