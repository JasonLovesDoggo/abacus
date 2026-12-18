package middleware

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"pkg.jsn.cam/abacus/utils"
)

func TestStatsCountsRequestOnce(t *testing.T) {
	previousManager := utils.StatsManager
	previousTotal := atomic.SwapInt64(&utils.Total, 0)
	t.Cleanup(func() {
		utils.StatsManager = previousManager
		atomic.StoreInt64(&utils.Total, previousTotal)
	})
	// Keep this single request in memory without starting background flushes.
	utils.StatsManager = &utils.StatManager{}

	router := gin.New()
	router.Use(Stats())
	router.GET("/hit/:namespace/:key", func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/hit/test/key", nil))
	if w.Code != http.StatusNoContent {
		t.Fatalf("unexpected response status: %d", w.Code)
	}
	if got := atomic.LoadInt64(&utils.Total); got != 1 {
		t.Fatalf("total after one request = %d, want 1", got)
	}
}
