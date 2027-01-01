package utils

import (
	"net/netip"

	"github.com/oschwald/maxminddb-golang/v2"
)

// places maps an IP address to the nearest big city. cmd/places makes the file.
// It stays nil without one, and then no cities are counted.
var places *maxminddb.Reader

func LoadPlaces(path string) error {
	db, err := maxminddb.Open(path)
	if err != nil {
		return err
	}

	places = db

	return nil
}

// CountCity adds a request to the client's city. Only the total is kept, never
// the address.
func CountCity(clientIP string) {
	if places == nil {
		return
	}

	ip, err := netip.ParseAddr(clientIP)
	if err != nil {
		return
	}

	var place struct {
		City    string `maxminddb:"city"`
		Country string `maxminddb:"country"`
		Lat     string `maxminddb:"lat"`
		Lon     string `maxminddb:"lon"`
	}
	if err := places.Lookup(ip).Decode(&place); err != nil || place.City == "" {
		return
	}

	Prom.CityRequests.WithLabelValues(place.City, place.Country, place.Lat, place.Lon).Inc()
}
