"""Rebuild the offline gazetteer as described in PROVENANCE.md."""
import csv
import gzip
import io
import json
from pathlib import Path
from zipfile import ZipFile

import shapefile

languages = "en ar bn de el es fa fr he hi hu id it ja ko nl pl pt ru sv tr uk ur vi zh zht".split()


def rows(archive):
    with ZipFile(archive + ".zip") as source:
        with source.open(archive + ".txt") as stream:
            yield from csv.reader(io.TextIOWrapper(stream, encoding="utf-8"), delimiter="\t", quoting=csv.QUOTE_NONE)


def compress(path, data):
    path.write_bytes(gzip.compress(data, compresslevel=9, mtime=0))
    print(path, len(data), path.stat().st_size)


def polygons(layer, field):
    base = "ne_10m_" + layer
    path = Path(base + ".geojson.gz")
    collection = json.loads(gzip.decompress(path.read_bytes()))
    with ZipFile(base + ".zip") as archive:
        db = shapefile.Reader(dbf=io.BytesIO(archive.read(base + ".dbf")))
        for record, feature in zip(db.iterRecords(), collection["features"], strict=True):
            row = {key.lower(): value for key, value in record.as_dict().items()}
            props = feature["properties"]
            assert (props.get("name") or props.get("NAME") or "") == row["name"]
            props["place_id"] = row[field]
            for lang in languages:
                if name := row.get("name_" + lang):
                    props["name_" + lang] = name
    compress(path, json.dumps(collection, separators=(",", ":"), ensure_ascii=False).encode())


def cities():
    # Exclude neighborhoods, abandoned places and groups of settlements.
    names = {row[0]: {} for row in rows("cities5000") if row[7] in
             {"PPL", "PPLA", "PPLA2", "PPLA3", "PPLA4", "PPLA5", "PPLC"}}
    for _, key, lang, name, preferred, short, colloquial, historic, *_ in rows("alternateNamesV2"):
        if key not in names or lang not in languages or short or colloquial or historic:
            continue
        if preferred or lang not in names[key]:
            names[key][lang] = name
    # Use the Natural Earth language where the GeoNames translation is missing.
    with ZipFile("ne_10m_populated_places.zip") as archive:
        db = shapefile.Reader(dbf=io.BytesIO(archive.read("ne_10m_populated_places.dbf")))
        for record in db.iterRecords():
            key = str(record["GEONAMESID"])
            if key in names:
                for lang in languages:
                    if name := record["NAME_" + lang.upper()]:
                        names[key].setdefault(lang, name)
    output = io.StringIO()
    for row in rows("cities5000"):
        if (key := row[0]) not in names:
            continue
        values = [names[key].get(lang, "") for lang in languages]
        values[0] = values[0] or row[1]
        fields = [key, row[4], row[5], row[14], row[1], values[0], *(v if v != values[0] else "" for v in values[1:])]
        assert not any("\t" in f or "\n" in f for f in fields)
        output.write("\t".join(fields)+"\n")
    compress(Path("geonames_cities5000.tsv.gz"), output.getvalue().encode())


polygons("admin_0_countries", "adm0_a3")
polygons("admin_1_states_provinces", "adm1_code")
cities()
