package store

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/geojson"
	"github.com/paulmach/orb/planar"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"go.kenn.io/docbank/internal/query"
)

// The map ships gzip-compressed; PROVENANCE.md pins the decompressed bytes.
//
//go:embed geodata/*.geojson.gz geodata/*.tsv.gz
var geoDataFS embed.FS

// A city farther than 25 km from the coordinate is not included in the label.
const (
	cityMaxDistanceKm = 25.0
	earthRadiusKm     = 6371.0
)

// NaturalEarth is a parsed in-memory copy of the embedded gazetteer.
// Construct via NewNaturalEarth; safe for concurrent Resolve calls.
type NaturalEarth struct {
	countries   []boundedFeature
	regions     []boundedFeature
	cities      []cityFeature // retained for exact English labels in saved searches
	settlements []placeName
	places      map[string]*placeName
	names       []placeAlias
}

type placeAlias struct {
	name  string
	place *placeName
}

type placeName struct {
	id, source, translations string
	radiusKm                 float64
	point                    orb.Point
	parent                   *placeName
}

// boundedFeature is the polygon-shaped feature shared by countries and
// regions. The pre-computed bbox lets containingFeature cheaply skip
// features whose bounding box doesn't contain the query point. A region's
// country is the country polygon containing a point inside the region, so
// overlapping simplified borders cannot pair a region with a neighbor.
type boundedFeature struct {
	place   *placeName
	name    string
	country string
	bbox    orb.Bound
	geom    orb.Geometry
}

type cityFeature struct {
	name    string
	country string
	admin1  string
	point   orb.Point // [lon, lat]
}

// NewNaturalEarth parses the embedded gazetteer once. Returns an error
// if the embedded data is missing or malformed (a programming/build
// error). After this returns, Resolve does no I/O.
func NewNaturalEarth() (*NaturalEarth, error) {
	g := &NaturalEarth{places: make(map[string]*placeName)}

	if err := loadCountries(g); err != nil {
		return nil, fmt.Errorf("load countries: %w", err)
	}
	if err := loadRegions(g); err != nil {
		return nil, fmt.Errorf("load regions: %w", err)
	}
	if err := loadCities(g); err != nil {
		return nil, fmt.Errorf("load cities: %w", err)
	}
	if err := g.loadSettlements(); err != nil {
		return nil, fmt.Errorf("load GeoNames: %w", err)
	}
	for _, place := range g.places {
		add := func(name string) {
			if name != "" {
				g.names = append(g.names, placeAlias{foldPlaceName(name), place})
			}
		}
		add(place.source)
		for name := range strings.SplitSeq(place.translations, "\t") {
			add(name)
		}
	}
	slices.SortFunc(g.names, func(a, b placeAlias) int {
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		return strings.Compare(a.place.id, b.place.id)
	})
	g.names = slices.Clone(slices.Compact(g.names))
	return g, nil
}

func (n *NaturalEarth) placesNamed(name string) []placeAlias {
	key := foldPlaceName(name)
	start := sort.Search(len(n.names), func(i int) bool { return n.names[i].name >= key })
	end := start + sort.Search(len(n.names)-start, func(i int) bool { return n.names[start+i].name > key })
	return n.names[start:end]
}

func loadCountries(g *NaturalEarth) error {
	data, err := readData("ne_10m_admin_0_countries.geojson")
	if err != nil {
		return fmt.Errorf("read country data: %w", err)
	}
	fc, err := geojson.UnmarshalFeatureCollection(data)
	if err != nil {
		return fmt.Errorf("decode country data: %w", err)
	}
	// Stable sort by name so "first match wins" on overlap is deterministic.
	sort.SliceStable(fc.Features, func(i, j int) bool {
		return featureName(fc.Features[i], "NAME", "ADMIN") <
			featureName(fc.Features[j], "NAME", "ADMIN")
	})
	for _, f := range fc.Features {
		name := featureName(f, "NAME", "ADMIN")
		if name == "" {
			continue
		}
		g.countries = append(g.countries, boundedFeature{
			place: g.addPlace(f, "country-", name, nil),
			name:  name,
			bbox:  f.Geometry.Bound(),
			geom:  f.Geometry,
		})
	}
	return nil
}

func loadRegions(g *NaturalEarth) error {
	data, err := readData("ne_10m_admin_1_states_provinces.geojson")
	if err != nil {
		return fmt.Errorf("read region data: %w", err)
	}
	fc, err := geojson.UnmarshalFeatureCollection(data)
	if err != nil {
		return fmt.Errorf("decode region data: %w", err)
	}
	sort.SliceStable(fc.Features, func(i, j int) bool {
		return featureName(fc.Features[i], "name", "NAME") <
			featureName(fc.Features[j], "name", "NAME")
	})
	for _, f := range fc.Features {
		// admin_1 uses lowercase 'name' only in NE 5.1.1; there is no
		// uppercase NAME on this layer (see PROVENANCE.md note).
		name := featureName(f, "name", "NAME")
		if name == "" {
			continue
		}
		country := ""
		var parent *placeName
		if inside, ok := interiorPoint(f.Geometry); ok {
			if match := containingFeature(inside, g.countries, ""); match != nil {
				country, parent = match.name, match.place
			}
		}
		g.regions = append(g.regions, boundedFeature{
			place:   g.addPlace(f, "region-", name, parent),
			name:    name,
			country: country,
			bbox:    f.Geometry.Bound(),
			geom:    f.Geometry,
		})
	}
	return nil
}

func loadCities(g *NaturalEarth) error {
	data, err := readData("ne_10m_populated_places.geojson")
	if err != nil {
		return fmt.Errorf("read city data: %w", err)
	}
	fc, err := geojson.UnmarshalFeatureCollection(data)
	if err != nil {
		return fmt.Errorf("decode city data: %w", err)
	}
	for _, f := range fc.Features {
		pt, ok := f.Geometry.(orb.Point)
		if !ok {
			continue
		}
		name := featureName(f, "NAMEASCII", "NAME")
		if name == "" {
			continue
		}
		country, admin1 := "", ""
		c, r := g.boundaries(pt)
		if c != nil {
			country = c.name
		}
		if r != nil {
			admin1 = r.name
		}
		g.cities = append(g.cities, cityFeature{
			name: name, country: country, admin1: admin1, point: pt,
		})
	}
	return nil
}

// readData returns the decompressed bytes of one embedded GeoJSON file.
func readData(name string) ([]byte, error) {
	compressed, err := geoDataFS.ReadFile("geodata/" + name + ".gz")
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, fmt.Errorf("decompress %s: %w", name, err)
	}
	// The gzip trailer records the decompressed size, so one allocation holds it.
	data := make([]byte, binary.LittleEndian.Uint32(compressed[len(compressed)-4:]))
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, fmt.Errorf("decompress %s: %w", name, err)
	}
	// Reading past the recorded size must reach EOF, which verifies the checksum.
	switch extra, err := io.CopyN(io.Discard, reader, 1); {
	case extra != 0:
		return nil, fmt.Errorf("decompress %s: data exceeds its gzip trailer size", name)
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("decompress %s: %w", name, err)
	}
	return data, nil
}

func featureName(f *geojson.Feature, primary, fallback string) string {
	if v, ok := f.Properties[primary].(string); ok && v != "" {
		return v
	}
	if v, ok := f.Properties[fallback].(string); ok {
		return v
	}
	return ""
}

func (n *NaturalEarth) boundaries(pt orb.Point) (*boundedFeature, *boundedFeature) {
	country := containingFeature(pt, n.countries, "")
	if country == nil {
		return nil, nil
	}
	return country, containingFeature(pt, n.regions, country.name)
}

// Resolve keeps the Natural Earth label used by full-label saved queries.
func (n *NaturalEarth) Resolve(lat, lon float64) (string, bool) {
	var f PhotoTechnicalFields
	n.projectLocation(&f, lat, lon)
	if f.LocationLabel == nil {
		return "", false
	}
	return *f.LocationLabel, true
}

func (n *NaturalEarth) projectLocation(f *PhotoTechnicalFields, lat, lon float64) {
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return
	}
	pt := orb.Point{lon, lat}
	country, region := n.boundaries(pt)
	if country == nil {
		return
	}
	label := country.name
	f.PlaceCountryID = new(country.place.id)
	if region != nil {
		f.PlaceRegionID = new(region.place.id)
		label = region.name + ", " + label
		if city := nearestCity(pt, n.cities, country.name, region.name); city != "" {
			label = city + ", " + label
		}
	}
	if city := n.nearestSettlement(pt, country); city != nil {
		f.PlaceCityID = new(city.id)
	}
	f.LocationLabel = &label
}

// containingFeature returns the first feature containing pt whose country
// matches; regions use country to stay inside the resolved country.
func containingFeature(pt orb.Point, fs []boundedFeature, country string) *boundedFeature {
	for i := range fs {
		f := &fs[i]
		if f.country != country || !f.bbox.Contains(pt) {
			continue
		}
		switch g := f.geom.(type) {
		case orb.Polygon:
			if planar.PolygonContains(g, pt) {
				return f
			}
		case orb.MultiPolygon:
			if planar.MultiPolygonContains(g, pt) {
				return f
			}
		}
	}
	return nil
}

// interiorPoint returns the middle of the widest span where a horizontal line
// through the middle of the geometry's largest polygon crosses that polygon.
func interiorPoint(geom orb.Geometry) (orb.Point, bool) {
	var polygon orb.Polygon
	switch g := geom.(type) {
	case orb.Polygon:
		polygon = g
	case orb.MultiPolygon:
		for _, part := range g {
			if planar.Area(part) > planar.Area(polygon) {
				polygon = part
			}
		}
	}
	bound := polygon.Bound()
	y := (bound.Min[1] + bound.Max[1]) / 2
	var crossings []float64
	for _, ring := range polygon {
		for i := 1; i < len(ring); i++ {
			a, b := ring[i-1], ring[i]
			if (a[1] <= y) != (b[1] <= y) {
				crossings = append(crossings, a[0]+(y-a[1])*(b[0]-a[0])/(b[1]-a[1]))
			}
		}
	}
	slices.Sort(crossings)
	var best orb.Point
	widest := 0.0
	for i := 1; i < len(crossings); i += 2 {
		if width := crossings[i] - crossings[i-1]; width > widest {
			widest = width
			best = orb.Point{(crossings[i-1] + crossings[i]) / 2, y}
		}
	}
	return best, widest > 0
}

// nearestCity scans cities linearly, applying the distance, country and
// region gates. City membership comes from the same country and region
// polygons as the query, so a city that falls in a border gap never matches a
// known country or region. A query without a region names no city. Returns ""
// if no city qualifies.
func nearestCity(pt orb.Point, cities []cityFeature, country, region string) string {
	if region == "" {
		return ""
	}
	bestName := ""
	bestKm := cityMaxDistanceKm + 1
	for _, c := range cities {
		if c.country != country || c.admin1 != region {
			continue
		}
		km := haversineKm(pt, c.point)
		if km > cityMaxDistanceKm {
			continue
		}
		if km < bestKm {
			bestKm = km
			bestName = c.name
		}
	}
	return bestName
}

func haversineKm(a, b orb.Point) float64 {
	lat1, lon1 := deg2rad(a[1]), deg2rad(a[0])
	lat2, lon2 := deg2rad(b[1]), deg2rad(b[0])
	dLat := lat2 - lat1
	dLon := lon2 - lon1
	h := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(lat1)*math.Cos(lat2)*math.Sin(dLon/2)*math.Sin(dLon/2)
	c := 2 * math.Atan2(math.Sqrt(h), math.Sqrt(1-h))
	return earthRadiusKm * c
}

func deg2rad(d float64) float64 { return d * math.Pi / 180 }

func (n *NaturalEarth) addPlace(feature *geojson.Feature, prefix, source string, parent *placeName) *placeName {
	names := make([]string, len(query.PlaceLanguages))
	for i, code := range query.PlaceLanguages {
		names[i], _ = feature.Properties["name_"+code].(string)
	}
	if names[0] == "" {
		names[0] = source
	}
	place := &placeName{id: prefix + featureName(feature, "place_id", ""), source: source, translations: strings.Join(names, "\t"), parent: parent}
	n.places[place.id] = place
	return place
}

// Keep the sparse translation columns packed. Most cities have only one name.
func (n *NaturalEarth) loadSettlements() error {
	data, err := readData("geonames_cities5000.tsv")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(data)) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 6)
		if len(fields) != 6 || strings.Count(fields[5], "\t") != len(query.PlaceLanguages)-1 {
			return errors.New("invalid city record")
		}
		lat, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			return fmt.Errorf("parse city latitude: %w", err)
		}
		lon, err := strconv.ParseFloat(fields[2], 64)
		if err != nil {
			return fmt.Errorf("parse city longitude: %w", err)
		}
		population, err := strconv.ParseUint(fields[3], 10, 64)
		if err != nil {
			return fmt.Errorf("parse city population: %w", err)
		}
		n.settlements = append(n.settlements, placeName{
			id: "city-" + fields[0], source: fields[4], translations: fields[5],
			point: orb.Point{lon, lat}, radiusKm: math.Sqrt(float64(population)) / 100,
		})
	}
	sort.SliceStable(n.settlements, func(i, j int) bool { return n.settlements[i].point[1] < n.settlements[j].point[1] })
	for i := range n.settlements {
		c := &n.settlements[i]
		n.places[c.id] = c
	}
	return nil
}

// Latitude bounds the great-circle distance even across the date line.
// Check the candidate's actual polygons before accepting a nearer city.
func (n *NaturalEarth) nearestSettlement(pt orb.Point, country *boundedFeature) *placeName {
	const span = cityMaxDistanceKm / earthRadiusKm * 180 / math.Pi
	start := sort.Search(len(n.settlements), func(i int) bool { return n.settlements[i].point[1] >= pt[1]-span })
	var city *placeName
	bestRatio, bestKm := math.Inf(1), math.Inf(1)
	for i := start; i < len(n.settlements); i++ {
		candidate := &n.settlements[i]
		if candidate.point[1] > pt[1]+span {
			break
		}
		if candidate.radiusKm <= 0 {
			continue
		}
		km := haversineKm(pt, candidate.point)
		ratio := km / candidate.radiusKm
		if km > cityMaxDistanceKm || ratio > bestRatio ||
			(ratio == bestRatio && (km > bestKm || (km == bestKm && city != nil && candidate.id >= city.id))) {
			continue
		}
		if containingFeature(candidate.point, n.countries, "") == country {
			bestRatio, bestKm, city = ratio, km, candidate
		}
	}
	return city
}

func (p *placeName) localized(language int) string {
	var fallback string
	for name := range strings.SplitSeq(p.translations, "\t") {
		if fallback == "" {
			fallback = name
		}
		if language == 0 {
			if name != "" {
				return name
			}
			break
		}
		language--
	}
	return fallback
}

func (n *NaturalEarth) placeLabel(id string, language int) string {
	p := n.places[id]
	if p == nil {
		return id
	}

	var label strings.Builder
	label.WriteString(p.localized(language))
	if strings.HasPrefix(id, "city-") {
		country, region := n.boundaries(p.point)
		if country == nil {
			return label.String()
		}
		for _, alias := range n.placesNamed(p.localized(language)) {
			other := alias.place
			if other == p || !strings.HasPrefix(other.id, "city-") || foldPlaceName(other.localized(language)) != foldPlaceName(p.localized(language)) {
				continue
			}
			if containingFeature(other.point, n.countries, "") == country && region != nil {
				label.WriteString(", ")
				label.WriteString(region.place.localized(language))
				break
			}
		}
		p = country.place
		label.WriteString(", ")
		label.WriteString(p.localized(language))
	}
	for p = p.parent; p != nil; p = p.parent {
		label.WriteString(", ")
		label.WriteString(p.localized(language))
	}
	return label.String()
}

func foldPlaceName(value string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(value)))
}
