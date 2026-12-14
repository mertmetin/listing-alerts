"""python3 -m unittest discover -s resto_farm/tests -t .   (from the repo root)

No network: Google and the engine are faked."""

import csv
import io
import json
import os
import tempfile
import unittest
from datetime import date
from pathlib import Path
from unittest import mock

from resto_farm import address, cli, geo, mls, score


class AddressTest(unittest.TestCase):
    def test_same_door_same_key(self):
        same = ["3940 Innes Road F02, Orleans - Convent Glen and Area, ON K1W 1K9", "F02-3940 Innes Rd, Orléans, ON",
                "3940 chemin Innes, unité F02", "3940 Innes Rd Unit F2", "3940 Innes Rd #F02"]
        self.assertEqual({address.parse_line(s) for s in same}, {("3940", "innes", "f2")})

    def test_french_and_english_streets(self):
        pairs = [("boulevard Saint-Joseph", "St. Joseph Blvd"), ("chemin de Montréal", "Montreal Road"),
                 ("rue Bank", "Bank Street"), ("Bank St", "BANK"), ("Ste-Anne Ave", "avenue Sainte-Anne")]
        for a, b in pairs:
            self.assertEqual(address.street_key(a), address.street_key(b), (a, b))

    def test_structured_mls_fields_win(self):
        rec = {"StreetNumber": "288", "StreetName": "Bank", "StreetSuffix": "Street", "UnitNumber": "2",
               "UnparsedAddress": "something else entirely"}
        self.assertEqual(address.from_mls(rec), ("288 bank", "2", "bank"))

    def test_place_components(self):
        p = {"addressComponents": [{"longText": "F02", "types": ["subpremise"]},
                                   {"longText": "3940", "types": ["street_number"]},
                                   {"longText": "Innes Road", "shortText": "Innes Rd", "types": ["route"]}]}
        self.assertEqual(address.from_place(p), ("3940 innes", "f2", "innes"))

    def test_name_key(self):
        self.assertEqual(address.name_key("Tim Hortons #4021"), "tim hortons")
        self.assertEqual(address.name_key("McDonald's"), address.name_key("Mcdonalds"))


class GeoTest(unittest.TestCase):
    def test_centres_cover_the_line(self):
        line = [(45.40, -75.70), (45.42, -75.70)]  # about 2.2 km north
        c = geo.centres(line, 500)
        self.assertEqual(c[0], line[0])
        self.assertLess(geo.metres(c[-1], line[-1]), 130)
        for a, b in zip(c, c[1:]):
            self.assertLessEqual(geo.metres(a, b), 501)

    def test_split_covers_the_circle(self):
        centre, r = (45.4, -75.7), 400
        subs = geo.split(centre, r)
        for bearing in range(0, 360, 15):
            import math
            p = geo.offset(centre, r * 0.99 * math.cos(math.radians(bearing)), r * 0.99 * math.sin(math.radians(bearing)))
            self.assertTrue(any(geo.metres(p, c) <= rr for c, rr in subs), bearing)

    def test_distance_to_line(self):
        line = [(45.40, -75.70), (45.42, -75.70)]
        self.assertLess(geo.distance_to_line((45.41, -75.70), line), 1)
        self.assertAlmostEqual(geo.distance_to_line(geo.offset((45.41, -75.70), 0, 100), line), 100, delta=1)


class MLSTest(unittest.TestCase):
    today = date(2026, 12, 13)

    def test_gone_active_is_hot(self):
        r = {"_gone": True, "_gone_at": "2026-11-30T10:00:00Z", "StandardStatus": "Active", "MlsStatus": "New",
             "ExpirationDate": "2026-11-29"}
        sig, label, off = mls.classify(r, self.today)
        self.assertEqual((sig, off), (mls.HOT, "2026-11-30"))
        self.assertIn("Expired", label)
        r["ExpirationDate"] = "2027-03-31"
        self.assertIn("terminated", mls.classify(r, self.today)[1])

    def test_gone_conditional_is_sold(self):
        r = {"_gone": True, "_gone_at": "2026-12-01", "StandardStatus": "Active Under Contract", "MlsStatus": "Sold Conditional"}
        self.assertEqual(mls.classify(r, self.today)[0], mls.SOLD)

    def test_old_expiry_is_ignored(self):
        r = {"MlsStatus": "Expired", "ExpirationDate": "2023-01-01"}
        self.assertIsNone(mls.classify(r, self.today)[0])
        r["ExpirationDate"] = "2025-06-01"
        self.assertEqual(mls.classify(r, self.today)[0], mls.HOT)

    def test_active_is_warm(self):
        self.assertEqual(mls.classify({"StandardStatus": "Active", "MlsStatus": "Price Change"}, self.today)[0], mls.WARM)

    def test_csv_export(self):
        with tempfile.TemporaryDirectory() as d:
            p = Path(d) / "x.csv"
            p.write_text("MLS#,Address,Status,List Price,List Date,Expiry Date,DOM,List Brokerage,Business Type,Sale/Lease\n"
                         "X123,\"1750 St. Joseph Blvd, Orleans\",Expired,\"$349,000\",03/01/2025,09/01/2025,184,Some Realty,Restaurant,Sale\n")
            recs = mls.from_csv(p)
        self.assertEqual(recs[0]["ListPrice"], 349000.0)
        self.assertEqual(recs[0]["ExpirationDate"], "2025-09-01")
        m = mls.normalize(recs[0], self.today)
        self.assertEqual((m["signal"], m["addr_key"], m["dom"]), (mls.HOT, "1750 st joseph", 184))


def place(pid, name, num, street, unit="", lat=45.41, lng=-75.70, rating=4.5, count=100, status="OPERATIONAL"):
    comps = [{"longText": num, "types": ["street_number"]}, {"longText": street, "types": ["route"]}]
    if unit:
        comps.append({"longText": unit, "types": ["subpremise"]})
    return {"id": pid, "displayName": {"text": name}, "formattedAddress": f"{num} {street}, Ottawa, ON, Canada",
            "addressComponents": comps, "location": {"latitude": lat, "longitude": lng}, "rating": rating,
            "userRatingCount": count, "businessStatus": status, "nationalPhoneNumber": "(613) 555-0100"}


class FakeGoogle:
    """Every circle sees the same places; Text Search finds one of each name."""

    def __init__(self, places):
        self.places, self.calls = places, []

    def __call__(self, req, timeout=None):
        body = json.loads(req.data)
        self.calls.append(req.full_url)
        if "searchText" in req.full_url:
            out = {"places": [{"id": "t", "displayName": {"text": body["textQuery"]}}]}
        else:
            out = {"places": self.places}
        return mock.MagicMock(__enter__=lambda s: io.BytesIO(json.dumps(out).encode()), __exit__=lambda *a: False)


class PipelineTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self.tmp.name)
        (self.dir / "corridors.toml").write_text(
            '[defaults]\ncircle_radius_m = 400\ncircle_spacing_m = 500\nmin_radius_m = 100\nmax_offset_m = 150\n'
            '[[corridor]]\nname = "Bank St"\nstreets = ["bank"]\nnumbers = [1, 2000]\n'
            'line = [[45.40, -75.70], [45.42, -75.70]]\n')
        (self.dir / "chains.txt").write_text("Tim Hortons\n")
        env = mock.patch.dict(os.environ, {"GOOGLE_PLACES_API_KEY": "test-key"})
        env.start()
        self.addCleanup(env.stop)
        data = mock.patch.object(cli, "DATA", self.dir / "data")
        data.start()
        self.addCleanup(data.stop)

    def tearDown(self):
        self.tmp.cleanup()

    def run_farm(self, google, mls_rows, month, *extra):
        f = self.dir / f"mls-{month}.jsonl"
        f.write_text("\n".join(json.dumps(r) for r in mls_rows))
        with mock.patch("urllib.request.urlopen", google):
            cli.main(["--config", str(self.dir / "corridors.toml"), "--chains", str(self.dir / "chains.txt"),
                      "run", "--month", month, "--mls-file", str(f), "--refresh", *extra])
        stem = f"restaurant_farm_{month}" + ("-dryrun" if "--dry-run" in extra else "")
        with open(self.dir / "data" / "out" / f"{stem}.csv", newline="") as fh:
            rows = {r["Name"]: r for r in csv.DictReader(fh)}
        return rows, (self.dir / "data" / "out" / f"{stem}.md").read_text()

    def test_two_months(self):
        food = ["Restaurant"]
        p1 = [place("a", "Mama's Kitchen", "100", "Bank Street"),
              place("b", "Pho Bank", "200", "Bank Street", rating=3.5),
              place("c", "Tim Hortons", "300", "Bank Street"),
              place("d", "Far Away Diner", "400", "Bank Street", lng=-75.69),  # ~800 m off the line
              place("e", "Plaza Sushi", "500", "Bank Street", unit="1"),
              place("f", "Plaza Thai", "500", "Bank Street", unit="2"),
              place("h", "Listed Bistro", "600", "Bank Street")]
        listed = {"ListingKey": "X6", "StandardStatus": "Active", "MlsStatus": "Price Change", "BusinessType": ["Restaurant"],
                  "UnparsedAddress": "600 Bank Street, Glebe, ON", "TransactionType": "For Sale", "ListPrice": 180000,
                  "ExpirationDate": "2026-12-31", "ListOfficeName": "Other Realty"}
        m1 = [{"ListingKey": "X1", "StandardStatus": "Active", "MlsStatus": "Expired", "ExpirationDate": "2026-10-01",
               "BusinessType": food, "StreetNumber": "100", "StreetName": "Bank", "StreetSuffix": "St",
               "TransactionType": "For Sale", "ListPrice": 250000, "ListOfficeName": "Some Realty"},
              {"ListingKey": "X2", "StandardStatus": "Active", "MlsStatus": "New", "BusinessType": food,
               "UnparsedAddress": "500 Bank Street, Glebe, ON", "TransactionType": "For Lease", "ListPrice": 1},
              {"ListingKey": "X3", "StandardStatus": "Active", "MlsStatus": "New", "BusinessType": ["Professional Office"],
               "UnparsedAddress": "100 Bank Street, Glebe, ON"},
              {"ListingKey": "X4", "StandardStatus": "Active", "MlsStatus": "New", "BusinessType": food,
               "UnparsedAddress": "900 Bank Street, Glebe, ON", "TransactionType": "For Sale"}, listed]
        g = FakeGoogle(p1)
        rows, summary = self.run_farm(g, m1, "2026-12")
        self.assertNotIn("Tim Hortons", rows)
        self.assertNotIn("Far Away Diner", rows)
        self.assertEqual(rows["Mama's Kitchen"]["Score"], "50")
        self.assertIn("HOT", rows["Mama's Kitchen"]["Tags"])
        self.assertIn("Resto-Farm, Bank St", rows["Mama's Kitchen"]["Tags"])
        self.assertEqual(rows["Pho Bank"]["Score"], "10")              # low rating
        # Listed: never in the CSV, only on the watch list with its expiry.
        self.assertNotIn("Listed Bistro", rows)
        self.assertNotIn("WARM", "".join(r["Tags"] for r in rows.values()))
        self.assertIn("Listed now: watch, don't contact", summary)
        self.assertIn("| 2026-12-31 | 600 Bank Street |", summary)
        self.assertIn("900 Bank Street", summary)                       # listed, no restaurant matched: watch list
        # Plaza: a unit is listed but which one is unclear, so both stay, with a warning.
        self.assertIn("unit unclear", rows["Plaza Sushi"]["Notes"])
        self.assertIn("unit unclear", rows["Plaza Thai"]["Notes"])
        self.assertEqual(rows["Plaza Sushi"]["Score"], "0")
        self.assertIn("First run", summary)
        self.assertIn("nearby_enterprise", summary)

        # Next month: a is quiet, b renamed, Plaza Thai replaced, a new expiry at 200.
        p2 = [place("a", "Mama's Kitchen", "100", "Bank Street", count=101),
              place("b", "Pho Bank Express", "200", "Bank Street", rating=3.5, count=130),
              place("g", "Thai Express Plaza", "500", "Bank Street", unit="2"),
              place("e", "Plaza Sushi", "500", "Bank Street", unit="1", status="CLOSED_TEMPORARILY"),
              place("h", "Listed Bistro", "600", "Bank Street")]
        # Listed Bistro's listing ran out unsold and left the feed.
        m2 = [m for m in m1 if m is not listed] + [
            dict(listed, _gone=True, _gone_at="2027-01-01T08:00:00Z"),
            {"ListingKey": "X5", "StandardStatus": "Active", "MlsStatus": "New", "BusinessType": food,
             "_gone": True, "_gone_at": "2026-12-20T00:00:00Z", "ExpirationDate": "2027-06-01",
             "UnparsedAddress": "200 Bank Street, Glebe, ON", "TransactionType": "For Sale"}]
        rows, summary = self.run_farm(FakeGoogle(p2), m2, "2027-01")
        self.assertEqual(rows["Listed Bistro"]["Score"], "60")          # back in the CSV: expired 50 + quiet 10
        self.assertIn("HOT", rows["Listed Bistro"]["Tags"])
        self.assertIn("Expired", rows["Listed Bistro"]["Notes"])
        self.assertIn("quiet", rows["Mama's Kitchen"]["Notes"])
        self.assertEqual(rows["Mama's Kitchen"]["Score"], "60")
        self.assertIn("NEW_OWNER", rows["Thai Express Plaza"]["Tags"])
        self.assertIn("was Plaza Thai", rows["Thai Express Plaza"]["Notes"])
        self.assertIn("HOT", rows["Pho Bank Express"]["Tags"])
        for text in ("Renamed", "Pho Bank -> Pho Bank Express", "Disappeared", "Plaza Thai", "Newly closed",
                     "Newly expired", "200 Bank Street"):
            self.assertIn(text, summary)

    def test_dry_run_is_small_and_never_compared(self):
        g = FakeGoogle([place("a", "Mama's Kitchen", "100", "Bank Street")])
        self.run_farm(g, [], "2026-12", "--dry-run", "--sample", "2")
        self.assertLessEqual(len(g.calls), 2)
        _, summary = self.run_farm(FakeGoogle([]), [], "2026-12")
        self.assertIn("First run", summary)  # the dry run doesn't count as a previous run


class FsboTest(unittest.TestCase):
    """Owner sales on Kijiji: represented ads, MLS matches and non-businesses drop out."""

    def page(self, listings, profiles=()):
        state = {f"StandardListing:{l['id']}": l for l in listings}
        state.update({f"StandardProfileV2:{p['id']}": p for p in profiles})
        data = {"props": {"pageProps": {"__APOLLO_STATE__": state}}}
        return f'<html><script id="__NEXT_DATA__" type="application/json">{json.dumps(data)}</script></html>'

    def ad(self, i, title, desc, seller="FSBO", amount=None, where="Ottawa, ON"):
        price = {"amount": amount * 100} if amount else {"type": "GIVE_AWAY"}
        return {"id": str(i), "title": title, "description": desc, "url": f"https://www.kijiji.ca/v-x/ottawa/a/{i}",
                "posterInfo": {"posterId": f"p{i}", "sellerType": seller}, "price": price, "status": "ACTIVE",
                "location": {"address": where}, "activationDate": "2026-12-01T00:00:00Z", "metrics": {"views": 10}}

    def test_only_unrepresented_restaurant_sales_once(self):
        from resto_farm import fsbo
        ads = [
            self.ad(1, "ESTABLISHED PIZZERIA FOR SALE", "Golden Crust, 1730 Montréal Road. Dine-in seating, "
                    "loyal customer base, lease 4 years. Asking Price: $85,000. No agents please."),
            self.ad(2, "477 BANK STREET Ottawa, Ontario", "Turnkey bakery restaurant for sale, lease included.",
                    seller="COMMERCIAL", amount=79000),
            self.ad(3, "Restaurant for sale", "Turnkey restaurant, great rent. Call Jane, Some Realty brokerage."),
            self.ad(4, "Shawarma restaurant for sale", "Turnkey shawarma, 931 Bank Street, established, great lease.",
                    amount=150000),
            self.ad(5, "Bar stools for sale", "3 bar stools for a restaurant or kitchen, for sale.", amount=60),
            self.ad(6, "Takeout for sale", "Established takeout, loyal customers, rent $3,000. Asking $160,000.",
                    amount=160000),
        ]
        search_html = self.page(ads)
        details = {a["url"]: self.page([a], [{"id": f"p{a['id']}", "name": f"Owner {a['id']}", "userType": "FSBO"}])
                   for a in ads}

        def opener(req, timeout=None):
            html = details.get(req.full_url, search_html)
            return mock.MagicMock(__enter__=lambda s: io.BytesIO(html.encode()), __exit__=lambda *a: False)

        mls_records = [
            {"ListingKey": "M1", "UnparsedAddress": "931 Bank Street, Glebe, ON", "ListPrice": 160000.0,
             "BusinessType": ["Restaurant"], "ListOfficeName": "Shaker Realty"},
            {"ListingKey": "M2", "UnparsedAddress": "2 Far Away Road, Kanata, ON", "ListPrice": 160000.0,
             "BusinessType": ["Restaurant"], "ListOfficeName": "Other Realty"},
        ]
        with tempfile.TemporaryDirectory() as d, mock.patch.object(fsbo, "SEARCHES", ["s1"]):
            state = Path(d) / "seen.json"
            new, again, rep, gone = fsbo.run(state, mls_records, opener=opener, pause=0, log=lambda m: None)
            self.assertEqual([a["id"] for a in new], ["1"])            # Golden Crust only
            self.assertEqual(new[0]["price"], 85000)
            self.assertEqual(rep, 4)  # business account, brokerage text, MLS address, MLS price
            seen = json.loads(state.read_text())
            self.assertIn("on MLS", seen["4"]["reason"])
            self.assertIn("same asking price", seen["6"]["reason"])
            self.assertNotIn("5", seen)                                # not a business
            new, again, rep, gone = fsbo.run(state, mls_records, opener=opener, pause=0, log=lambda m: None)
            self.assertEqual((new, [a["id"] for a in again]), ([], ["1"]))  # reported once, then "still up"
            text = fsbo.summary(new, again, rep, gone, "2026-12-14")
            self.assertIn("**0 new**", text)

    def test_addresses_in_ad_text(self):
        from resto_farm import fsbo
        self.assertEqual(fsbo.addresses("Golden Crust, 1730 Montréal Road, Ottawa"), {"1730 montreal"})
        self.assertIn("3940 innes", fsbo.addresses("at 3940 chemin Innes in Orléans"))


if __name__ == "__main__":
    unittest.main()
