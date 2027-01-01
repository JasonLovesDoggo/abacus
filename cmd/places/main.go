// Command places makes assets/places.mmdb, which tells Abacus which big city an
// IP address is closest to. The Docker build runs it, so every deploy gets
// fresh data.
//
// The full city database is 125 MB and has far too many towns to count one by
// one. This moves every town to the nearest big city in the same country, which
// leaves about 1,300 cities and a much smaller file.
package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"time"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"
	"github.com/oschwald/maxminddb-golang/v2"
	"go4.org/netipx"
)

const (
	output = "assets/places.mmdb"

	// Both are free to use with credit (CC BY 4.0).
	townsURL  = "https://download.db-ip.com/free/dbip-city-lite-%s.mmdb.gz"
	citiesURL = "https://download.geonames.org/export/dump/cities15000.zip"

	bigCity = 500_000 // people
)

type city struct {
	name       string
	lat, lon   float64
	population int
}

func main() {
	cities, err := bigCities()
	if err != nil {
		log.Fatalf("cities: %v", err)
	}

	towns, err := openTowns()
	if err != nil {
		log.Fatalf("towns: %v", err)
	}

	if err := write(towns, cities); err != nil {
		log.Fatalf("write: %v", err)
	}
}

func download(url string) ([]byte, error) {
	resp, err := http.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}

	return io.ReadAll(resp.Body)
}

// bigCities returns the big cities of each country, and always its largest one.
func bigCities() (map[string][]city, error) {
	data, err := download(citiesURL)
	if err != nil {
		return nil, err
	}

	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}

	file, err := archive.Open("cities15000.txt")
	if err != nil {
		return nil, err
	}
	defer file.Close()

	r := csv.NewReader(file)
	r.Comma = '\t'
	r.LazyQuotes = true

	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}

	big := map[string][]city{}
	largest := map[string]city{}

	for _, row := range rows {
		// Columns: https://download.geonames.org/export/dump/readme.txt
		name, kind, country := row[2], row[7], row[8]
		if kind == "PPLX" { // part of another city
			continue
		}

		lat, _ := strconv.ParseFloat(row[4], 64)
		lon, _ := strconv.ParseFloat(row[5], 64)
		population, _ := strconv.Atoi(row[14])
		c := city{name, lat, lon, population}

		if population >= bigCity {
			big[country] = append(big[country], c)
		}

		if population > largest[country].population {
			largest[country] = c
		}
	}

	for country, c := range largest {
		if len(big[country]) == 0 {
			big[country] = []city{c}
		}
	}

	return big, nil
}

// openTowns gets this month's database, or last month's if it isn't out yet.
func openTowns() (*maxminddb.Reader, error) {
	now := time.Now().UTC()
	lastMonth := now.AddDate(0, 0, -now.Day())

	data, err := download(fmt.Sprintf(townsURL, now.Format("2006-01")))
	if err != nil {
		log.Printf("using last month's file: %v", err)
		data, err = download(fmt.Sprintf(townsURL, lastMonth.Format("2006-01")))
	}
	if err != nil {
		return nil, err
	}

	r, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	data, err = io.ReadAll(r)
	if err != nil {
		return nil, err
	}

	return maxminddb.OpenBytes(data)
}

func write(towns *maxminddb.Reader, cities map[string][]city) error {
	out, err := mmdbwriter.New(mmdbwriter.Options{
		DatabaseType:            "places",
		RecordSize:              24,
		IncludeReservedNetworks: true,
	})
	if err != nil {
		return err
	}

	// Many networks share a town, so look each town up once.
	places := map[uintptr]mmdbtype.DataType{}

	var last netip.Prefix
	for network := range towns.Networks() {
		prefix := trim(network.Prefix())
		if prefix == last {
			continue
		}

		place, ok := places[network.Offset()]
		if !ok {
			var town struct {
				Country struct {
					Code  string            `maxminddb:"iso_code"`
					Names map[string]string `maxminddb:"names"`
				} `maxminddb:"country"`
				Location struct {
					Lat float64 `maxminddb:"latitude"`
					Lon float64 `maxminddb:"longitude"`
				} `maxminddb:"location"`
			}
			if err := network.Decode(&town); err != nil {
				return err
			}

			place = nearest(cities[town.Country.Code], town.Country.Names["en"], town.Location.Lat, town.Location.Lon)
			places[network.Offset()] = place
		}

		if place == nil {
			continue
		}

		if err := out.Insert(netipx.PrefixIPNet(prefix), place); err != nil {
			return err
		}
		last = prefix
	}

	file, err := os.Create(output)
	if err != nil {
		return err
	}

	size, err := out.WriteTo(file)
	if err != nil {
		return err
	}

	log.Printf("%s: %.1f MB", output, float64(size)/1e6)

	return file.Close()
}

// trim drops detail that only makes the file bigger: blocks smaller than an IPv4
// /24 or an IPv6 /48 become that whole range, and the first one decides its city.
func trim(p netip.Prefix) netip.Prefix {
	smallest := 48
	if p.Addr().Is4() {
		smallest = 24
	}

	if p.Bits() <= smallest {
		return p
	}

	return netip.PrefixFrom(p.Addr(), smallest).Masked()
}

// nearest returns nil if there is no city to pick.
func nearest(cities []city, country string, lat, lon float64) mmdbtype.DataType {
	if len(cities) == 0 {
		return nil
	}

	best, shortest := city{}, math.Inf(1)
	for _, c := range cities {
		// Flat-map distance is good enough to compare cities.
		x := (c.lon - lon) * math.Cos((c.lat+lat)/2*math.Pi/180)
		y := c.lat - lat

		if d := math.Hypot(x, y); d < shortest {
			best, shortest = c, d
		}
	}

	return mmdbtype.Map{
		"city":    mmdbtype.String(best.name),
		"country": mmdbtype.String(country),
		"lat":     mmdbtype.String(strconv.FormatFloat(best.lat, 'f', 2, 64)),
		"lon":     mmdbtype.String(strconv.FormatFloat(best.lon, 'f', 2, 64)),
	}
}
