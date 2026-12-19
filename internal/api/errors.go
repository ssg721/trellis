package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"
)

func isNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// newError builds the one error body every endpoint uses.
func newError(code ErrorCode, message string, d []ErrorDetail) Error {
	var e Error
	if d == nil {
		d = []ErrorDetail{}
	}
	e.Error.Code, e.Error.Message, e.Error.Details = code, message, d
	return e
}

func writeError(w http.ResponseWriter, status int, code ErrorCode, message string, d []ErrorDetail) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(newError(code, message, d))
}

func internalError() Error {
	return newError(ErrorCodeINTERNAL, "unexpected error", nil)
}

// paramMessages says what a well-formed path parameter looks like.
var paramMessages = map[string]string{
	"id":      "must be a uuid",
	"version": "must be a whole number of at least 1",
	"name":    "must be lowercase letters, digits and '-'",
}

// paramErrorHandler answers a malformed path parameter, such as an id that
// isn't a uuid, with the spec's MalformedPath response.
func paramErrorHandler(log *slog.Logger) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		var pe *InvalidParamFormatError
		if errors.As(err, &pe) {
			writeError(w, http.StatusBadRequest, ErrorCodeINVALIDREQUEST, pe.ParamName+" is malformed",
				[]ErrorDetail{{Field: pe.ParamName, Message: paramMessages[pe.ParamName]}})
			return
		}
		log.Warn("bad request", "path", r.URL.Path, "err", err)
		writeError(w, http.StatusBadRequest, ErrorCodeINVALIDREQUEST, "malformed request", nil)
	}
}

// responseErrorHandler turns an error a handler returned into a 500.
// The error is logged, never shown: it may hold internal details.
func responseErrorHandler(log *slog.Logger) func(http.ResponseWriter, *http.Request, error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeError(w, http.StatusInternalServerError, ErrorCodeINTERNAL, "unexpected error", nil)
	}
}
