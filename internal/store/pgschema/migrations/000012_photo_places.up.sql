ALTER TABLE {{schema}}.photo_technical_metadata
    ADD COLUMN place_city_id TEXT COLLATE "C",
    ADD COLUMN place_region_id TEXT COLLATE "C",
    ADD COLUMN place_country_id TEXT COLLATE "C";

CREATE INDEX photo_technical_metadata_city
    ON {{schema}}.photo_technical_metadata(place_city_id);
CREATE INDEX photo_technical_metadata_region
    ON {{schema}}.photo_technical_metadata(place_region_id);
CREATE INDEX photo_technical_metadata_country
    ON {{schema}}.photo_technical_metadata(place_country_id);
