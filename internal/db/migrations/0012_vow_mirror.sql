-- VOW mirror for the market reports: every listing PropTx's VOW feed has in
-- scope (Ottawa by default), in any status: for sale and for lease, active,
-- sold, leased, expired. The reports used to ask PropTx these questions
-- themselves ("what sold on these streets?"); now they ask this table
-- (POST /v1/vow/search). A later version of a listing replaces the row.
--
-- PropTx VOW data: served only to VOW sites, which show it only to
-- registered, signed-in clients.
CREATE TABLE vow_listings (
    listing_key     text PRIMARY KEY,
    county          text        NOT NULL DEFAULT '',
    standard_status text        NOT NULL DEFAULT '', -- Active, Closed, Expired, ...
    transaction     text        NOT NULL DEFAULT '', -- For Sale, For Lease
    city_region     text        NOT NULL DEFAULT '',
    address         text        NOT NULL DEFAULT '', -- UnparsedAddress, lower case (street searches)
    close_date      date,
    modified_at     timestamptz NOT NULL,
    -- An active listing PropTx no longer returns (removed, or no longer displayable).
    gone            boolean     NOT NULL DEFAULT false,
    record          jsonb       NOT NULL,            -- the RESO fields as PropTx sent them
    first_seen      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX vow_listings_status ON vow_listings (standard_status, transaction, close_date);
CREATE INDEX vow_listings_region ON vow_listings (city_region);

-- Sync position of the mirror (a reso.Cursor as JSON).
CREATE TABLE vow_state (
    k text PRIMARY KEY,
    v text NOT NULL
);
