"""MLS signals: Ottawa food-business listings from the listing engine's VOW
mirror (POST /v1/vow/search), plus a one-time CSV export from the MLS
website for the history PropTx doesn't keep.

PropTx's VOW feed has no expired, terminated or closed commercial listings:
they just disappear. The engine marks a listing that disappears "gone" and
dates it, so:
  gone while Active                -> came off the market unsold (HOT)
  gone while Active Under Contract -> probably sold (a new owner)

PropTx VOW data: for Mert's own prospecting. The files this writes stay in
data/ (gitignored) and are never published.
"""

import csv
import json
import os
import re
import urllib.error
import urllib.parse
import urllib.request
from datetime import date, datetime, timedelta

from . import address

# PropTx BusinessType values that are food service (checked 2026-12-13).
FOOD_TYPES = [
    "Restaurant", "Cafe", "Bar/Tavern/Pub", "Pub", "Fast Food/Takeout", "Pizzeria", "Coffee/Donut Shop",
    "Bakery", "Delicatessen", "Caterer/Cafeteria", "Cafeteria", "Food Court Outlet", "Hospitality/Food Related",
]

FIELDS = [
    "ListingKey", "ListingId", "StandardStatus", "MlsStatus", "TransactionType", "PropertyType", "PropertySubType",
    "BusinessType", "BusinessName", "UnparsedAddress", "StreetNumber", "StreetName", "StreetSuffix", "UnitNumber",
    "ListPrice", "ListingContractDate", "ExpirationDate", "DaysOnMarket", "ListOfficeName", "ModificationTimestamp",
]

OFF_MARKET = {"expired", "terminated", "suspended", "withdrawn", "cancelled", "canceled"}

HOT, WARM, SOLD = "HOT", "WARM", "SOLD"


def from_engine(url=None, key=None, opener=None):
    """Every food-business listing in Ottawa, gone ones included."""
    url = (url or os.environ.get("LISTING_ENGINE_URL") or "https://alerts.mertmetin.ca").rstrip("/")
    key = key if key is not None else os.environ.get("LISTING_ENGINE_KEY", "")
    if not key:
        raise LookupError("LISTING_ENGINE_KEY is not set")
    body = {"business_types": FOOD_TYPES, "county": "Ottawa", "property_type": "Commercial",
            "include_gone": True, "fields": FIELDS}
    req = urllib.request.Request(url + "/v1/vow/search", data=json.dumps(body).encode(), method="POST", headers={
        "Authorization": "Bearer " + key, "Content-Type": "application/json", "Accept": "application/json",
        "User-Agent": "resto-farm/1"})
    try:
        with (opener or urllib.request.urlopen)(req, timeout=60) as r:
            data = json.loads(r.read())
    except urllib.error.HTTPError as e:
        raise LookupError(f"listing engine returned {e.code}: {e.read()[:200].decode('utf-8', 'replace')}")
    except urllib.error.URLError as e:
        raise LookupError(f"could not reach the listing engine: {e.reason}")
    if data.get("truncated"):
        raise LookupError("the engine cut the answer short (over 5,000 listings)")
    return data.get("listings", [])


def from_proptx_commercial(token, url="https://query.ampre.ca/odata", opener=None):
    """Active and conditional Ottawa commercial listings straight from PropTx,
    for the daily owner-sale check on the Mac (where the VOW token is in
    Keychain). Two pages; a quarter second apart, like the engine's client."""
    import time
    out, last = [], ""
    sel = ",".join(["ListingKey", "StandardStatus", "MlsStatus", "TransactionType", "BusinessType", "UnparsedAddress",
                    "StreetNumber", "StreetName", "StreetSuffix", "UnitNumber", "ListPrice", "ListOfficeName"])
    while True:
        f = ("CountyOrParish eq 'Ottawa' and PropertyType eq 'Commercial' and "
             "(StandardStatus eq 'Active' or StandardStatus eq 'Active Under Contract')")
        if last:
            f += f" and ListingKey gt '{last}'"
        q = urllib.parse.urlencode({"$filter": f, "$select": sel, "$orderby": "ListingKey", "$top": 1000}).replace("+", "%20")
        req = urllib.request.Request(f"{url}/Property?{q}", headers={
            "Authorization": "Bearer " + token, "Accept": "application/json",
            "User-Agent": "listing-alerts/1 (+https://github.com/mertmetin/listing-alerts)"})
        try:
            with (opener or urllib.request.urlopen)(req, timeout=60) as r:
                rows = json.loads(r.read()).get("value", [])
        except urllib.error.HTTPError as e:
            raise LookupError(f"PropTx returned {e.code}")
        except urllib.error.URLError as e:
            raise LookupError(f"could not reach PropTx: {e.reason}")
        out += rows
        if len(rows) < 1000:
            return out
        last = rows[-1]["ListingKey"]
        time.sleep(0.25)


def from_json(path):
    """PropTx-shaped records from a file: a JSON array, {"listings": [...]},
    or one JSON object per line. For tests and one-off pulls."""
    text = open(path, encoding="utf-8").read().strip()
    if text.startswith("["):
        return json.loads(text)
    if text.startswith("{") and "\n" not in text:
        return json.loads(text).get("listings", [])
    return [json.loads(line) for line in text.splitlines() if line.strip()]


# Column names an MLS export may use, per PropTx field.
CSV_COLUMNS = {
    "ListingKey": ["mls#", "mls #", "mls number", "mls", "listing id", "ml#"],
    "MlsStatus": ["status", "mls status", "last status"],
    "TransactionType": ["sale/lease", "transaction", "transaction type", "s/l"],
    "BusinessType": ["business type", "type of business", "business"],
    "BusinessName": ["business name"],
    "UnparsedAddress": ["address", "full address", "street address"],
    "UnitNumber": ["unit", "unit #", "apt/unit"],
    "ListPrice": ["list price", "price", "lp"],
    "ListingContractDate": ["list date", "listing date", "contract date"],
    "ExpirationDate": ["expiry date", "expiration date", "expiry", "off market date", "terminated date",
                       "suspended date", "status date", "unavailable date"],
    "DaysOnMarket": ["dom", "days on market", "cdom"],
    "ListOfficeName": ["list brokerage", "listing brokerage", "brokerage", "list office", "listing office"],
}


def _date(s):
    s = (s or "").strip()
    for text in (s, s.split(" ")[0]):
        for fmt in ("%Y-%m-%d", "%m/%d/%Y", "%Y/%m/%d", "%b %d, %Y", "%d-%b-%Y"):
            try:
                return datetime.strptime(text, fmt).date().isoformat()
            except ValueError:
                continue
    m = re.match(r"(\d{4}-\d{2}-\d{2})", s)
    return m.group(1) if m else ""


def _num(s):
    s = re.sub(r"[^0-9.]", "", str(s or ""))
    try:
        return float(s) if s else None
    except ValueError:
        return None


def from_csv(path):
    """An MLS-website export (expired/terminated/suspended commercial) as
    PropTx-shaped records. Column names are matched loosely."""
    with open(path, newline="", encoding="utf-8-sig") as f:
        reader = csv.DictReader(f)
        heads = {h.strip().lower(): h for h in reader.fieldnames or []}
        pick = {field: next((heads[c] for c in names if c in heads), None) for field, names in CSV_COLUMNS.items()}
        if not pick["UnparsedAddress"] or not pick["MlsStatus"]:
            raise ValueError(f"{path}: need at least an address and a status column; found {list(heads)}")
        out = []
        for i, row in enumerate(reader):
            r = {field: (row.get(col) or "").strip() for field, col in pick.items() if col}
            r["ListingKey"] = r.get("ListingKey") or f"csv-{i}-{address.fold(r['UnparsedAddress'])[:40]}"
            r["BusinessType"] = [b.strip() for b in re.split(r"[;,|]", r.get("BusinessType", "")) if b.strip()]
            for d in ("ListingContractDate", "ExpirationDate"):
                if d in r:
                    r[d] = _date(r[d])
            r["ListPrice"] = _num(r.get("ListPrice"))
            dom = _num(r.get("DaysOnMarket"))
            r["DaysOnMarket"] = int(dom) if dom is not None else None
            tx = r.get("TransactionType", "").lower()
            r["TransactionType"] = "For Lease" if "lease" in tx or tx == "l" else "For Sale"
            r["PropertyType"] = "Commercial"
            out.append(r)
        return out


def is_food(rec):
    return bool(set(rec.get("BusinessType") or []) & set(FOOD_TYPES))


def classify(rec, today=None, months=24):
    """(signal, label, off_market_date) for one record; signal is HOT, WARM,
    SOLD or None (too old to matter)."""
    today = today or date.today()
    status = (rec.get("MlsStatus") or "").strip()
    std = (rec.get("StandardStatus") or "").strip()
    gone_at = (rec.get("_gone_at") or "")[:10]
    expires = (rec.get("ExpirationDate") or "")[:10]
    cutoff = (today - timedelta(days=round(months * 30.44))).isoformat()

    if rec.get("_gone"):
        if std == "Active Under Contract":
            return SOLD, f"{status or 'Conditional'}, then off the feed (probably sold)", gone_at
        if expires and gone_at and expires <= (date.fromisoformat(gone_at) + timedelta(days=3)).isoformat():
            label = "Expired (off the feed after its expiry date)"
        else:
            label = "Off market before expiry (terminated or suspended, probably)"
        return (HOT if gone_at >= cutoff else None), label, gone_at
    if status.lower() in OFF_MARKET or std.lower() in OFF_MARKET:
        when = expires or (rec.get("ModificationTimestamp") or "")[:10]
        return (HOT if not when or when >= cutoff else None), status or std, when
    if std == "Closed" or status.lower() in {"sold", "leased"}:
        return SOLD, status or "Sold", (rec.get("CloseDate") or "")[:10]
    if std in ("Active", "Active Under Contract") or status.lower() in {"new", "price change", "extension",
                                                                         "sold conditional", "leased conditional"}:
        return WARM, status or std, ""
    return None, status or std, ""


def normalize(rec, today=None):
    """One record as the farm stores it."""
    signal, label, off = classify(rec, today)
    key, unit, street = address.from_mls(rec)
    num = key.split(" ", 1)[0] if key else ""
    list_date = (rec.get("ListingContractDate") or "")[:10]
    dom = rec.get("DaysOnMarket")
    if dom is None and list_date:
        end = date.fromisoformat(off) if off else (today or date.today())
        dom = max(0, (end - date.fromisoformat(list_date)).days)
    return {
        "listing_key": rec.get("ListingKey") or "", "signal": signal, "label": label,
        "mls_status": rec.get("MlsStatus") or "", "standard_status": rec.get("StandardStatus") or "",
        "transaction": rec.get("TransactionType") or "", "business_type": ", ".join(rec.get("BusinessType") or []),
        "business_name": rec.get("BusinessName") or "", "address": rec.get("UnparsedAddress") or "",
        "addr_key": key, "unit": unit, "street": street, "number": num,
        "list_price": rec.get("ListPrice"), "list_date": list_date, "off_date": off, "dom": dom,
        "brokerage": rec.get("ListOfficeName") or "", "expires": (rec.get("ExpirationDate") or "")[:10],
    }
