package store

import (
	"crypto/sha256"
	"encoding/hex"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/paulmach/orb"
	"github.com/stretchr/testify/require"
)

var testNaturalEarth = sync.OnceValues(NewNaturalEarth)

func TestNaturalEarthResolveKnownCities(t *testing.T) {
	t.Parallel()
	r := require.New(t)
	g, err := testNaturalEarth()
	r.NoError(err)

	type tc struct {
		name           string
		lat, lon       float64
		wantOK         bool
		cityPrefix     string
		mustContain    []string
		mustNotContain []string
	}
	cases := []tc{
		{"Paris", 48.8566, 2.3522, true, "", []string{"France"}, nil},
		{"Swapped Paris coordinates", 2.3522, 48.8566, false, "", nil, []string{"France", "Paris"}},
		// "Manhattan" is a borough, not a populated_places city, so it
		// must NEVER appear in the label — locks the field-selection
		// contract (NAMEASCII → NAME, not e.g. an ADM2-style sub-name).
		{"NYC", 40.7128, -74.0060, true, "", []string{"New York", "United States"}, []string{"Manhattan"}},
		{"Tokyo", 35.6762, 139.6503, true, "", []string{"Japan"}, nil},
		{"Sydney", -33.8688, 151.2093, true, "", []string{"Australia"}, nil},
		{"Cape Town", -33.9249, 18.4241, true, "", []string{"South Africa"}, nil},
		{"George Town", 19.294748, -81.371570, true, "George Town", []string{"Cayman Is."}, nil},
		{"Willemstad", 12.112290, -68.872356, true, "Willemstad", []string{"Curaçao"}, nil},
		{"Linares", 38.083320, -3.633355, true, "Linares", []string{"Jaén", "Spain"}, nil},
		{"Open ocean", 0, -30, false, "", nil, nil},
		{"South Pole", -89.9, 0, true, "", []string{"Antarctica"}, nil},
		{"Russian Far East", 53.0, 158.7, true, "", []string{"Russia"}, nil},
		{"Suva", -18.1416, 178.4419, true, "", []string{"Fiji"}, nil},
		// Ignoring the Spanish enclave's hole in France would return France first.
		{"Country polygon hole", 42.46277, 1.96382, true, "", []string{"Spain"}, []string{"France"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := require.New(t)
			label, ok := g.Resolve(c.lat, c.lon)
			r.Equal(c.wantOK, ok, "label=%q", label)
			if c.cityPrefix != "" {
				r.True(strings.HasPrefix(label, c.cityPrefix+", "), "label %q does not start with city %q", label, c.cityPrefix)
			}
			for _, sub := range c.mustContain {
				r.Contains(label, sub, "label %q missing %q", label, sub)
			}
			for _, sub := range c.mustNotContain {
				r.NotContains(label, sub,
					"label %q unexpectedly contains %q", label, sub)
			}
		})
	}
}

func TestNaturalEarthLabelGates(t *testing.T) {
	t.Parallel()
	g, err := testNaturalEarth()
	require.NoError(t, err)

	cases := []struct {
		name     string
		lat, lon float64
		want     string
	}{
		// Nearby San Diego belongs to a different country.
		{"Same country", 32.52, -117.03, "Tijuana, Baja California, Mexico"},
		// Basel is closer, but Liestal belongs to the containing region.
		{"Same region", 47.54, 7.61, "Liestal, Basel-Landschaft, Switzerland"},
		// Simplified Algerian and Tunisian borders overlap at these points.
		{"Algeria", 36.44, 8.35, "Algeria"},
		{"Tunisia", 35.43, 8.30, "Tunisia"},
		{"Tébessa", 35.65, 8.32, "Tébessa, Algeria"},
		// Alice Springs is about 28 km away, beyond the 25 km city limit.
		{"City distance", -23.45, 133.88, "Northern Territory, Australia"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			label, ok := g.Resolve(c.lat, c.lon)
			require.True(t, ok)
			require.Equal(t, c.want, label)
		})
	}
}

func TestNearestCityMembershipGates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		country string
		region  string
		cities  []cityFeature
		want    string
	}{
		{
			name:    "unknown country",
			country: "A",
			region:  "R",
			cities: []cityFeature{
				{name: "unknown", country: "", admin1: "R", point: orb.Point{0.01, 0}},
				{name: "valid", country: "A", admin1: "R", point: orb.Point{0.02, 0}},
			},
			want: "valid",
		},
		{
			name:    "unknown region",
			country: "A",
			region:  "R",
			cities: []cityFeature{
				{name: "unknown", country: "A", admin1: "", point: orb.Point{0.01, 0}},
				{name: "valid", country: "A", admin1: "R", point: orb.Point{0.02, 0}},
			},
			want: "valid",
		},
		{
			name:    "different country",
			country: "A",
			region:  "R",
			cities: []cityFeature{
				{name: "other", country: "B", admin1: "R", point: orb.Point{0.01, 0}},
				{name: "valid", country: "A", admin1: "R", point: orb.Point{0.02, 0}},
			},
			want: "valid",
		},
		{
			name:    "different region",
			country: "A",
			region:  "R",
			cities: []cityFeature{
				{name: "other", country: "A", admin1: "B", point: orb.Point{0.01, 0}},
				{name: "valid", country: "A", admin1: "R", point: orb.Point{0.02, 0}},
			},
			want: "valid",
		},
		{
			name:    "query without region",
			country: "A",
			cities: []cityFeature{
				{name: "other region", country: "A", admin1: "B", point: orb.Point{0.01, 0}},
				{name: "unknown region", country: "A", admin1: "", point: orb.Point{0.02, 0}},
			},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := nearestCity(orb.Point{0, 0}, tt.cities, tt.country, tt.region)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestEmbeddedDataChecksums verifies that the embedded archives decompress
// to the GeoJSON bytes pinned in PROVENANCE.md.
func TestEmbeddedDataChecksums(t *testing.T) {
	t.Parallel()
	r := require.New(t)
	expected := map[string]string{
		"ne_10m_admin_0_countries.geojson":        "bb61434faa02dcb150103b8b0f4d4eff55c4bbea6a8dc98e0787dfac0d4abcbf",
		"ne_10m_admin_1_states_provinces.geojson": "cc715da2dbf6ae7e9e7f1aa80d9532704aa716e6b9be644f598646204963ce80",
		"geonames_cities5000.tsv":                 "f289c5c285073bee4cdec6b9e15cb18db63fe68c7fc4bbd95a5fd38ce2fd0535",
		"ne_10m_populated_places.geojson":         "91fdec1d0d1efae4d152f4ce08f11263a7e66fc7ee7a08553f7d1060e3234cc6",
	}
	for name, want := range expected {
		data, err := readData(name)
		r.NoError(err)
		sum := sha256.Sum256(data)
		got := hex.EncodeToString(sum[:])
		r.Equal(want, got, "embedded %s SHA256 drift", name)
	}
}

// BenchmarkNewNaturalEarth reports the one-time parse cost and the heap the
// parsed gazetteer keeps alive.
func BenchmarkNewNaturalEarth(b *testing.B) {
	r := require.New(b)
	var retained uint64
	for range b.N {
		b.StopTimer()
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		b.StartTimer()
		g, err := NewNaturalEarth()
		r.NoError(err)
		b.StopTimer()
		runtime.GC()
		runtime.ReadMemStats(&after)
		retained = after.HeapAlloc - before.HeapAlloc
		runtime.KeepAlive(g)
		b.StartTimer()
	}
	b.ReportMetric(float64(retained)/1e6, "retained-MB")
}

func TestPhotoPlaceBoundaries(t *testing.T) {
	t.Parallel()
	g, err := photoNaturalEarth()
	require.NoError(t, err)
	var paris PhotoTechnicalFields
	g.projectLocation(&paris, 48.8566, 2.3522)
	require.Equal(t, new("city-2988507"), paris.PlaceCityID)
	require.Equal(t, new("region-FRA-5333"), paris.PlaceRegionID)
	require.Equal(t, new("country-FRA"), paris.PlaceCountryID)
	for _, tc := range []struct {
		name     string
		lat, lon float64
		city     string
	}{
		{"Tower Hamlets", 51.515, -0.04, "London"},
		{"Glendale", 34.1425, -118.2551, "Glendale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var photo PhotoTechnicalFields
			g.projectLocation(&photo, tc.lat, tc.lon)
			require.NotNil(t, photo.PlaceCityID)
			require.Equal(t, tc.city, g.places[*photo.PlaceCityID].localized(0))
		})
	}
	// A country polygon can contain a photo even where no region polygon does.
	withoutRegions := *g
	withoutRegions.regions = nil
	var noRegion PhotoTechnicalFields
	withoutRegions.projectLocation(&noRegion, 48.8566, 2.3522)
	require.Equal(t, new("country-FRA"), noRegion.PlaceCountryID)
	require.Nil(t, noRegion.PlaceRegionID)
	require.Equal(t, new("city-2988507"), noRegion.PlaceCityID)
	require.Equal(t, "Paris, France", g.placeLabel(*noRegion.PlaceCityID, 0))

	// Zero-population settlements cannot be ranked by radius.
	zeroRadius := *g
	zeroRadius.settlements = []placeName{{id: "city-zero", point: orb.Point{2.3522, 48.8566}}}
	var zero PhotoTechnicalFields
	zeroRadius.projectLocation(&zero, 48.8566, 2.3522)
	require.Nil(t, zero.PlaceCityID)
	// Equal ratios prefer the nearer centre, then the stable city ID.
	ties := *g
	ties.settlements = []placeName{
		{id: "city-b", point: orb.Point{2.3522, 48.8566}, radiusKm: 1},
		{id: "city-a", point: orb.Point{2.3522, 48.8566}, radiusKm: 1},
	}
	country, _ := g.boundaries(orb.Point{2.3522, 48.8566})
	require.Equal(t, "city-a", ties.nearestSettlement(orb.Point{2.3522, 48.8566}, country).id)
	// A closer centre across the border must not claim the photo.
	border := *g
	border.settlements = []placeName{
		{id: "city-mexico", point: orb.Point{-117.03, 32.51}, radiusKm: 1},
		{id: "city-us", point: orb.Point{-117.03, 32.54}, radiusKm: 100},
	}
	mexico, _ := g.boundaries(orb.Point{-117.03, 32.52})
	require.Equal(t, "city-mexico", border.nearestSettlement(orb.Point{-117.03, 32.52}, mexico).id)
	var ocean PhotoTechnicalFields
	g.projectLocation(&ocean, 0, -30)
	require.True(t, ocean.empty())
	var remote PhotoTechnicalFields
	g.projectLocation(&remote, -23.45, 133.88)
	require.Nil(t, remote.PlaceCityID)
	require.NotNil(t, remote.PlaceRegionID)
	require.NotNil(t, remote.PlaceCountryID)
}
