package main

import (
	"encoding/json"
	"encoding/xml"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"pkg.jsn.cam/abacus/utils"
)

func TestCreateDefaultsToZeroAndRejectsDuplicates(t *testing.T) {
	a := newAPI(t)
	c := a.create("test/counter")
	require.Equal(t, "test", c.Namespace)
	require.Equal(t, "counter", c.Key)
	require.Zero(t, *c.Value)

	a.json("POST", "/create/test/counter", 409, `{"error":"Key already exists, please use a different key."}`)

	a.headers.Set("Authorization", "Bearer "+c.Token)
	a.json("POST", "/set/test/counter?value=7", 200, `{"value":7}`)
}

func TestCreateRandomReturnsAUsableKey(t *testing.T) {
	a := newAPI(t)
	c := a.create("")
	require.Len(t, c.Namespace, 16)
	require.Len(t, c.Key, 16)

	a.json("GET", "/get/"+c.Namespace+"/"+c.Key, 200, `{"value":0}`)
}

func TestHitIncrementsFromInitializerAndGetReadsTheResult(t *testing.T) {
	a := newAPI(t)
	c := a.create("test/count?initializer=5")
	require.Equal(t, "test", c.Namespace)
	require.Equal(t, "count", c.Key)
	require.Equal(t, 5, *c.Value)

	a.json("GET", "/hit/test/count", 200, `{"value":6}`)
	a.json("GET", "/hit/test/count", 200, `{"value":7}`)
	a.json("GET", "/get/test/count", 200, `{"value":7}`)
}

func TestInvalidCountersAreRejected(t *testing.T) {
	a := newAPI(t)

	for _, tc := range []struct{ path, message string }{
		{"/create/test/key?initializer=x", "initializer must be a number"},
		{"/hit/no/key", "Invalid namespace: length must be between 3 and 64 characters inclusive"},
		{"/get/test/x", "Invalid key: length must be between 3 and 64 characters inclusive"},
	} {
		a.json("GET", tc.path, 400, `{"error":"`+tc.message+`"}`)
	}
}

func TestShieldsShowTheStoredAndIncrementedCounts(t *testing.T) {
	a := newAPI(t)
	a.create("test/badge?initializer=50")

	for _, tc := range []struct{ path, count string }{
		{"/get/test/badge/shield", "50"},
		{"/hit/test/badge/shield", "51"},
	} {
		resp := a.request("GET", tc.path, 200)
		require.Equal(t, "image/svg+xml", resp.Header.Get("Content-Type"))

		var svg struct {
			XMLName xml.Name `xml:"svg"`
			Text    []string `xml:"g>text"`
		}
		require.NoError(t, xml.Unmarshal([]byte(resp.body), &svg))
		require.NotEmpty(t, svg.Text)
		require.Equal(t, tc.count, svg.Text[len(svg.Text)-1])
	}
}

func TestGetDoesNotCreateMissingCounters(t *testing.T) {
	a := newAPI(t)

	for _, path := range []string{"/get/test/missing", "/get/test/missing/shield"} {
		a.json("GET", path, 404, `{"error":"Key not found"}`)
	}

	a.json("GET", "/info/test/missing", 200, `{
		"full_key":"K:test:missing","exists":false,"is_genuine":true,
		"value":-1,"expires_in":-2e-9,"expires_str":"-2ns"
	}`)
}

func TestInfoReportsOwnerValueAndExpiry(t *testing.T) {
	a := newAPI(t)
	a.create("test/counter?initializer=150")

	a.json("GET", "/get/test/counter", 200, `{"value":150}`)
	a.json("GET", "/info/test/counter", 200, `{
		"full_key":"K:test:counter","exists":true,"is_genuine":false,
		"value":150,"expires_in":14515200,"expires_str":"4032h0m0s"
	}`)
}

func TestHitSetsAndRefreshesExpiry(t *testing.T) {
	a := newAPI(t)
	a.request("GET", "/hit/test/expiry", 200)
	require.Equal(t, 168*24*time.Hour, Client.TTL(t.Context(), "K:test:expiry").Val())

	require.True(t, Client.Expire(t.Context(), "K:test:expiry", time.Minute).Val())
	a.request("GET", "/hit/test/expiry", 200)
	require.Equal(t, 168*24*time.Hour, Client.TTL(t.Context(), "K:test:expiry").Val())
}

func TestReadsAndHitsRefreshExpiryOnCreatedCounters(t *testing.T) {
	a := newAPI(t)

	for _, tc := range []struct{ key, path string }{
		{"hit", "/hit/test/hit"},
		{"read", "/get/test/read"},
		{"badge", "/hit/test/badge/shield"},
		{"shield", "/get/test/shield/shield"},
	} {
		a.create("test/" + tc.key)

		key := "K:test:" + tc.key
		require.True(t, Client.Expire(t.Context(), key, time.Minute).Val())
		a.request("GET", tc.path, 200)
		require.Equal(t, 168*24*time.Hour, Client.TTL(t.Context(), key).Val(), tc.path)
	}
}

func TestStatsReportsSavedCommandCounts(t *testing.T) {
	a := newAPI(t)
	utils.StatsManager.Save() // Drain requests from earlier tests before seeding the totals.
	require.NoError(t, Client.MSet(t.Context(),
		"stats:Total", 1000,
		"stats:create", 100,
		"stats:get", 200,
		"stats:hit", 300,
	).Err())

	resp := a.request("GET", "/stats", 200)
	var stats struct {
		Version   string
		Commands  json.RawMessage
		TotalKeys int `json:"total_keys"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp.body), &stats))
	require.Equal(t, Version, stats.Version)
	require.Equal(t, 105, stats.TotalKeys)
	require.JSONEq(t, `{"create":100,"get":200,"hit":300,"total":1000}`, string(stats.Commands))
}
