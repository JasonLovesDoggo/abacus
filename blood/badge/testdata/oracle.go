// Run from the repository root. Read one JSON query per line and frame the
// request and Go's exact reply for the Blood differential test.
package main

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"

	"github.com/gin-gonic/gin"
	"pkg.jsn.cam/abacus/utils"
)

// Keep exercising Blood on inputs for which the Go hinter itself panics.
// Mark these separately, as there is no Go SVG to compare.
func render(c *gin.Context, n int64) (svg []byte, err error, crashed bool) {
	defer func() { crashed = recover() != nil }()
	svg, err = utils.GenerateBadge(c, n)

	return
}

func main() {
	log.SetOutput(io.Discard)
	gin.SetMode(gin.TestMode)

	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, 8<<20)

	out := bufio.NewWriter(os.Stdout)
	defer out.Flush()

	field := func(data []byte) {
		binary.Write(out, binary.LittleEndian, uint32(len(data)))
		out.Write(data)
	}

	for in.Scan() {
		var q map[string]string
		if err := json.Unmarshal(in.Bytes(), &q); err != nil {
			panic(err)
		}

		n, err := strconv.ParseInt(q["count"], 10, 64)
		if err != nil {
			panic(err)
		}

		binary.Write(out, binary.LittleEndian, n)

		if h, ok := q["raw"]; ok {
			raw, err := hex.DecodeString(h)
			if err != nil {
				panic(err)
			}

			q["text"] = string(raw)
		}

		v := url.Values{}

		for _, k := range []string{"font", "fontsize", "style", "bgcolor", "textcolor", "text"} {
			if s, ok := q[k]; ok {
				v.Set(k, s)
				field([]byte(s))
			} else {
				binary.Write(out, binary.LittleEndian, int32(-1))
			}
		}

		c, _ := gin.CreateTestContext(nil)
		c.Request = &http.Request{URL: &url.URL{RawQuery: v.Encode()}}

		b, err, crashed := render(c, n)
		if crashed {
			out.WriteByte(2)
			field(nil)
		} else if err != nil {
			out.WriteByte(1)
			field([]byte(err.Error()))
		} else {
			out.WriteByte(0)
			field(b)
		}
	}

	if err := in.Err(); err != nil {
		panic(err)
	}
}
