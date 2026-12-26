package utils

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
)

func renderBadge(t *testing.T, query string) []byte {
	t.Helper()
	c := &gin.Context{Request: httptest.NewRequest("GET", "/?"+query, nil)}
	svg, err := GenerateBadge(c, 1234567)
	if err != nil {
		t.Errorf("%s: %v", query, err)
	}
	return svg
}

// Badges with the same font share a generator, so this is mainly a test for the
// race detector.
func TestGenerateBadgeConcurrently(t *testing.T) {
	t.Chdir("..") // the fonts are found relative to the working directory

	queries := []string{"", "fontsize=NaN", "font=arial&style=plastic", "text=%C5%BElu%C5%A5&fontsize=12.5"}
	for i := range 50 { // more sizes than are cached
		queries = append(queries, fmt.Sprintf("fontsize=%d", 20+i))
	}
	want := make([][]byte, len(queries))
	for i, query := range queries {
		want[i] = renderBadge(t, query)
	}

	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 4 * len(queries) {
				i = (i + worker) % len(queries)
				if got := renderBadge(t, queries[i]); !bytes.Equal(got, want[i]) {
					t.Errorf("%s: got %s, want %s", queries[i], got, want[i])
				}
			}
		})
	}
	wg.Wait()
}

func TestGenerateBadgeRetainsLittleMemory(t *testing.T) {
	t.Chdir("..")

	heap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	renderBadge(t, "") // load the font
	before := heap()
	for i := range 200 {
		renderBadge(t, fmt.Sprintf("fontsize=11.%03d1", i))
		renderBadge(t, "fontsize=NaN")
	}
	if after := heap(); after > before+1<<20 {
		t.Errorf("200 font sizes and 200 times NaN retained %d KiB, want at most 1 MiB", (after-before)>>10)
	}
}
