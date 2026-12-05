-- Off-market and history feeds for VOW sites (GET /v1/offmarket/changes and
-- GET /v1/history/changes), like the sold feed (0010): every insert or real
-- update takes the next seq, so a site can follow each table with one number.
--
-- PropTx VOW data: served only to VOW sites, which show it only to
-- registered, signed-in clients.

-- Off-market archive: the upsert skips stale re-reads (WHERE modified_at <=),
-- so those don't bump the seq.
CREATE SEQUENCE offmarket_listings_seq;
ALTER TABLE offmarket_listings ADD COLUMN seq bigint;

UPDATE offmarket_listings s SET seq = o.n
  FROM (SELECT listing_key, row_number() OVER (ORDER BY updated_at, listing_key) AS n FROM offmarket_listings) o
 WHERE o.listing_key = s.listing_key;
SELECT setval('offmarket_listings_seq', COALESCE((SELECT max(seq) FROM offmarket_listings), 0) + 1, false);

ALTER TABLE offmarket_listings ALTER COLUMN seq SET NOT NULL;
CREATE UNIQUE INDEX offmarket_listings_seq_idx ON offmarket_listings (seq);

CREATE FUNCTION offmarket_listings_bump_seq() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.seq := nextval('offmarket_listings_seq');
    RETURN NEW;
END $$;

CREATE TRIGGER offmarket_listings_seq_trg BEFORE INSERT OR UPDATE ON offmarket_listings
    FOR EACH ROW EXECUTE FUNCTION offmarket_listings_bump_seq();

-- Listing history: rows are only ever inserted (ON CONFLICT DO NOTHING), so
-- a default is enough.
CREATE SEQUENCE listing_history_seq;
ALTER TABLE listing_history ADD COLUMN seq bigint;

UPDATE listing_history h SET seq = o.n
  FROM (SELECT source, listing_key, at, row_number() OVER (ORDER BY recorded_at, at, listing_key) AS n FROM listing_history) o
 WHERE o.source = h.source AND o.listing_key = h.listing_key AND o.at = h.at;
SELECT setval('listing_history_seq', COALESCE((SELECT max(seq) FROM listing_history), 0) + 1, false);

ALTER TABLE listing_history ALTER COLUMN seq SET DEFAULT nextval('listing_history_seq');
ALTER TABLE listing_history ALTER COLUMN seq SET NOT NULL;
CREATE UNIQUE INDEX listing_history_seq_idx ON listing_history (seq);
