package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/oapi-codegen/runtime"

	"github.com/miloradowicz/online-tv-menu/server/internal/adminapi"
)

// TestStrictJSON checks the codec the generated code reads requests with: names must be known, unique
// and exactly cased (api/admin.yaml, conventions).
func TestStrictJSON(t *testing.T) {
	var ok adminapi.FieldError
	if err := runtime.JSONUnmarshal([]byte(`{"field": "name", "code": "name.tooLong", "params": {"max": 100}}`), &ok); err != nil {
		t.Fatalf("a valid body was refused: %v", err)
	}
	for _, body := range []string{
		`{"field": "name", "code": "x", "colour": "red"}`, // unknown
		`{"field": "name", "Code": "x"}`,                  // wrongly cased
		`{"field": "name", "code": "x", "code": "y"}`,     // repeated
	} {
		var fe adminapi.FieldError
		if err := runtime.JSONUnmarshal([]byte(body), &fe); err == nil {
			t.Errorf("%s was accepted as %+v", body, fe)
		}
	}
	var buf bytes.Buffer
	if err := runtime.JSONUnmarshalRead(strings.NewReader(`{"code": "x", "extra": 1}`), &adminapi.Error{}); err == nil {
		t.Error("a streamed body with an unknown name was accepted")
	}
	if err := runtime.JSONMarshalWrite(&buf, adminapi.Error{Code: "x"}); err != nil || strings.TrimSpace(buf.String()) != `{"code":"x"}` {
		t.Errorf("streamed = %q, %v; want {\"code\":\"x\"}: empty params and fields left out", buf.String(), err)
	}
	if data, err := runtime.JSONMarshal(adminapi.Error{Code: "x"}); err != nil || string(data) != `{"code":"x"}` {
		t.Errorf("encoded = %q, %v; want {\"code\":\"x\"}", data, err)
	}
}

// errorOf returns the status and the error answer recorded in w.
func errorOf(t *testing.T, w *httptest.ResponseRecorder) (int, adminapi.Error) {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var e adminapi.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("error answer %q isn't an Error: %v", w.Body.String(), err)
	}
	if !e.Code.Valid() {
		t.Errorf("error code %q isn't listed in api/admin.yaml's ErrorCode", e.Code)
	}
	return w.Code, e
}

// TestBadRequest checks that a request the generated code can't read gets a code, never the decoder's
// text.
func TestBadRequest(t *testing.T) {
	var target adminapi.Error
	unknown := fmt.Errorf("can't decode JSON body: %w",
		runtime.JSONUnmarshal([]byte(`{"code": "x", "params": {}, "fields": [{"field": "a", "code": "b", "colour": 1}]}`), &target))
	tests := []struct {
		name string
		err  error
		want adminapi.Error
	}{
		{"an unknown name, nested", unknown, adminapi.Error{Code: adminapi.ErrorCodeRequestUnknownField, Params: map[string]any{"field": "fields.0.colour"}}},
		{"not JSON", errors.New("can't decode JSON body: invalid character"), adminapi.Error{Code: adminapi.ErrorCodeRequestMalformed}},
		{"a bad parameter", &adminapi.InvalidParamFormatError{ParamName: "page", Err: errors.New("x")}, adminapi.Error{Code: adminapi.ErrorCodeRequestMalformed}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			badRequest(w, httptest.NewRequest(http.MethodPost, "/api/x", nil), tt.err)
			status, got := errorOf(t, w)
			if status != http.StatusBadRequest || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("answer = %d %+v, want 400 %+v", status, got, tt.want)
			}
		})
	}
}

// TestInternalError checks that a fault answers 500 with a request ID and nothing about the fault, and
// that the log line carries the same ID and the fault.
func TestInternalError(t *testing.T) {
	var logged bytes.Buffer
	h := &adminHandlers{log: slog.New(slog.NewJSONHandler(&logged, nil))}
	w := httptest.NewRecorder()
	h.internalError(w, httptest.NewRequest(http.MethodGet, "/api/x", nil), errors.New("secret detail"))

	status, got := errorOf(t, w)
	id, _ := got.Params["requestId"].(string)
	if status != http.StatusInternalServerError || got.Code != adminapi.ErrorCodeInternal || id == "" || len(got.Params) != 1 {
		t.Fatalf("answer = %d %+v, want 500 internal with only a requestId", status, got)
	}
	if strings.Contains(w.Body.String(), "secret detail") {
		t.Errorf("the answer %s tells about the fault", w.Body.String())
	}
	var line map[string]any
	if err := json.Unmarshal(logged.Bytes(), &line); err != nil {
		t.Fatalf("log %q: %v", logged.String(), err)
	}
	if line["requestId"] != id || line["err"] != "secret detail" || line["level"] != "ERROR" {
		t.Errorf("log line %v, want ERROR with requestId %q and the fault", line, id)
	}
}
