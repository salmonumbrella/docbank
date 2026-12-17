CREATE INDEX photo_technical_metadata_point
    ON {{schema}}.photo_technical_metadata USING gist (point(longitude, latitude));
