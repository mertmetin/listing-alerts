-- Sold feed for VOW sites (GET /v1/sold/changes): every insert or real
-- update of a sold_listings row takes the next seq, so a site can follow
-- the archive with one number, like the listing hub's feed. The archive's
-- upsert skips stale re-reads (WHERE modified_at <=), so those don't bump it.
--
-- PropTx VOW data: served only to VOW sites, which show it only to
-- registered, signed-in clients.
CREATE SEQUENCE sold_listings_seq;
ALTER TABLE sold_listings ADD COLUMN seq bigint;

UPDATE sold_listings s SET seq = o.n
  FROM (SELECT listing_key, row_number() OVER (ORDER BY updated_at, listing_key) AS n FROM sold_listings) o
 WHERE o.listing_key = s.listing_key;
SELECT setval('sold_listings_seq', COALESCE((SELECT max(seq) FROM sold_listings), 0) + 1, false);

ALTER TABLE sold_listings ALTER COLUMN seq SET NOT NULL;
CREATE UNIQUE INDEX sold_listings_seq_idx ON sold_listings (seq);

CREATE FUNCTION sold_listings_bump_seq() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.seq := nextval('sold_listings_seq');
    RETURN NEW;
END $$;

CREATE TRIGGER sold_listings_seq_trg BEFORE INSERT OR UPDATE ON sold_listings
    FOR EACH ROW EXECUTE FUNCTION sold_listings_bump_seq();
