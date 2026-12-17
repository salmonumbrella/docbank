# Photo gazetteer — provenance

The GeoJSON files are vendored from Natural Earth 1:10m cultural vectors
and embedded gzip-compressed into the `docbank` binary by `internal/store`,
which decompresses them when the first GPS lookup loads the gazetteer. Update
this file every time the data is re-vendored.

## Release

- `ne_10m_admin_0_countries`: Natural Earth 5.1.1
- `ne_10m_admin_1_states_provinces`: Natural Earth 5.1.1
- `ne_10m_populated_places`: Natural Earth 5.1.2

The populated-place data is retained to reproduce the original English location
labels used by existing saved filters. GeoNames supplies the separate city IDs
and translated city names.

## Sources

| File | Source URL | Source archive SHA256 |
|---|---|---|
| `ne_10m_admin_0_countries.geojson` | https://naciscdn.org/naturalearth/10m/cultural/ne_10m_admin_0_countries.zip | `ce1ac7036499a0edd641fbc093cd209a98f96a49d2eca8480aaacad35138a7f6` |
| `ne_10m_admin_1_states_provinces.geojson` | https://naciscdn.org/naturalearth/10m/cultural/ne_10m_admin_1_states_provinces.zip | `efc59726337323058f9446210adc96673179cd344e053666ee3d28cb58ba2b05` |
| `ne_10m_populated_places.geojson` | https://naciscdn.org/naturalearth/10m/cultural/ne_10m_populated_places.zip | `cd149186f03d2603e0410da399b980a4357d0ac32d3a2305a49ed3dffcc41d7b` |

## Conversion

Each file was produced by `ogr2ogr -f GeoJSON` with the following layer-creation
and conversion options:

- **`-lco COORDINATE_PRECISION=6`** caps coordinates at 6 decimal degrees
  (~11cm at the equator) — far finer than GPS (~5-10m) and dramatically
  smaller than GDAL's 15-decimal default.
- **`-select <fields>`** keeps only the fields the resolver consumes; the full
  Natural Earth schema includes ~150 localized
  name variants and metadata that are dead weight here.
- **`-simplify 0.01`** (admin_0, admin_1 only) applies Douglas-Peucker
  simplification at ~1 km tolerance. Acceptable for reverse-geocoding
  GPS coords against country/region polygons that are hundreds of km
  thick. Independent per-polygon simplification can leave small slivers
  between adjacent boundaries; border-adjacent photos may resolve to ""
  while callers retain the GPS coordinates.

Note on field casing: Natural Earth's admin_1 layer uses lowercase field
names (`name`, `admin`, `iso_3166_2`) and does not expose an uppercase
`NAME` field. The resolver uses `name` for admin_1 (no uppercase
fallback). admin_0 and populated_places use uppercase field names.

Exact commands run:

    ogr2ogr -f GeoJSON -lco COORDINATE_PRECISION=6 -simplify 0.01 \
      -select NAME,ADMIN,NAME_LONG,NAME_EN,ISO_A2,ISO_A3 \
      ne_10m_admin_0_countries.geojson ne_10m_admin_0_countries.shp

    ogr2ogr -f GeoJSON -lco COORDINATE_PRECISION=6 -simplify 0.01 \
      -select name,admin,iso_3166_2 \
      ne_10m_admin_1_states_provinces.geojson ne_10m_admin_1_states_provinces.shp

    ogr2ogr -f GeoJSON -lco COORDINATE_PRECISION=6 \
      -select NAMEASCII,NAME,ADM0NAME,ADM1NAME,FEATURECLA \
      ne_10m_populated_places.geojson ne_10m_populated_places.shp

Tested with GDAL v3.12.x.

Each GeoJSON file is then compressed without a stored name or timestamp:

    gzip -9 -n ne_10m_admin_0_countries.geojson
    gzip -9 -n ne_10m_admin_1_states_provinces.geojson
    gzip -9 -n ne_10m_populated_places.geojson

The populated-places layer keeps `ADM0NAME` and `ADM1NAME`, but the resolver
does not read them. It places each city in a country and region with the same
polygon lookup it uses for the photo, so spelling differences between layers
cannot reject a city. The admin_1 `admin` field is not read either: each region
belongs to the country polygon containing a point inside the region's largest
polygon, and a photo's label only uses regions of its own country.

## Multilingual place names

Use the three Natural Earth archives above and these [GeoNames daily
extracts](https://download.geonames.org/export/dump/) from 2026-12-17.
The upstream names are rolling URLs. Verify the hashes before rebuilding.

| Archive | SHA256 |
|---|---|
| `cities5000.zip` | `d2e5a25f37b6d37a33a787fd1405de615e0fe48d04aea1c8bc1d2076690718a1` |
| `alternateNamesV2.zip` | `01c1e946118a64f6d35a5f2b7250e9e69e69907fdb2d12e6a51d713f6ab3bea4` |

In a scratch directory containing the five archives and the two compressed
polygon files from the conversion above, run
`uv run --with pyshp==2.3.1 python /path/to/internal/store/geodata/build_places.py`.
The script reads Natural Earth's DBF records in polygon order. It adds
`place_id` from `ADM0_A3` or `adm1_code` and localized names without changing
coordinates. The original populated places file still supplies English
labels for saved searches.

The compressed TSV contains 64,537 settlements. Each row holds the GeoNames
ID, latitude, longitude, population, source name and translations in
`query.PlaceLanguages` order. Names marked short, colloquial or historic are
excluded. Preferred translations take precedence. Natural Earth supplies
missing names by GeoNames ID. An empty translation uses the English column,
which falls back to the source name.

## Output checksums

Verified by `internal/store/photo_technical_metadata_test.go::TestPhotoTechnicalProjectionRecipeIsPinnedToMapData`, which
hashes the decompressed bytes of each embedded gzip file. The
checksums pin the content, not a particular gzip encoding. Update
these checksums when re-vendoring, and bump
`store.PhotoTechnicalProjectionRecipe` so stored location labels are
re-derived. Bump the recipe for resolver changes too.
The test fails when the data changes, as a reminder; it cannot verify that
the recipe was bumped.

| File | SHA256 |
|---|---|
| `ne_10m_admin_0_countries.geojson` | `bb61434faa02dcb150103b8b0f4d4eff55c4bbea6a8dc98e0787dfac0d4abcbf` |
| `ne_10m_admin_1_states_provinces.geojson` | `cc715da2dbf6ae7e9e7f1aa80d9532704aa716e6b9be644f598646204963ce80` |
| `ne_10m_populated_places.geojson` | `91fdec1d0d1efae4d152f4ce08f11263a7e66fc7ee7a08553f7d1060e3234cc6` |
| `geonames_cities5000.tsv` | `f289c5c285073bee4cdec6b9e15cb18db63fe68c7fc4bbd95a5fd38ce2fd0535` |

## License

City data adapted from [GeoNames](https://www.geonames.org/) under
[CC BY 4.0](https://creativecommons.org/licenses/by/4.0/).


Natural Earth data is in the public domain. Full terms in `LICENSE` in
this directory; canonical text at https://www.naturalearthdata.com/about/terms-of-use/.
