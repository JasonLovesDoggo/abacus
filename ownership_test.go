package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"pkg.jsn.cam/abacus/utils"
)

func TestOwnerCanChangeAndDeleteACounter(t *testing.T) {
	a := newAPI(t)
	utils.InitGetCache(0, 0) // Read back each write immediately.

	c := a.create("test/owned?initializer=10")
	a.headers.Set("Authorization", "Bearer "+c.Token)

	for _, tc := range []struct{ path, want string }{
		{"/update/test/owned?value=15", `{"value":25}`},
		{"/set/test/owned?value=42", `{"value":42}`},
		{"/reset/test/owned", `{"value":0}`},
	} {
		a.json("POST", tc.path, 200, tc.want)
		a.json("GET", "/get/test/owned", 200, tc.want)
	}

	a.json("POST", "/delete/test/owned", 200,
		`{"status":"ok","message":"Deleted key: K:test:owned"}`)
	a.json("GET", "/get/test/owned", 404, `{"error":"Key not found"}`)
	a.request("POST", "/reset/test/owned", 400)
}

func TestOwnerRoutesRejectMissingAndWrongTokensWithoutChangingTheCounter(t *testing.T) {
	a := newAPI(t)
	a.create("test/owned?initializer=10")

	const missing = `{"error":"Token is required, please provide a token in the format of a Bearer token header or ?token=ADMIN_TOKEN"}`
	const unowned = `{"error":"This entry is genuine and does not have an admin key. You cannot delete it. If you wanted to delete it, you should have created it with the /create endpoint."}`

	for _, path := range []string{"/reset/test/owned", "/update/test/owned?value=5"} {
		a.json("POST", path, 400, missing)
	}

	a.headers.Set("Authorization", "Bearer "+a.create("test/other").Token)
	a.json("POST", "/delete/test/owned", 401, `{"error":"token is invalid"}`)
	a.json("POST", "/reset/test/missing", 400, unowned)
	a.json("POST", "/update/test/missing?value=5", 400, unowned)

	a.json("GET", "/get/test/owned", 200, `{"value":10}`)
}

func TestOwnerRoutesAnswerOnceForInvalidKeys(t *testing.T) {
	a := newAPI(t)

	a.json("POST", "/set/:HOST:/key?token=x&value=1", 400,
		`{"error":"Origin header is required if :HOST: is used"}`)
	a.json("POST", "/delete/test/:PATH:?token=x", 400,
		`{"error":"Referer header is required if :PATH: is used"}`)
	a.json("POST", "/reset/test/a/b?token=x", 404,
		`{"error":"Route not found. Use /create/:namespace/:key or /hit/:key instead."}`)

	require.Empty(t, a.request("POST", "/update//key?token=x&value=1", 400).body)
}

func TestSetAndUpdateRejectInvalidValues(t *testing.T) {
	a := newAPI(t)
	a.headers.Set("Authorization", "Bearer "+a.create("test/key").Token)

	for _, path := range []string{
		"/set/test/key", "/set/test/key?value=x",
		"/update/test/key", "/update/test/key?value=1.5", "/update/test/key?value=0",
	} {
		a.request("POST", path, 400)
	}
}
