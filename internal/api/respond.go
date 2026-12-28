// The envelope, and what each kind of error means to the caller.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
)

const (
	codeValidation   = "VALIDATION_ERROR"
	codeUnauthorized = "UNAUTHORIZED"
	codeForbidden    = "FORBIDDEN"
	codeNotFound     = "NOT_FOUND"
	codeConflict     = "CONFLICT"
	codeRateLimited  = "RATE_LIMITED"
	codeLookupFailed = "LOOKUP_FAILED"
	codeInternal     = "INTERNAL_ERROR"
)

// failure is an error with its place in the envelope.
type failure struct {
	status int
	body   Error
}

func (f *failure) Error() string { return f.body.Message }

func invalid(message string) error {
	return &failure{http.StatusBadRequest, Error{Code: codeValidation, Message: message}}
}

func notFound(message string) error {
	return &failure{http.StatusNotFound, Error{Code: codeNotFound, Message: message}}
}

func conflict(message string) error {
	return &failure{http.StatusConflict, Error{Code: codeConflict, Message: message}}
}

// asFailure finds the answer for any error. One it does not know is logged, and the caller only
// learns that something went wrong.
func asFailure(err error) *failure {
	var known *failure
	var refused *queue.Refusal
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &known):
		return known
	case errors.As(err, &refused):
		if refused.Known {
			return asFailure(conflict(refused.Text))
		}
		return asFailure(invalid(refused.Text))
	case errors.As(err, &tooLarge):
		return &failure{http.StatusRequestEntityTooLarge, Error{Code: codeValidation, Message: "That is too much to send at once."}}
	case errors.Is(err, store.ErrNotFound):
		return asFailure(notFound("That is not here any more. Reload the page."))
	case errors.Is(err, store.ErrDuplicate):
		return asFailure(conflict("Something with this name or folder already exists."))
	case errors.Is(err, store.ErrNoSession), errors.Is(err, store.ErrBadLogin):
		for _, sentence := range []error{store.ErrNoSession, store.ErrBadLogin} {
			if errors.Is(err, sentence) {
				return &failure{http.StatusUnauthorized, Error{Code: codeUnauthorized, Message: queue.Sentence(sentence)}}
			}
		}
	}
	for _, reason := range []error{store.ErrInUse, store.ErrStale, store.ErrDefaultLibrary, store.ErrJobOpen, store.ErrFiling,
		store.ErrAccountExists, filing.ErrFiled, updater.ErrPinned, updater.ErrNothingOlder,
		updater.ErrNotCurrent, updater.ErrBusy} {
		if errors.Is(err, reason) {
			return asFailure(conflict(queue.Sentence(reason)))
		}
	}
	if errors.Is(err, context.Canceled) { // nobody waits for the answer any more
		return &failure{http.StatusServiceUnavailable, Error{Code: codeInternal, Message: "The request was given up."}}
	}
	slog.Error("answering a request", "error", err)
	return &failure{http.StatusInternalServerError, Error{Code: codeInternal,
		Message: "Something went wrong inside dlish. Its log says what."}}
}

func writeError(w http.ResponseWriter, err error) {
	failed := asFailure(err)
	writeJSON(w, failed.status, map[string]any{"error": failed.body})
}

// page is an answer with "meta" beside "data".
type page struct {
	data any
	meta Meta
}

func writeData(w http.ResponseWriter, data any) {
	if paged, ok := data.(page); ok {
		writeJSON(w, http.StatusOK, map[string]any{"data": paged.data, "meta": paged.meta})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		slog.Error("encoding an answer", "error", err)
		status, encoded = http.StatusInternalServerError, []byte(`{"error":{"code":"INTERNAL_ERROR","message":"Something went wrong inside dlish."}}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(encoded) // the caller has gone, and there is nobody to tell
}

// ---- Reading requests ----

func decode[T any](r *http.Request) (T, error) {
	var body T
	decoder := json.NewDecoder(r.Body)
	err := decoder.Decode(&body)
	if err == nil {
		if _, err = decoder.Token(); errors.Is(err, io.EOF) {
			return body, nil
		}
		err = errors.New("more than one value")
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return body, err
	}
	return body, invalid(fmt.Sprintf("dlish could not read this request: %v.", err))
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, notFound("dlish has no such address.")
	}
	return id, nil
}

// orEmpty keeps lists from being null in JSON.
func orEmpty[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}
