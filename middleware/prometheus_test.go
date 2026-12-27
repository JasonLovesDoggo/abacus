package middleware

import (
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"pkg.jsn.cam/abacus/utils"
)

// Every series stays in memory forever, so nothing a client can choose may
// create a new one.
func TestPrometheusSeriesAreBounded(t *testing.T) {
	r := gin.New()
	r.Use(Prometheus())
	r.GET("/healthcheck", func(*gin.Context) {})
	r.GET("/stream/:namespace/*key", func(*gin.Context) {})

	r.GET("/hit/:namespace/:key", func(c *gin.Context) {
		status, _ := strconv.Atoi(c.Query("status"))
		c.Status(status)
	})

	for _, test := range []struct {
		name string
		want map[string]string // labels of the only series, if there is one
		send func(i string) (method, path string)
	}{
		{"any key", map[string]string{"method": "GET", "route": "/hit/:namespace/:key", "status": "2xx"},
			func(i string) (string, string) { return "GET", "/hit/ns/key" + i + "?status=200" }},
		{"any status in a class", map[string]string{"method": "GET", "route": "/hit/:namespace/:key", "status": "4xx"},
			func(i string) (string, string) { return "GET", "/hit/ns/key?status=4" + i }},
		{"any unknown path", map[string]string{"method": "GET", "route": "unmatched", "status": "4xx"},
			func(i string) (string, string) { return "GET", "/nope/" + i }},
		{"any method", map[string]string{"method": "other", "route": "unmatched", "status": "4xx"},
			func(i string) (string, string) { return "M" + i, "/hit/ns/key" }},
		{"health checks are left out", nil,
			func(string) (string, string) { return "GET", "/healthcheck" }},
		{"streams are left out", nil,
			func(i string) (string, string) { return "GET", "/stream/ns/key" + i }},
	} {
		t.Run(test.name, func(t *testing.T) {
			utils.HTTPRequestDuration.Reset()

			for i := 10; i < 60; i++ {
				method, path := test.send(strconv.Itoa(i))
				r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, path, nil))
			}

			registry := prometheus.NewRegistry()
			registry.MustRegister(utils.HTTPRequestDuration)

			metrics, err := registry.Gather()
			require.NoError(t, err)

			if test.want == nil {
				require.Empty(t, metrics)
				return
			}

			require.Len(t, metrics[0].Metric, 1)

			got := map[string]string{}
			for _, label := range metrics[0].Metric[0].Label {
				got[label.GetName()] = label.GetValue()
			}

			require.Equal(t, test.want, got)
			require.EqualValues(t, 50, metrics[0].Metric[0].Histogram.GetSampleCount())
		})
	}
}
