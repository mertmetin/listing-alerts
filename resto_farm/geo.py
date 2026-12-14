"""Corridor geometry: circles along a line, and distance from it."""

import math

EARTH_M = 6_371_000


def metres(a, b):
    """Great-circle distance between (lat, lng) points."""
    la1, lo1, la2, lo2 = map(math.radians, (a[0], a[1], b[0], b[1]))
    h = math.sin((la2 - la1) / 2) ** 2 + math.cos(la1) * math.cos(la2) * math.sin((lo2 - lo1) / 2) ** 2
    return 2 * EARTH_M * math.asin(math.sqrt(h))


def offset(p, north_m, east_m):
    lat = p[0] + math.degrees(north_m / EARTH_M)
    lng = p[1] + math.degrees(east_m / (EARTH_M * math.cos(math.radians(p[0]))))
    return (lat, lng)


def _xy(p, origin):
    """Local metres east/north of origin (fine over a few km)."""
    k = math.radians(1) * EARTH_M
    return ((p[1] - origin[1]) * k * math.cos(math.radians(origin[0])), (p[0] - origin[0]) * k)


def centres(line, spacing_m):
    """Points every spacing_m along the polyline, both ends included."""
    out = [tuple(line[0])]
    carry = 0.0
    for a, b in zip(line, line[1:]):
        seg = metres(a, b)
        d = spacing_m - carry
        while d < seg:
            t = d / seg
            out.append((a[0] + (b[0] - a[0]) * t, a[1] + (b[1] - a[1]) * t))
            d += spacing_m
        carry = seg - (d - spacing_m)
    if metres(out[-1], line[-1]) > spacing_m / 4:
        out.append(tuple(line[-1]))
    return out


def split(centre, radius_m):
    """Four circles covering one: centres at the quarter squares, radius r/sqrt(2)."""
    h = radius_m / 2
    r = radius_m * 0.71
    return [(offset(centre, dn, de), r) for dn in (h, -h) for de in (h, -h)]


def distance_to_line(p, line):
    """Shortest distance in metres from p to the polyline."""
    best = float("inf")
    for a, b in zip(line, line[1:]):
        ax, ay = _xy(a, p)
        bx, by = _xy(b, p)
        dx, dy = bx - ax, by - ay
        L = dx * dx + dy * dy
        t = 0.0 if L == 0 else max(0.0, min(1.0, -(ax * dx + ay * dy) / L))
        best = min(best, math.hypot(ax + t * dx, ay + t * dy))
    if len(line) == 1:
        best = metres(p, line[0])
    return best
