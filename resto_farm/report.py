"""The two outputs: a Follow Up Boss import CSV and a short markdown summary."""

import csv

CSV_COLUMNS = ["Name", "Address", "Phone", "Website", "Tags", "Score", "Notes"]


def write_csv(path, rows):
    """rows: (place, score) pairs, best first. Chains and permanently closed
    places are left out by the caller."""
    with open(path, "w", newline="", encoding="utf-8") as f:
        w = csv.writer(f)
        w.writerow(CSV_COLUMNS)
        for p, s in rows:
            w.writerow([p["name"], p["address"], p["phone"] or "", p["website"] or "", ", ".join(s["tags"]),
                        s["score"], "; ".join(s["notes"]) or "no signals yet"])


def _cell(s):
    return str(s or "").replace("|", "/").replace("\n", " ")


def _place(p):
    return f"{_cell(p['name'])}, {_cell(p['address'])}"


def write_summary(path, *, month, dry_run, rows, diff, watch, unmatched, usage, counts, prev_month, warnings):
    out = [f"# Restaurant farm, {month}{' (dry run)' if dry_run else ''}", ""]
    out.append(f"{counts['places']} restaurants on the corridors ({counts['listed']} listed now, held out of the CSV); "
               f"{counts['chains']} chains left out; "
               f"{counts['closed']} permanently closed; {counts['mls']} food-business MLS listings in Ottawa, "
               f"{counts['mls_on_corridors']} of them on the corridors.")
    out.append("")
    for w in warnings:
        out.append(f"> **Note:** {w}")
    if warnings:
        out.append("")

    out += ["## Changes since last run", ""]
    if prev_month is None:
        out += ["First run: nothing to compare with yet. Next month's run shows what changed.", ""]
    else:
        out += [f"Compared with {prev_month}.", ""]
        sections = [
            ("Newly expired or off the market (MLS)", diff["newly_expired"],
             lambda m: f"{_cell(m['address'])}: {m['label']} {m['off_date']}, {m['brokerage']}"),
            ("Newly listed (MLS)", diff["newly_listed"],
             lambda m: f"{_cell(m['address'])}: {m['mls_status']}, {m['transaction'].lower()}, {m['brokerage']}"),
            ("Newly closed (Google)", diff["newly_closed"], lambda p: f"{_place(p)}: {p['business_status']}"),
            ("Renamed", diff["renamed"], lambda ab: f"{_cell(ab[0]['name'])} -> {_cell(ab[1]['name'])}, {_cell(ab[1]['address'])}"),
            ("Disappeared from Google", diff["disappeared"], _place),
            ("New on the corridors", diff["new_places"], _place),
        ]
        any_change = False
        for title, items, fmt in sections:
            if items:
                any_change = True
                out += [f"**{title}** ({len(items)})", ""] + [f"- {fmt(x)}" for x in items] + [""]
        if not any_change:
            out += ["No changes.", ""]

    out += ["## Top 15 leads", ""]
    top = [(p, s) for p, s in rows if s["score"] > 0][:15]
    if top:
        out += ["| Score | Restaurant | Corridor | Phone | Why |", "|---:|---|---|---|---|"]
        for p, s in top:
            out.append(f"| {s['score']} | {_place(p)} | {_cell(p['corridor'])} | {_cell(p['phone'])} | "
                       f"{_cell('; '.join(s['notes']))} |")
    else:
        out.append("No restaurant scored above 0 yet. Review and rating trends need two runs.")
    out.append("")

    out += ["## Listed now: watch, don't contact", "",
            "These owners are under a listing agreement with another brokerage, so they are not in the CSV. "
            "If a listing ends unsold, the next run moves it to HOT.", ""]
    if watch:
        out += ["| Expires | Address | Status | Price | Days listed | Brokerage |", "|---|---|---|---:|---:|---|"]
        for m in watch:
            price = f"${m['list_price']:,.0f}" if m["list_price"] and m["list_price"] > 10 else "-"
            name = f", {_cell(m['business_name'])}" if m["business_name"] else ""
            out.append(f"| {m['expires'] or '?'} | {_cell(m['address'].split(',')[0])}{name} | "
                       f"{_cell(m['mls_status'])}, {_cell(m['transaction'].replace('For ', '').lower())} | {price} | "
                       f"{m['dom'] if m['dom'] is not None else '?'} | {_cell(m['brokerage'])} |")
    else:
        out.append("None.")
    out.append("")

    unmatched = [m for m in unmatched if m["signal"] != "WARM"]  # listed ones are in the watch list above
    if unmatched:
        out += ["## MLS listings on the corridors with no restaurant matched", "",
                "Google may list the place under another address, or it may have closed. Worth a drive-by.", ""]
        for m in unmatched:
            out.append(f"- {_cell(m['address'])}: {m['signal'] or '-'} {m['label']}, {m['business_type']}, "
                       f"{m['brokerage']}")
        out.append("")

    out += ["## API usage", "", "| API | Calls | From cache | List price | After free tier |", "|---|---:|---:|---:|---:|"]
    for sku, u in usage.items():
        out.append(f"| {sku} | {u['calls']} | {u['cached']} | ${u['list_usd']:.2f} | ${u['after_free_usd']:.2f} |")
    if not usage:
        out.append("| (none) | 0 | 0 | $0.00 | $0.00 |")
    out.append("")
    with open(path, "w", encoding="utf-8") as f:
        f.write("\n".join(out))
