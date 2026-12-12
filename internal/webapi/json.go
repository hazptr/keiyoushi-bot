package webapi

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Encoding rules (ADR 0006 §2): responses are encoded with encoding/json/v2's defaults, which
// write a nil slice as [] and a nil map as {}, so the generated TypeScript declares arrays and
// maps as non-null; requests are decoded refusing unknown members (and, by v2's defaults,
// duplicate names and case-insensitive matches).

// marshal encodes v by the API's rules.
func marshal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode response: %w", err)
	}
	return b, nil
}

// WriteJSON encodes v and writes it with status. Nothing is written if v doesn't encode.
func WriteJSON(w http.ResponseWriter, status int, v any) error {
	b, err := marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(b); err != nil {
		return fmt.Errorf("write response: %w", err)
	}
	return nil
}

// Decode reads one JSON value from body into v, refusing unknown members, trailing data and a
// top-level null (which would leave v at its zero value as if a body had been sent). A failure
// is an *Error the client sees: 413 too_large past the body limit (http.MaxBytesReader), else 400
// bad_request naming where the value went wrong.
func Decode(body io.Reader, v any) error {
	b, err := io.ReadAll(body)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return &Error{Status: http.StatusRequestEntityTooLarge, Code: CodeTooLarge, Msg: "Request body too large."}
	}
	if err != nil {
		return &Error{Status: http.StatusBadRequest, Code: CodeBadRequest, Msg: "Request body unreadable."}
	}
	if string(bytes.TrimSpace(b)) == "null" {
		return &Error{Status: http.StatusBadRequest, Code: CodeBadRequest, Msg: "Request body is null."}
	}
	if err := json.Unmarshal(b, v, json.RejectUnknownMembers(true)); err != nil {
		return &Error{Status: http.StatusBadRequest, Code: CodeBadRequest, Msg: decodeMessage(err)}
	}
	return nil
}

// decodeMessage words a decoding failure without Go type names.
func decodeMessage(err error) string {
	var se *json.SemanticError
	if errors.As(err, &se) {
		at := string(se.JSONPointer)
		if at == "" {
			at = "/"
		}
		if errors.Is(err, json.ErrUnknownName) {
			return "Unknown field: " + at + "."
		}
		return "Wrong value at " + at + "."
	}
	var syn *jsontext.SyntacticError
	if errors.As(err, &syn) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return "Request body is not valid JSON."
	}
	return "Request body unreadable."
}
