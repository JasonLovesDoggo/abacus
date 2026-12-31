package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
)

// These used to answer twice: the real error, then "This entry is genuine",
// giving a body with two JSON objects in it.
func TestOwnerRoutesAnswerOnce(t *testing.T) {
	r := setupTestRouter()

	for path, code := range map[string]int{
		"/set/:HOST:/key?token=x&value=1":    http.StatusBadRequest,
		"/set/:HOST:/:PATH:?token=x&value=1": http.StatusBadRequest,
		"/delete/test/:PATH:?token=x":        http.StatusBadRequest,
		"/reset/test/a/b?token=x":            http.StatusNotFound,
		"/update//key?token=x&value=1":       http.StatusBadRequest,
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		assert.Equal(t, code, w.Code, path)
		assert.True(t, json.Valid(w.Body.Bytes()), "%s: %s", path, w.Body)
	}
}
