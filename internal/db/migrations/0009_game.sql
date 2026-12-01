-- "Which sold for more?": a weekly game on mertmetin.ca. Each week holds
-- five pairs of similar Ottawa homes that sold; players pick the one that
-- sold for more. Pairs are frozen snapshots (the answer key never moves).
--
-- PropTx VOW data: served only to VOW sites, which show it only to
-- signed-in clients.
CREATE TABLE game_weeks (
    week      date PRIMARY KEY,           -- the Monday the week opens (America/Toronto)
    county    text        NOT NULL,
    seed      bigint      NOT NULL,       -- the picker's random seed, to reproduce a pick
    picked_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE game_pairs (
    week    date     NOT NULL REFERENCES game_weeks (week) ON DELETE CASCADE,
    pos     smallint NOT NULL,            -- 1..5, easiest first
    level   text     NOT NULL,            -- easy | medium | hard
    gap     numeric  NOT NULL,            -- (higher - lower) / lower sold price
    higher  text     NOT NULL CHECK (higher IN ('a', 'b')),
    a       jsonb    NOT NULL,            -- game.Home snapshot
    b       jsonb    NOT NULL,
    ai_pick text     CHECK (ai_pick IN ('a', 'b')), -- the valuation model's pick (later)
    PRIMARY KEY (week, pos)
);

-- A home appears in the game once, ever.
CREATE TABLE game_homes (
    listing_key text PRIMARY KEY,
    week        date     NOT NULL,
    pos         smallint NOT NULL,
    FOREIGN KEY (week, pos) REFERENCES game_pairs (week, pos) ON DELETE CASCADE
);
