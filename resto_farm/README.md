# Restaurant farm

A monthly list of independent restaurants along a few Ottawa streets, each
scored 0–100 for how likely the owner is to sell or lease, ready to import
into Follow Up Boss. It is for a realtor's own prospecting: it **never sends
email, mail or texts and never writes to Follow Up Boss**. It only writes files.

```
python -m resto_farm plan                # circles and expected Google calls, no API calls
python -m resto_farm run --dry-run       # first corridor, at most 5 Google calls
python -m resto_farm run                 # the monthly run
python -m resto_farm import-mls FILE.csv # one-time MLS history (see below)
```

Run it from the repository root, using Python 3.11 or newer. It needs only the standard library.

## What it needs

| Variable | What |
|---|---|
| `GOOGLE_PLACES_API_KEY` | Google Places API (New) key. Restrict it to the Places API in the Cloud console. |
| `LISTING_ENGINE_KEY` | An engine API key for a VOW site (`apikey -site mertmetin -label "resto farm"`). |
| `LISTING_ENGINE_URL` | Optional. Defaults to `https://alerts.mertmetin.ca`. |
| `RESTO_FARM_DATA` | Optional. Defaults to `data/resto_farm/`, which is gitignored. |

Keys come only from the environment. Nothing writes, logs or caches them.

## What a run does

1. **Restaurants.** For each corridor in `config/corridors.toml`, it runs a Places
   Nearby Search (types `restaurant`, `cafe`, `bar`, `meal_takeaway`) in 400 m
   circles every 500 m along the street. Google returns at most 20 places a
   search, so a full circle is split into four smaller ones, down to 100 m.
   Places more than 150 m from the street are dropped.
2. **Chains.** A name is left out when it starts with an entry in
   `config/chains.txt`, or when it shows up 3+ times on the corridors or across
   Ottawa (checked with one Text Search per name, cached for 90 days).
3. **MLS.** It fetches every Ottawa commercial listing with a food-service
   `BusinessType` from the listing engine, including listings that have
   disappeared from the feed (see below). It also adds anything loaded with
   `import-mls`. A listing is on a corridor when its street and civic number
   fall inside the corridor's `streets` and `numbers`.
4. **Match.** MLS listings and restaurants are matched by normalized address:
   unit numbers, Rd/Road/chemin, Blvd/boulevard, Saint/St/Ste, accents, and
   French and English word order ("boulevard Saint-Joseph" = "St. Joseph
   Blvd"). When a civic number holds several restaurants (a plaza) and the
   unit doesn't settle it, every restaurant there is a possible match, at half
   weight.
5. **Score**, **save a dated snapshot** in SQLite (`farm.db`), **compare with
   the last real run**, and write `out/restaurant_farm_YYYY-MM.csv` and `.md`.

## Score

| Signal | Points | Why |
|---|---:|---|
| Expired, terminated, suspended or withdrawn MLS listing at this address in the last 24 months | +50 | The owner already tried to sell or lease and it didn't happen. This is the strongest sign, so the restaurant is tagged **HOT**. |
| Same, but at a plaza address where the unit is unclear | +25 | Likely, but check which unit. Also tagged HOT. |
| Listed right now (Active, New, Price Change, Extension, Conditional) | held out | The owner is under a listing agreement with another brokerage and **must not be approached**. The restaurant is left out of the CSV and goes on the summary's watch list ("Listed now: watch, don't contact") with its expiry date. When the listing ends unsold, the next run scores it HOT and puts it back in the CSV. |
| A unit at the same plaza address is listed, unit unclear | 0 | Stays in the CSV with a note to check it isn't this restaurant before contacting. |
| Google: temporarily closed | +25 | Closures often come before a sale, or before a lease being given up. |
| Rating under 3.8, or down 0.1+ since last run | +10 | A struggling business. |
| At most 1 new Google review since last run | +10 | Few customers, or the owner has stopped caring. Needs two runs. |
| Different restaurant at this address than in an earlier run | 0, tag **NEW_OWNER** | New owners rarely sell soon, but they may need a lease, and the previous owner just exited. |
| MLS listing went conditional, then disappeared | 0, tag **NEW_OWNER** | Probably sold. |

Points add up to a maximum of 100. The weights are constants at the top of `score.py`. Every CSV row's
Notes column says what it scored and why.

CSV columns (Follow Up Boss import): `Name` (the business), `Address`, `Phone`,
`Website`, `Tags` (`Resto-Farm`, the corridor, and HOT / NEW_OWNER),
`Score`, `Notes`. Chains, permanently closed places and **restaurants listed
right now** are left out.

## Monthly changes

The summary starts with what changed since the last complete, non-dry run:
newly expired or off-market listings, newly listed ones, places Google now
shows as closed, renamed places, places that disappeared from Google, and new
places. Only corridors searched in both runs are compared. A run that hit its
Google call budget (`--max-calls`, default 800) is saved but never used as the
comparison.

## PropTx has no commercial history

PropTx's VOW feed does not keep expired, terminated, suspended or closed
**commercial** listings (it does for residential). It only has active and
conditional ones. When a commercial listing ends, it simply disappears. The
engine's VOW mirror now notices that and dates it (`gone_at`):

- it disappeared while active, after its expiry date: **Expired**;
- it disappeared while active, before its expiry date: **terminated or suspended, probably**;
- it disappeared while conditional: **probably sold** (NEW_OWNER).

So the HOT signal from the feed starts on the day the engine change is
deployed. For the 24 months before that, export a CSV once from the MLS
website (Ottawa, Commercial, restaurant business types, status Expired /
Terminated / Suspended, last 24 months) and load it:

```
python -m resto_farm import-mls ~/Downloads/expired-restaurants.csv
```

Column names are matched loosely (MLS#, Address, Status, List Price, List
Date, Expiry Date, DOM, List Brokerage, Business Type, Sale/Lease).

## Cost

`plan` shows the circles. For the four starting corridors that's 44 circles,
plus splits where restaurants are dense. Nearby Search with phone, website,
rating and hours is billed as Google's Enterprise tier, and the chain check as
Text Search Pro. List prices and free calls a month are in `places.py`
(`PRICES`); check them against the Cloud console. Each run logs calls, cache
hits, list cost and cost after the free tier to the summary and to
`logs/YYYY-MM-DD.log`. Answers are cached for 25 days, so a second run in the
same month costs nothing (`--refresh` ignores the cache).

## Adding a corridor

Copy a `[[corridor]]` block in `config/corridors.toml`. For `line`, drop a pin
every few hundred metres along the street in Google Maps and copy the
coordinates. Also set `streets` (the name without Rd/Blvd) and `numbers` (the
civic number range). Run `plan`, then a `--dry-run --corridor "Name"`.

## Scheduling

On the first of each month:

```
0 7 1 * * cd /path/to/listing-alerts && set -a && . ~/.config/resto-farm.env && set +a && python3 -m resto_farm run
```

Keep the two keys in `~/.config/resto-farm.env` (mode 600), not in the crontab.
Add the line by hand with `crontab -e`, and back up the crontab first.

## Data rules

The MLS data is PropTx VOW data, for the realtor's own use. Everything the
tool writes stays under `data/` (gitignored). Don't commit or publish the CSVs,
summaries or `farm.db`.

## Tests

```
python3 -m unittest discover -s resto_farm/tests -t .
```

Google and the engine are faked. There are no network calls.
