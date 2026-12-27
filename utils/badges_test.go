package utils

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
)

const ascii = "%20%21%22%23%24%25%26%27%28%29%2A%2B%2C-.%2F0123456789%3A%3B%3C%3D%3E%3F%40ABCDEFGHIJKLMNOPQRSTUVWXYZ%5B%5C%5D%5E_%60abcdefghijklmnopqrstuvwxyz%7B%7C%7D~"

// badgeCases pins badges to the output of the html/template renderer that this
// package used up to commit 35e7066. This file also runs on that commit.
var badgeCases = []struct {
	query string
	count int64
	want  string // a file in testdata, or the start of the SHA-256
}{
	{"", 1234567, "flat.svg"},
	{"style=plastic&font=jetbrains-mono&text=%3Cb%3E+%26+%22c%22+%27d%27%2Be&bgcolor=%23F50&textcolor=000000&fontsize=14", -42, "plastic.svg"},
	{"font=verdana&style=flat&text=" + ascii, 0, "f53bba44d139"},
	{"font=verdana-bold&style=flat-square&text=" + ascii, 7, "18969373be2a"},
	{"font=verdana-bold-italic&style=plastic&text=" + ascii, 1234567, "fa7e04181749"},
	{"font=arial&style=flat&text=" + ascii, 9223372036854775807, "8b78908a005c"},
	{"font=arial-bold&style=flat-square&text=" + ascii, -9223372036854775808, "fa468e0a6a8e"},
	{"font=arial-italic&style=plastic&text=" + ascii, 0, "a063f4a4da98"},
	{"font=arial-bold-italic&style=flat&text=" + ascii, 7, "3bbaffcc3857"},
	{"font=courier-new&style=flat-square&text=" + ascii, 1234567, "07510d5b4c6d"},
	{"font=jetbrains-mono&style=plastic&text=" + ascii, 9223372036854775807, "53b8a10381bd"},
	{"style=flat&text=hits", 1, "3d41abdec8ff"},
	{"style=flat-square&text=hits", 1001, "8a20ca524cb2"},
	{"style=plastic&text=hits", 2001, "2cc7a819b7ba"},
	{"style=flat-simple&text=hits", 3001, "14654d8fe36f"},
	{"style=flat-square-simple&text=hits", 4001, "ebc53d6b40d6"},
	{"style=plastic-simple&text=hits", 5001, "57f73128c6b2"},
	{"style=flat&fontsize=13.37&text=", 0, "665aee537405"},
	{"style=flat-square&fontsize=13.37&text=", -1, "eb6fe6800e0c"},
	{"style=plastic&fontsize=13.37&text=", -2, "0a47cbf5b1a6"},
	{"style=flat-simple&fontsize=13.37&text=", -3, "ccabbb064122"},
	{"style=flat-square-simple&fontsize=13.37&text=", -4, "0595f09d18d9"},
	{"style=plastic-simple&fontsize=13.37&text=", -5, "92c0226eda5e"},
	{"text=%C5%BElu%C5%A5ou%C4%8Dk%C3%BD%20%D0%9F%D1%80%D0%B8%D0%B2%D0%B5%D1%82", 1, "a79c0f092426"},
	{"font=arial&text=%E8%A8%AA%E5%95%8F%20%F0%9F%91%8B%20%C3%A9%E2%80%AE", 1, "7601160d8e98"},
	{"text=bad%FF%C3utf8%00%09%0A&style=flat-square", 1, "d9647dc0b33f"},
	{"text=%7B%7B.Color%7D%7D+%26amp%3B+%3C%2Ftext%3E%3Cscript%3E", 1, "463d4ab18b2c"},
	{"text=" + strings.Repeat("long+text+", 30), 1, "5df0f8061f41"},
	{"fontsize=3&text=counter", 42, "3493933b6efb"},
	{"fontsize=3.01&text=counter", 42, "2b09a4978abe"},
	{"fontsize=7.3&text=counter", 42, "0c72b1ea66f2"},
	{"fontsize=11.3&text=counter", 42, "590be70e8ac4"},
	{"fontsize=13.333333333333334&text=counter", 42, "6bf794b1f029"},
	{"fontsize=48.1&text=counter", 42, "b17752ad0a37"},
	{"fontsize=1000000", 42, "d22396052c66"},
	{"fontsize=0x1p4&text=counter", 42, "df4cd080591f"},
	{"fontsize=NaN&text=counter", 42, "93cd612d3942"},
	{"fontsize=-5&text=counter", 42, "3493933b6efb"},
	{"fontsize=abc&text=counter", 42, "3493933b6efb"},
	{"font=courier-new&fontsize=5&text=M", 1, "79631cb1b7b6"}, // the font hinter panics
	{"font=courier-new&fontsize=5&text=counter", 1, "4da9450e32d5"},
	{"font=courier-new&fontsize=5&text=M&style=flat-simple", 1, "55554b24a813"},
	{"style=Plastic-SIMPLE&font=VERDANA", 1, "10b9a80c41f8"},
	{"style=nope&font=nope", 1, "5e12870794b6"},
	{"style=nope-simple", 1, "45be0c49611d"},
}

func TestBadgeOutput(t *testing.T) {
	t.Chdir("..") // the fonts are found relative to the working directory

	for _, test := range badgeCases {
		svg := func() (svg []byte) {
			defer func() {
				if recover() != nil {
					svg = []byte("panic")
				}
			}()
			return renderBadge(t, test.query, test.count)
		}()
		got := fmt.Sprintf("%.6x", sha256.Sum256(svg))

		if strings.HasSuffix(test.want, ".svg") {
			file, err := os.ReadFile("utils/testdata/" + test.want)
			if err != nil {
				t.Fatal(err)
			}

			test.want = fmt.Sprintf("%.6x", sha256.Sum256(file))
		}

		if got != test.want {
			t.Errorf("{%q, %d, %q}, want %s:\n%s", test.query, test.count, got, test.want, svg)
		}
	}
}

func renderBadge(t *testing.T, query string, count int64) []byte {
	t.Helper()

	c := &gin.Context{Request: httptest.NewRequest("GET", "/?"+query, nil)}
	svg, err := GenerateBadge(c, count)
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

	// At this size a character's width depends on its place in the text.
	queries = append(queries, "font=arial-bold&fontsize=1e8")
	for i := range 50 { // more sizes than are cached
		queries = append(queries, fmt.Sprintf("fontsize=%d", 20+i))
	}

	want := make([][]byte, len(queries))
	for i, query := range queries {
		want[i] = renderBadge(t, query, 42)
	}

	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 4 * len(queries) {
				i = (i + worker) % len(queries)
				if got := renderBadge(t, queries[i], 42); !bytes.Equal(got, want[i]) {
					t.Errorf("%s: got %s, want %s", queries[i], got, want[i])
				}
			}
		})
	}

	wg.Wait()
}

func TestBadgeCacheIsBounded(t *testing.T) {
	t.Chdir("..")

	heap := func() uint64 {
		runtime.GC()
		runtime.GC()

		var m runtime.MemStats
		runtime.ReadMemStats(&m)

		return m.HeapAlloc
	}

	renderBadge(t, "", 42) // load the font

	before := heap()

	for i := range 4000 {
		renderBadge(t, fmt.Sprintf("fontsize=%g", 8+float64(i)/64), 42)
		renderBadge(t, "fontsize=NaN", 42)
	}

	if after := heap(); after > before+1<<20 {
		t.Errorf("4000 font sizes and 4000 times NaN retained %d KiB, want at most 1 MiB", (after-before)>>10)
	}
}
