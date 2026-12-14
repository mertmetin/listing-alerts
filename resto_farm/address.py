"""Address and name normalization, so an MLS listing and a Google place at
the same door get the same key.

"3940 Innes Road F02, Orleans ..." (PropTx), "F02-3940 Innes Rd" and
"3940 chemin Innes, unité F02" all become number 3940, street "innes",
unit "f2". The street type is dropped on purpose: Bank St / rue Bank /
Bank Street must agree, and two same-named streets of different types
don't share a corridor.
"""

import re
import unicodedata

# Street types, English and French, to drop.
TYPES = {
    "road", "rd", "chemin", "ch", "street", "st", "rue", "boulevard", "blvd", "boul", "bd",
    "avenue", "ave", "av", "drive", "dr", "promenade", "prom", "crescent", "cres", "croissant",
    "place", "pl", "court", "crt", "ct", "way", "lane", "ln", "parkway", "pkwy", "private", "pvt",
    "terrace", "terr", "circle", "cir", "square", "sq", "highway", "hwy", "gate", "row", "trail",
}
# Types written before the name in French ("chemin de Montréal").
FRENCH_LEADING = {"chemin", "ch", "rue", "boulevard", "boul", "bd", "avenue", "av", "promenade",
                  "prom", "croissant", "place", "pl"}
FRENCH_LINKS = {"de", "du", "des", "la", "le", "l", "d"}
SAINT = {"st", "saint", "ste", "sainte"}
DIRECTIONS = {"e", "w", "n", "s", "east", "west", "north", "south", "est", "ouest", "nord", "sud"}
UNIT_WORDS = r"(?:unit|unite|suite|ste|apt|app|bureau|local|#)"


def fold(s):
    """Lower case, no accents, punctuation as spaces."""
    s = unicodedata.normalize("NFKD", s or "")
    s = "".join(c for c in s if not unicodedata.combining(c)).lower()
    s = s.replace("&", " and ").replace("'", "").replace("’", "")
    return re.sub(r"[^a-z0-9#]+", " ", s).strip()


def street_key(street):
    """'St. Joseph Blvd', 'boulevard Saint-Joseph' -> 'st joseph'."""
    toks = fold(street).replace("#", " ").split()
    if len(toks) > 1 and toks[0] in FRENCH_LEADING:
        toks = toks[1:]
        while len(toks) > 1 and toks[0] in FRENCH_LINKS:
            toks = toks[1:]
    while len(toks) > 1 and toks[-1] in DIRECTIONS:
        toks = toks[:-1]
    if len(toks) > 1 and toks[-1] in TYPES:
        toks = toks[:-1]
    return " ".join("st" if t in SAINT else t for t in toks)


def unit_key(unit):
    """'F02' -> 'f2', 'Unit 104' -> '104', '' -> ''."""
    u = re.sub(UNIT_WORDS, " ", fold(unit or "")).replace(" ", "").replace("#", "")
    return re.sub(r"\d+", lambda m: str(int(m.group())), u)


def number_key(num):
    m = re.match(r"\s*(\d+)\s*([a-z]?)", fold(str(num or "")))
    return (str(int(m.group(1))) + m.group(2)) if m else ""


def parse_line(line):
    """Free-text address (first comma part) -> (number, street, unit)."""
    parts = (line or "").split(",")
    first = fold(parts[0])
    unit = ""
    # "3940 chemin Innes, unité F02": the unit in its own part.
    if len(parts) > 1:
        m = re.match(r"^" + UNIT_WORDS + r"\s*([a-z0-9]+)$", fold(parts[1]))
        if m:
            unit = m.group(1)
    m = re.search(r"\b" + UNIT_WORDS + r"\s*([a-z0-9]+)\b", first) or re.search(r"#\s*([a-z0-9]+)", first)
    if m and not unit:
        unit, first = m.group(1), (first[:m.start()] + " " + first[m.end():]).strip()
    m = re.match(r"^([a-z0-9]+)\s+(\d+[a-z]?)\s+(.+)$", first)  # "f02 3940 innes rd" (from "F02-3940")
    if m and not unit and re.search(r"\d", m.group(1)) and len(m.group(1)) <= 5:
        unit, first = m.group(1), m.group(2) + " " + m.group(3)
    m = re.match(r"^(\d+[a-z]?)\s+(.+)$", first)
    if not m:
        return "", street_key(first), unit_key(unit)
    num, toks = m.group(1), m.group(2).split()
    # PropTx style: the unit trails the street type ("innes road f02").
    if not unit and len(toks) >= 3 and toks[-2] in TYPES and toks[-1] not in TYPES | DIRECTIONS:
        unit, toks = toks[-1], toks[:-1]
    return number_key(num), street_key(" ".join(toks)), unit_key(unit)


def addr_key(num, street):
    n, s = number_key(num), street_key(street)
    return f"{n} {s}" if n and s else ""


def from_mls(rec):
    """(addr_key, unit, street) from a PropTx record, structured fields first."""
    num, name, unit = rec.get("StreetNumber"), rec.get("StreetName"), rec.get("UnitNumber")
    if num and name:
        street = " ".join(x for x in (name, rec.get("StreetSuffix") or "") if x)
        return addr_key(num, street), unit_key(unit), street_key(street)
    n, s, u = parse_line(rec.get("UnparsedAddress") or "")
    return (f"{n} {s}" if n and s else ""), unit_key(unit) or u, s


def from_place(p):
    """(addr_key, unit, street) from a Places (New) result's addressComponents."""
    comp = {}
    for c in p.get("addressComponents") or []:
        for t in c.get("types") or []:
            comp.setdefault(t, c.get("longText") or c.get("shortText") or "")
    if comp.get("street_number") and comp.get("route"):
        return addr_key(comp["street_number"], comp["route"]), unit_key(comp.get("subpremise")), street_key(comp["route"])
    n, s, u = parse_line(p.get("formattedAddress") or "")
    return (f"{n} {s}" if n and s else ""), u, s


NAME_NOISE = {"the", "restaurant", "resto", "cafe", "bar", "and", "grill", "inc", "ltd"}


def name_key(name):
    """For chain checks and 'same business?': 'Tim Hortons #1234' -> 'tim hortons'."""
    toks = [t for t in fold(name).replace("#", " ").split() if not t.isdigit()]
    core = [t for t in toks if t not in NAME_NOISE]
    return " ".join(core or toks)
