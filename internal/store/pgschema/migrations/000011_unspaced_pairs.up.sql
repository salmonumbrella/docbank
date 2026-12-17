-- Same script ranges as query.UnspacedRune. Keep distinct pairs for GIN
-- independently of the native vector size limit. Never truncate a run.
CREATE FUNCTION {{schema}}.lexical_pairs(value TEXT) RETURNS TEXT[]
LANGUAGE SQL IMMUTABLE PARALLEL SAFE
RETURN ARRAY(
    SELECT DISTINCT lpad(to_hex(ascii(first_char)),5,'0') || lpad(to_hex(ascii(next_char)),5,'0')
    FROM regexp_matches(value COLLATE "C", U&'[\0E01-\0E3A\0E40-\0E5B\1100-\11FF\2E80-\2E99\2E9B-\2EF3\2F00-\2FD5'
        '\3005\3007\3021-\3029\302E-\302F\3038-\303B\3041-\3096'
        '\3099-\309A\309D-\309F\30A1-\30FA\30FC-\30FF\3131-\318E\31F0-\321E\3260-\327E'
        '\32D0-\32FE\3300-\3357\3400-\4DBF\4E00-\9FFF\A960-\A97C\AC00-\D7A3'
        '\D7B0-\D7C6\D7CB-\D7FB\F900-\FA6D\FA70-\FAD9\FF66-\FF6F\FF71-\FF9D'
        '\FFA0-\FFBE\FFC2-\FFC7\FFCA-\FFCF\FFD2-\FFD7\FFDA-\FFDC\+016FE2-\+016FE3'
        '\+016FF0-\+016FF6\+01AFF0-\+01AFF3\+01AFF5-\+01AFFB\+01AFFD-\+01AFFE\+01B000-\+01B122\+01B132'
        '\+01B150-\+01B152\+01B155\+01B164-\+01B167\+01F200\+020000-\+02A6DF\+02A700-\+02B81D'
        '\+02B820-\+02CEAD\+02CEB0-\+02EBE0\+02EBF0-\+02EE5D\+02F800-\+02FA1D\+030000-\+03134A\+031350-\+033479]{2,}', 'g') AS run(chars)
    CROSS JOIN LATERAL (
        SELECT ch AS first_char, lead(ch) OVER (ORDER BY pos) AS next_char
        FROM string_to_table(run.chars[1], NULL) WITH ORDINALITY AS letters(ch,pos)
    ) AS adjacent
    WHERE next_char IS NOT NULL
);

ALTER TABLE {{schema}}.extracted_text
    ADD COLUMN search_pairs TEXT[] COLLATE "C" GENERATED ALWAYS AS ({{schema}}.lexical_pairs(search_text)) STORED;
ALTER TABLE {{schema}}.rendition_lexical_index
    ADD COLUMN search_pairs TEXT[] COLLATE "C" GENERATED ALWAYS AS ({{schema}}.lexical_pairs(search_text)) STORED;

CREATE INDEX extracted_text_pairs ON {{schema}}.extracted_text USING GIN (search_pairs);
CREATE INDEX rendition_lexical_index_pairs ON {{schema}}.rendition_lexical_index USING GIN (search_pairs);
