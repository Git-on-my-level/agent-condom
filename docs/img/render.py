#!/usr/bin/env python3
"""Render the agent-condom README diagrams.

Each diagram is defined once as a function that draws through a Canvas. The
Canvas is parameterized by a theme palette, and every diagram is written in a
light and a dark variant:

    docs/img/{hero,funnel,lifecycle}-{light,dark}.svg

Stdlib only. Run from the repository root:

    python3 -I docs/img/render.py

Each SVG paints its own background panel, so a variant shown on the "wrong"
GitHub theme is still readable.

Text boxes are sized with a conservative width estimate; a label that would not
fit its box raises ValueError so layout problems fail the run instead of
shipping clipped text.
"""

import os
from xml.sax.saxutils import escape

OUT_DIR = os.path.dirname(os.path.abspath(__file__))
SANS = "-apple-system, BlinkMacSystemFont, 'Segoe UI', Helvetica, Arial, sans-serif"
MONO = "ui-monospace, SFMono-Regular, Menlo, monospace"
ARROW_KEYS = ("muted", "violet", "green", "amber", "red")
TINT_OPACITY = 0.12

PALETTES = {
    "light": {
        "page": "#ffffff",
        "text": "#1f2328",
        "muted": "#59636e",
        "border": "#d0d7de",
        "card": "#f6f8fa",
        "on_accent": "#ffffff",
        "violet": "#8250df",
        "green": "#1a7f37",
        "amber": "#9a6700",
        "red": "#cf222e",
    },
    "dark": {
        "page": "#0d1117",
        "text": "#e6edf3",
        "muted": "#9198a1",
        "border": "#3d444d",
        "card": "#151b23",
        "on_accent": "#0d1117",
        "violet": "#ab7df8",
        "green": "#3fb950",
        "amber": "#d29922",
        "red": "#f85149",
    },
}


def est_width(s, size, mono=False, bold=False):
    """Conservative text width in px, used to check that labels fit."""
    per = 0.6 if mono else 0.55
    if bold and not mono:
        per *= 1.07
    return len(s) * size * per


class Canvas:
    def __init__(self, width, height, pal, title, desc):
        self.width, self.height, self.p = width, height, pal
        self.title, self.desc = title, desc
        self.body = []
        self.defs = []

    def _add(self, markup):
        self.body.append(markup)

    def box(self, x, y, w, h, *, fill="card", stroke="border", rx=10, opacity=None, dash=None):
        op = f' fill-opacity="{opacity}"' if opacity is not None else ""
        ds = f' stroke-dasharray="{dash}"' if dash else ""
        self._add(
            f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="{rx}" '
            f'fill="{self.p[fill]}"{op} stroke="{self.p[stroke]}" stroke-width="1.5"{ds}/>'
        )

    def tinted(self, x, y, w, h, key, *, rx=10):
        """Accent-tinted box: light fill of the accent color, accent stroke."""
        self.box(x, y, w, h, fill=key, opacity=TINT_OPACITY, stroke=key, rx=rx)

    def fill_rect(self, x, y, w, h, key, *, rx=0):
        self._add(f'<rect x="{x}" y="{y}" width="{w}" height="{h}" rx="{rx}" fill="{self.p[key]}"/>')

    def circle(self, cx, cy, r, *, fill="card", stroke="muted"):
        self._add(
            f'<circle cx="{cx}" cy="{cy}" r="{r}" fill="{self.p[fill]}" '
            f'stroke="{self.p[stroke]}" stroke-width="1.5"/>'
        )

    def text(self, x, y, s, size=14, *, key="text", weight=400, anchor="start", mono=False, fit=None):
        if fit is not None and est_width(s, size, mono, weight >= 600) > fit:
            raise ValueError(f"label wider than {fit}px box: {s!r}")
        family = MONO if mono else SANS
        self._add(
            f'<text x="{x}" y="{y}" font-family="{family}" font-size="{size}" '
            f'font-weight="{weight}" fill="{self.p[key]}" text-anchor="{anchor}">{escape(s)}</text>'
        )

    def arrow(self, d, key="muted", *, dash=None, head=True):
        ds = f' stroke-dasharray="{dash}"' if dash else ""
        he = f' marker-end="url(#arr-{key})"' if head else ""
        self._add(
            f'<path d="{d}" fill="none" stroke="{self.p[key]}" stroke-width="1.5" '
            f'stroke-linecap="round"{ds}{he}/>'
        )

    def render(self):
        markers = "".join(
            f'<marker id="arr-{k}" viewBox="0 0 10 10" refX="10" refY="5" '
            f'markerUnits="userSpaceOnUse" markerWidth="9" markerHeight="9" orient="auto">'
            f'<path d="M0,0 L10,5 L0,10 z" fill="{self.p[k]}"/></marker>'
            for k in ARROW_KEYS
        )
        defs = markers + "".join(self.defs)
        w, h = self.width, self.height
        lines = [
            '<?xml version="1.0" encoding="UTF-8"?>',
            f'<svg xmlns="http://www.w3.org/2000/svg" width="{w}" height="{h}" '
            f'viewBox="0 0 {w} {h}" role="img" aria-labelledby="title desc">',
            f'<title id="title">{escape(self.title)}</title>',
            f'<desc id="desc">{escape(self.desc)}</desc>',
            f"<defs>{defs}</defs>",
            # An opaque panel keeps text readable when the browser's color
            # scheme and the GitHub theme disagree and <picture> serves the
            # other variant.
            f'<rect x="0.5" y="0.5" width="{w - 1}" height="{h - 1}" rx="12" '
            f'fill="{self.p["page"]}" stroke="{self.p["border"]}"/>',
        ]
        lines.extend(self.body)
        lines.append("</svg>")
        return "\n".join(lines) + "\n"


def hero(c):
    # Asker agents, stacked on the left.
    c.text(24, 26, "asker agents", 13, key="muted", fit=160)
    card_tops = (40, 98, 156, 214)
    for name, y in zip(("Claude Code", "Codex", "Cursor", "cron job"), card_tops):
        c.box(24, y, 160, 46)
        c.text(104, y + 28, name, 14, anchor="middle", fit=144)
    for cy, ty in zip((63, 121, 179, 237), (124, 138, 162, 176)):
        c.arrow(f"M184,{cy} C214,{cy} 214,{ty} 244,{ty}", "muted")

    # The acdm decision layer.
    c.tinted(244, 100, 186, 100, "violet")
    c.text(337, 140, "acdm", 24, key="violet", weight=700, anchor="middle", fit=170)
    c.text(337, 168, "policy floor + LLM judge", 13, key="muted", anchor="middle", fit=176)

    # Three outcomes fanning right.
    outcomes = (
        ("green", 18, "auto-answered", "routine — decided in seconds", 46, 128),
        ("amber", 94, "bounced", "missing info → back to the agent", 122, 150),
        ("red", 170, "escalated", "reserved classes only", 198, 172),
    )
    for key, y, title, sub, cy, ty in outcomes:
        c.tinted(484, y, 260, 56, key)
        c.text(500, y + 24, title, 15, key=key, weight=700, fit=236)
        c.text(500, y + 43, sub, 13, key="muted", fit=236)
        c.arrow(f"M430,{ty} C457,{ty} 457,{cy} 484,{cy}", key)

    # Escalations continue to the human's front-door agent.
    c.arrow("M614,226 L614,248", "red")
    c.box(484, 248, 260, 70)
    c.text(500, 270, "your front-door agent", 15, weight=700, fit=236)
    c.text(500, 288, "T3 · Claude Code ·", 12, key="muted", fit=236)
    c.text(500, 303, "Hermes · Telegram bot", 12, key="muted", fit=236)
    c.arrow("M744,283 L784,283", "muted", head=False)
    c.circle(800, 262, 10)
    # Shoulders: a flat-bottomed arch under the head.
    c._add(
        f'<path d="M784,302 V292 a16,16 0 0 1 32,0 V302 Z" fill="{c.p["card"]}" '
        f'stroke="{c.p["muted"]}" stroke-width="1.5" stroke-linejoin="round"/>'
    )
    c.text(800, 322, "you", 13, key="muted", anchor="middle", fit=60)

    # Answer returns from the human's agent back to acdm.
    c.arrow("M484,308 H337 V202", "violet", dash="6 4")
    c.text(346, 256, "acdm resolve", 13, key="violet", mono=True, fit=130)
    c.text(346, 273, "answer flows back", 13, key="muted", fit=130)
    c.text(346, 289, "to the asker", 13, key="muted", fit=130)


def funnel(c):
    c.text(24, 40, "100 asks in, a handful reach you", 24, weight=700, fit=832)
    x0, full = 250, 460
    green_w, amber_w, red_w = full * 0.78, full * 0.15, full * 0.07

    # Row 1: everything that asks.
    c.text(24, 94, "asks from agents", 15, fit=210)
    c.fill_rect(x0, 70, full, 36, "border", rx=6)
    c.text(856, 95, "100", 16, weight=700, anchor="end", fit=60)

    # Row 2: the same asks split by outcome, proportionally.
    c.text(24, 150, "after policy + judge", 15, fit=210)
    c.defs.append(
        f'<clipPath id="split-clip"><rect x="{x0}" y="126" width="{full}" height="36" rx="6"/></clipPath>'
    )
    c._add('<g clip-path="url(#split-clip)">')
    c.fill_rect(x0, 126, green_w, 36, "green")
    c.fill_rect(x0 + green_w, 126, amber_w, 36, "amber")
    c.fill_rect(x0 + green_w + amber_w, 126, red_w, 36, "red")
    c._add("</g>")
    c.text(x0 + 12, 149, "auto-answered 78", 13, key="on_accent", weight=600, fit=green_w - 20)
    amber_cx = round(x0 + green_w + amber_w / 2)
    c.text(amber_cx, 139, "bounced", 13, key="on_accent", weight=600, anchor="middle", fit=60)
    c.text(amber_cx, 155, "15", 13, key="on_accent", weight=700, anchor="middle", fit=60)
    c.text(x0 + full + 8, 149, "escalated 7", 13, key="red", weight=600, fit=100)
    c.text(856, 149, "100", 16, weight=700, anchor="end", fit=60)

    # Row 3: what reaches you.
    c.text(24, 206, "reach you", 15, fit=210)
    c.fill_rect(x0, 182, red_w, 36, "red", rx=6)
    c.text(856, 207, "7", 16, key="red", weight=700, anchor="end", fit=60)

    c.text(
        24, 246, "Illustrative. Run acdm report to see your real numbers.",
        13, key="muted", fit=832,
    )


def lifecycle(c):
    def state(x, y, w, label, key=None):
        if key:
            c.tinted(x, y, w, 36, key, rx=18)
        else:
            c.box(x, y, w, 36, rx=18)
        c.text(x + w // 2, y + 23, label, 14, mono=True, anchor="middle", fit=w - 16)

    # Main line: received -> judged, then three outcomes.
    state(24, 62, 130, "received")
    state(204, 62, 130, "judged")
    state(404, 62, 150, "auto_answered", "green")
    state(404, 142, 150, "bounced", "amber")
    state(404, 222, 150, "routing", "red")

    # Human path: routing -> delivered -> resolved.
    state(594, 222, 120, "delivered", "red")
    state(750, 222, 110, "resolved", "red")
    c.arrow("M554,240 H594", "red")
    c.arrow("M714,240 H750", "red")
    c.text(654, 292, "caps · fallback chain · circuit breaker", 13, key="muted", anchor="middle", fit=300)

    # Transitions out of judged.
    c.arrow("M154,80 H204", "muted")
    c.arrow("M334,80 H404", "green")
    c.arrow("M334,80 C369,80 369,160 404,160", "amber")
    c.arrow("M334,80 C369,80 369,240 404,240", "red")

    # Shadow mode: recorded, never decided.
    c.arrow("M269,98 V272", "muted", dash="5 4")
    c.text(280, 190, "shadow mode", 13, key="muted", fit=130)
    c.box(154, 272, 230, 34, rx=17, stroke="muted")
    c.text(269, 294, "shadowed (recorded only)", 13, key="muted", mono=True, anchor="middle", fit=214)


DIAGRAMS = (
    {
        "name": "hero",
        "width": 880,
        "height": 330,
        "draw": hero,
        "title": "acdm decision flow",
        "desc": (
            "Asker agents such as Claude Code, Codex, Cursor and cron jobs submit asks to acdm. "
            "acdm auto-answers routine asks, bounces incomplete ones back to the agent, and escalates "
            "reserved classes to the human's front-door agent. The answer flows back to the asker."
        ),
    },
    {
        "name": "funnel",
        "width": 880,
        "height": 260,
        "draw": funnel,
        "title": "Ask funnel, illustrative",
        "desc": (
            "Illustrative funnel of 100 agent asks: 78 auto-answered, 15 bounced, 7 escalated, "
            "so 7 reach the human. Not measured data; run acdm report for real numbers."
        ),
    },
    {
        "name": "lifecycle",
        "width": 880,
        "height": 320,
        "draw": lifecycle,
        "title": "acdm ask lifecycle",
        "desc": (
            "An ask moves from received to judged, then to auto_answered, bounced, or routing. "
            "Routing leads to delivered and resolved by the human. Shadow mode records a shadowed "
            "state instead of deciding."
        ),
    },
)


def main():
    for spec in DIAGRAMS:
        for theme, pal in PALETTES.items():
            canvas = Canvas(spec["width"], spec["height"], pal, spec["title"], spec["desc"])
            spec["draw"](canvas)
            path = os.path.join(OUT_DIR, f"{spec['name']}-{theme}.svg")
            with open(path, "w", encoding="utf-8") as fh:
                fh.write(canvas.render())
            print(path)


if __name__ == "__main__":
    main()
