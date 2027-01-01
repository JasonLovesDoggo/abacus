package main

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go4.org/netipx"

	"pkg.jsn.cam/abacus/utils"
)

func TestCountCity(t *testing.T) {
	db, err := mmdbwriter.New(mmdbwriter.Options{IncludeReservedNetworks: true})
	require.NoError(t, err)

	toronto := mmdbtype.Map{
		"city":    mmdbtype.String("Toronto"),
		"country": mmdbtype.String("Canada"),
		"lat":     mmdbtype.String("43.71"),
		"lon":     mmdbtype.String("-79.40"),
	}
	require.NoError(t, db.Insert(netipx.PrefixIPNet(netip.MustParsePrefix("198.51.100.0/24")), toronto))

	path := filepath.Join(t.TempDir(), "places.mmdb")
	file, err := os.Create(path)
	require.NoError(t, err)
	_, err = db.WriteTo(file)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	require.NoError(t, utils.LoadPlaces(path))

	t.Setenv("CLIENT_IP_HEADER", "Fly-Client-IP")
	r := setupTestRouter()

	for _, ip := range []string{"198.51.100.7", "198.51.100.8", "203.0.113.1", "not an address"} {
		req := httptest.NewRequest(http.MethodGet, "/stats", nil)
		req.Header.Set("Fly-Client-IP", ip)
		r.ServeHTTP(httptest.NewRecorder(), req)
	}

	require.Equal(t, 1, testutil.CollectAndCount(utils.Prom.CityRequests))
	require.Equal(t, 2.0, testutil.ToFloat64(utils.Prom.CityRequests.WithLabelValues("Toronto", "Canada", "43.71", "-79.40")))
}
