package utils

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCounterKey(t *testing.T) {
	long := strings.Repeat("a", 64)
	for _, test := range []struct{ namespace, key, want, answer string }{
		{"example.com", "a_b-C.9", "K:example.com:a_b-C.9", ""},
		{"example.com", "/visits/", "K:example.com:visits", ""},
		{"visits", "", "K:default:visits", ""},
		{long, long, "K:" + long + ":" + long, ""},
		{"", "", "", ""},
		{"example.com", "a/b", "", "Route not found"},
		{"ab", "visits", "", "Invalid namespace: length must be"},
		{"abc", long + "a", "", "Invalid key: length must be"},
		{"abc", "a$c", "", "Invalid key: must match the pattern"},
		{"abc", "é.é", "", "Invalid key: must match the pattern"},
		{":HOST:", "visits", "", "Origin header is required if :HOST: is used"},
		{"abc", ":PATH:", "", "Invalid Referer header format"},
	} {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/", nil)
		c.Request.Header.Set("Referer", "ftp://example.com")
		c.Params = gin.Params{{Key: "namespace", Value: test.namespace}, {Key: "key", Value: test.key}}

		require.Equal(t, test.want, CounterKey(c), test)
		require.Contains(t, w.Body.String(), test.answer, test)
		require.Equal(t, test.answer == "", w.Body.Len() == 0, test)
	}
}

func TestReservedNameIsCutTo64Characters(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Request.Header.Set("Origin", "https://"+strings.Repeat("a", 90))
	require.Equal(t, "https://"+strings.Repeat("a", 56), resolve(c, ":HOST:"))
}

func TestRandomName(t *testing.T) {
	a, b := RandomName(16), RandomName(16)
	require.NoError(t, validate(a))
	require.Len(t, a, 16)
	require.NotEqual(t, a, b)
}
