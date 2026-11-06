#!/usr/bin/env python3
"""A little browser for the recognition store: mini-booru over sqlite.

    booru.py --db out/results.db [--port 8800] [--thumbs DIR]

Stdlib http.server plus Pillow for thumbnails, no framework and no network
assets -- it reads the db written by store.py and nothing else. Files
are only ever served by image id out of image_paths, never by a path from
the request.

Pages: / grid (search + facets), /image/<id> everything said about one
image with per-value confidence and provenance, /value/<field>/<v> the
booru-style listing, /provenance/<id> the nix closure that produced a set
of answers, /stats coverage per model.
"""

import argparse
import html
import json
import mimetypes
import os
import re
import sqlite3
import sys
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PER_PAGE = 48
FIELD_ORDER = [
    "description",
    "text",
    "tag",
    "subject",
    "emotion",
    "rating",
    "verdict",
    "hazard",
    "dimensionality",
    "source",
]
# which filter words map onto a field lookup: `rating:safe`, `tag:solo`
VALUE_FILTERS = {"rating", "tag", "subject", "source", "emotion",
                 "dimensionality", "hazard", "verdict"}
LINKED_FIELDS = ("tag", "source", "subject", "rating", "dimensionality",
                 "hazard", "verdict")
# how the values of one field are ordered on an image page. Always within
# the field (the page is grouped by it); the clicked column decides the
# rest. Fixed fragments, picked by key -- never built from the request.
SORTS = {
    "conf": "COALESCE(a.confidence, -1) DESC, a.value COLLATE NOCASE, p.model",
    "value": "a.value COLLATE NOCASE, COALESCE(a.confidence, -1) DESC, p.model",
    "model": "p.model, COALESCE(a.confidence, -1) DESC, a.value COLLATE NOCASE",
}

CSS = """
:root {
  --bg: #fbfaf8; --fg: #1a1a1c; --dim: #6b6b74; --line: #e2e0dc;
  --card: #ffffff; --accent: #7b4fd8; --chip: #f0eef9; --warn: #b3261e;
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #15151a; --fg: #e9e8ea; --dim: #9a98a4; --line: #2c2c35;
    --card: #1d1d24; --accent: #b79cf5; --chip: #2a2535; --warn: #f2b8b5;
  }
}
* { box-sizing: border-box; }
body { margin: 0; background: var(--bg); color: var(--fg);
  font: 15px/1.5 ui-sans-serif, system-ui, -apple-system, Segoe UI, sans-serif; }
a { color: var(--accent); text-decoration: none; }
a:hover { text-decoration: underline; }
header { position: sticky; top: 0; z-index: 5; background: var(--bg);
  border-bottom: 1px solid var(--line); padding: 10px 16px;
  display: flex; gap: 12px; align-items: center; flex-wrap: wrap; }
header .brand { font-weight: 650; letter-spacing: -.01em; }
header form { flex: 1 1 320px; display: flex; gap: 6px; }
input[type=search] { flex: 1; min-width: 0; padding: 7px 10px; font: inherit;
  color: var(--fg); background: var(--card);
  border: 1px solid var(--line); border-radius: 7px; }
button { font: inherit; padding: 7px 12px; border-radius: 7px; cursor: pointer;
  border: 1px solid var(--line); background: var(--chip); color: var(--fg); }
main { padding: 16px; max-width: 1500px; margin: 0 auto; }
.layout { display: grid; grid-template-columns: minmax(0,1fr) 230px; gap: 22px; }
@media (max-width: 860px) { .layout { grid-template-columns: minmax(0,1fr); } }
.grid { display: grid; gap: 12px;
  grid-template-columns: repeat(auto-fill, minmax(165px, 1fr)); }
.card { background: var(--card); border: 1px solid var(--line);
  border-radius: 10px; overflow: hidden; display: flex; flex-direction: column; }
.card img { width: 100%; aspect-ratio: 1; object-fit: cover; display: block;
  background: var(--chip); }
.card .meta { padding: 7px 9px; font-size: 12.5px; }
.card .meta .name { color: var(--dim); word-break: break-all; font-size: 11.5px; }
.chip { display: inline-block; padding: 1px 7px; margin: 1px 2px 1px 0;
  background: var(--chip); border-radius: 999px; font-size: 12px; }
.chip.r-explicit, .chip.r-questionable { background: var(--warn); color: var(--bg); }
.side h3 { font-size: 12px; text-transform: uppercase; letter-spacing: .06em;
  color: var(--dim); margin: 18px 0 7px; }
.side a { display: block; padding: 1px 0; font-size: 13.5px; }
.side .n { color: var(--dim); font-size: 12px; }
table { border-collapse: collapse; width: 100%; }
th, td { text-align: left; padding: 5px 9px; border-bottom: 1px solid var(--line);
  vertical-align: top; font-size: 14px; }
th { color: var(--dim); font-weight: 600; font-size: 12px;
  text-transform: uppercase; letter-spacing: .05em; }
th a { color: inherit; text-decoration: none; }
th.on, th.on a { color: var(--accent); }
.badge { display: inline-block; padding: 1px 7px; border-radius: 5px;
  background: var(--chip); font-size: 11.5px; font-family: ui-monospace, monospace; }
.conf { display: inline-block; width: 44px; height: 6px; border-radius: 3px;
  background: var(--chip); position: relative; vertical-align: middle; }
.conf i { position: absolute; inset: 0 auto 0 0; border-radius: 3px;
  background: var(--accent); }
.detail { display: grid; grid-template-columns: minmax(0, 420px) minmax(0, 1fr);
  gap: 24px; align-items: start; }
@media (max-width: 900px) { .detail { grid-template-columns: minmax(0,1fr); } }
.shot { position: relative; display: inline-block; max-width: 100%; }
.shot img { max-width: 100%; border-radius: 10px; display: block; }
.shot .box { position: absolute; border: 2px solid var(--accent);
  border-radius: 2px; background: rgba(123, 79, 216, .12); }
.shot .box span { position: absolute; left: 0; bottom: 100%; font-size: 10px;
  background: var(--accent); color: #fff; padding: 0 3px; white-space: nowrap;
  border-radius: 3px 3px 0 0; max-width: 220px; overflow: hidden; }
.shot:not(.show) .box { display: none; }
.prose { white-space: pre-wrap; }
.mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 12px; word-break: break-all; }
.pager { display: flex; gap: 10px; align-items: center; margin: 18px 0 4px; }
.muted { color: var(--dim); }
h1 { font-size: 19px; margin: 0 0 14px; }
h2 { font-size: 15px; margin: 22px 0 8px; }
details summary { cursor: pointer; color: var(--accent); font-size: 13px; }
"""


def e(s):
    return html.escape("" if s is None else str(s), quote=True)


def conf_bar(c):
    if c is None:
        return '<span class="muted">—</span>'
    pct = max(0.0, min(1.0, float(c))) * 100
    return (
        f'<span class="conf" title="confidence {float(c):.3f}">'
        f'<i style="width:{pct:.0f}%"></i></span> '
        f'<span class="muted">{float(c):.2f}</span>'
    )


def page(title, body, q=""):
    return f"""<!doctype html>
<html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{e(title)}</title><style>{CSS}</style></head><body>
<header>
  <span class="brand"><a href="/">llm-booru</a></span>
  <form action="/" method="get">
    <input type="search" name="q" value="{e(q)}"
      placeholder="marisa &middot; rating:safe &middot; model:pixai tag:marisa &middot; &quot;trying hard&quot;">
    <button type="submit">search</button>
  </form>
  <span class="muted"><a href="/stats">stats</a></span>
</header>
<main>{body}</main></body></html>"""


# ---- query parsing -------------------------------------------------------


# token forms: name:"two words", name:word, "a phrase", bare
TOKEN = re.compile(r'(\w+):"([^"]*)"|(\w+):(\S+)|("[^"]*")|(\S+)')


def parse_query(qs):
    """'marisa rating:safe model:pixai' -> ('marisa', {'rating': ['safe'], ...})

    Filter values may be quoted, so subject:"maid girl" survives the split;
    everything that is not a known filter stays free text.
    """
    terms, filters = [], {}
    for m in TOKEN.finditer(qs or ""):
        qname, qval, name, val, phrase, bare = m.groups()
        name, val = qname or name, qval if qname else val
        if name and name in VALUE_FILTERS | {"model", "field"}:
            filters.setdefault(name, []).append(val)
        elif name:
            terms.append(f"{name}:{val}")
        else:
            terms.append(phrase or bare)
    return " ".join(terms), filters


def fts_expr(text):
    """Free text -> an FTS5 MATCH expression: every word, prefix-matched.

    Quoted phrases stay phrases; everything else gets a trailing * so
    'maris' finds marisa. Double quotes inside a token are stripped, so the
    expression can never break out of its own quoting.
    """
    parts = []
    for raw in re.findall(r'"[^"]*"|\S+', text):
        if raw.startswith('"') and raw.endswith('"') and len(raw) > 2:
            parts.append('"%s"' % raw[1:-1].replace('"', ""))
        else:
            word = re.sub(r'["*]', "", raw)
            if word:
                parts.append('"%s"*' % word)
    return " AND ".join(parts)


class Store:
    def __init__(self, db):
        self.db = db
        self.readonly = True
        self.fts = False
        # read-only is the right default -- the browser never writes -- but
        # opening a WAL database that way needs a usable -shm, which is not
        # always there. probe once and remember rather than failing per
        # request.
        try:
            with self.conn() as con:
                con.execute("SELECT COUNT(*) FROM images").fetchone()
        except sqlite3.OperationalError as exc:
            print(f"booru: read-only open failed ({exc}); opening read-write",
                  file=sys.stderr)
            self.readonly = False
        with self.conn() as con:
            try:
                con.execute("SELECT 1 FROM annotations_fts LIMIT 1")
                self.fts = True
            except sqlite3.OperationalError:
                print("booru: no FTS5 index; searching with LIKE", file=sys.stderr)

    def conn(self):
        con = (
            sqlite3.connect(f"file:{self.db}?mode=ro", uri=True)
            if self.readonly
            else sqlite3.connect(self.db)
        )
        con.row_factory = sqlite3.Row
        return con

    # -- search
    def search(self, qs, page_no):
        text, filters = parse_query(qs)
        where, args = [], []

        if text:
            if self.fts:
                expr = fts_expr(text)
                if expr:
                    where.append(
                        "a.id IN (SELECT rowid FROM annotations_fts "
                        "WHERE annotations_fts MATCH ?)"
                    )
                    args.append(expr)
            else:
                for word in text.split():
                    where.append("a.value LIKE ?")
                    args.append(f"%{word}%")

        # several models mean any of them: AND-ing p.model against two
        # values asks one row to come from both, which nothing satisfies.
        models = filters.get("model", [])
        if models:
            where.append("p.model IN (%s)" % ",".join("?" * len(models)))
            args += models
        for field in filters.get("field", []):
            where.append("a.field = ?")
            args.append(field)

        # value filters constrain the image, not the matched row -- but a
        # query that also names a model is asking about *that model's*
        # rows: `model:pixai tag:marisa` is "what did pixai tag marisa",
        # while `tag:marisa` on its own stays "every image with the tag,
        # whoever said so".
        img_where, img_args = [], []
        for name in sorted(VALUE_FILTERS):
            for val in filters.get(name, []):
                sql = ["SELECT 1 FROM annotations x"]
                sub_args = []
                if models:
                    sql.append("JOIN provenances q ON q.id = x.provenance_id")
                sql.append("WHERE x.image_id = i.id AND x.field = ? "
                           "AND x.value = ? COLLATE NOCASE")
                sub_args += [name, val]
                if models:
                    sql.append("AND q.model IN (%s)"
                               % ",".join("?" * len(models)))
                    sub_args += models
                img_where.append("EXISTS (%s)" % " ".join(sql))
                img_args += sub_args

        # left join throughout: with no conditions this lists every image
        # (including one whose only story is a failure), and a condition on
        # a.* / p.* drops the non-matching images on its own.
        sql = [
            "SELECT i.id, i.sha256, i.width, i.height,",
            "  (SELECT COUNT(*) FROM annotations y WHERE y.image_id = i.id) AS n_ann,",
            "  COUNT(a.id) AS hits, MAX(COALESCE(a.confidence, 0)) AS best",
            "FROM images i",
            "LEFT JOIN annotations a ON a.image_id = i.id",
            "LEFT JOIN provenances p ON p.id = a.provenance_id",
        ]
        clauses = where + img_where
        if clauses:
            sql.append("WHERE " + " AND ".join(clauses))
        sql.append("GROUP BY i.id")
        sql.append(
            "ORDER BY hits DESC, best DESC, i.id ASC"
            if where
            else "ORDER BY i.id ASC"
        )
        args = args + img_args

        with self.conn() as con:
            rows = con.execute(
                " ".join(sql) + " LIMIT ? OFFSET ?",
                args + [PER_PAGE + 1, page_no * PER_PAGE],
            ).fetchall()
            total = con.execute(
                f"SELECT COUNT(*) FROM ({' '.join(sql)})", args
            ).fetchone()[0]
        return rows[:PER_PAGE], len(rows) > PER_PAGE, total

    def summary(self, con, image_id):
        """Chips for a grid card: best subject, rating votes, counts."""
        subj = con.execute(
            "SELECT value, confidence FROM annotations WHERE image_id = ? "
            "AND field = 'subject' ORDER BY COALESCE(confidence, 0) DESC LIMIT 1",
            (image_id,),
        ).fetchone()
        ratings = con.execute(
            "SELECT value, COUNT(*) n FROM annotations WHERE image_id = ? "
            "AND field = 'rating' GROUP BY value ORDER BY n DESC",
            (image_id,),
        ).fetchall()
        models = con.execute(
            "SELECT COUNT(DISTINCT provenance_id) FROM annotations WHERE image_id = ?",
            (image_id,),
        ).fetchone()[0]
        return subj, ratings, models

    def paths(self, con, image_id):
        return [
            r["path"]
            for r in con.execute(
                "SELECT path FROM image_paths WHERE image_id = ? ORDER BY path",
                (image_id,),
            )
        ]

    def file_for(self, image_id):
        with self.conn() as con:
            row = con.execute(
                "SELECT i.sha256, p.path FROM images i JOIN image_paths p "
                "ON p.image_id = i.id WHERE i.id = ? ORDER BY p.last_seen DESC",
                (image_id,),
            ).fetchone()
        if not row:
            return None, None
        return row["path"], row["sha256"]


# ---- rendering -----------------------------------------------------------


def render_cards(store, con, rows):
    out = ['<div class="grid">']
    for r in rows:
        subj, ratings, models = store.summary(con, r["id"])
        paths = store.paths(con, r["id"])
        name = os.path.basename(paths[0]) if paths else r["sha256"][:12]
        chips = ""
        if subj:
            chips += f'<span class="chip">{e(subj["value"])}</span>'
        if ratings:
            top = ratings[0]["value"]
            chips += f'<span class="chip r-{e(top)}">{e(top)}</span>'
        out.append(
            f'<div class="card"><a href="/image/{r["id"]}">'
            f'<img loading="lazy" src="/thumb/{r["id"]}" alt="{e(name)}"></a>'
            f'<div class="meta">{chips}<div class="name">{e(name)}</div>'
            f'<div class="muted">{r["n_ann"]} values · {models} models</div>'
            f"</div></div>"
        )
    out.append("</div>")
    return "".join(out)


def sort_header(image_id, key, label, current):
    """A clickable column head: the same page, ordered by that column."""
    mark = " \u25be" if key == current else ""
    cls = ' class="on"' if key == current else ""
    return (f'<th{cls}><a href="/image/{image_id}?sort={key}">'
            f'{e(label)}{mark}</a></th>')


def verdict_detail(blob):
    """llama-guard's raw answer, its token probabilities and the context it
    was given -- all three live in the rating row's detail."""
    try:
        d = json.loads(blob) or {}
    except (ValueError, TypeError):
        return ""
    if not isinstance(d, dict):
        return ""
    bits = []
    if d.get("raw"):
        bits.append(f'<p class="mono">{e(str(d["raw"]).strip())}</p>')
    probs = d.get("logprobs")
    if isinstance(probs, dict):
        shown = ", ".join(f"p({k})={v:.3f}" for k, v in sorted(probs.items())
                          if isinstance(v, (int, float)))
        if shown:
            bits.append(f'<p class="mono">{e(shown)}</p>')
    if d.get("context"):
        bits.append('<pre class="mono" style="white-space:pre-wrap">'
                    f'{e(str(d["context"]))}</pre>')
    if not bits:
        return ""
    return ("<details><summary>what it judged</summary>"
            + "".join(bits) + "</details>")


def render_sidebar(con):
    out = ['<div class="side">']
    for title, field, limit in [
        ("characters", "subject", 18),
        ("tags", "tag", 30),
        ("sources", "source", 12),
    ]:
        rows = con.execute(
            "SELECT value, COUNT(DISTINCT image_id) n FROM annotations "
            "WHERE field = ? GROUP BY value ORDER BY n DESC, value LIMIT ?",
            (field, limit),
        ).fetchall()
        if not rows:
            continue
        out.append(f"<h3>{title}</h3>")
        for r in rows:
            out.append(
                f'<a href="/value/{field}/{urllib.parse.quote(r["value"], safe="")}">'
                f'{e(r["value"])} <span class="n">{r["n"]}</span></a>'
            )
    rows = con.execute(
        "SELECT p.model, COUNT(*) n FROM annotations a "
        "JOIN provenances p ON p.id = a.provenance_id GROUP BY p.model ORDER BY n DESC"
    ).fetchall()
    if rows:
        out.append("<h3>models</h3>")
        for r in rows:
            out.append(
                f'<a href="/?q=model:{urllib.parse.quote(r["model"])}">'
                f'{e(r["model"])} <span class="n">{r["n"]}</span></a>'
            )
    out.append("</div>")
    return "".join(out)


def render_index(store, qs, page_no):
    rows, more, total = store.search(qs, page_no)
    with store.conn() as con:
        body = [
            f"<h1>{total} image{'s' if total != 1 else ''}"
            + (f" matching <em>{e(qs)}</em>" if qs else "")
            + "</h1>",
            '<div class="layout"><div>',
            render_cards(store, con, rows) if rows else "<p class='muted'>nothing here.</p>",
        ]
        nav = []
        if page_no:
            nav.append(
                f'<a href="/?q={urllib.parse.quote(qs)}&page={page_no - 1}">← newer</a>'
            )
        if more:
            nav.append(
                f'<a href="/?q={urllib.parse.quote(qs)}&page={page_no + 1}">older →</a>'
            )
        if nav:
            body.append('<div class="pager">' + " ".join(nav) + "</div>")
        body.append("</div>")
        body.append(render_sidebar(con))
        body.append("</div>")
    return page("llm-booru", "".join(body), qs)


def render_image(store, image_id, sort="conf"):
    order = SORTS.get(sort) or SORTS["conf"]
    with store.conn() as con:
        img = con.execute("SELECT * FROM images WHERE id = ?", (image_id,)).fetchone()
        if not img:
            return None
        paths = store.paths(con, image_id)
        rows = con.execute(
            "SELECT a.field, a.key, a.value, a.confidence, a.detail, p.model, "
            "       p.id AS pid FROM annotations a "
            "JOIN provenances p ON p.id = a.provenance_id WHERE a.image_id = ? "
            # a model that scored a value at zero said "not this"; it is
            # not an answer worth a row of the page. A NULL confidence is
            # different -- the model never offered a number -- and stays.
            "AND (a.confidence IS NULL OR a.confidence > 0) "
            f"ORDER BY a.field, {order}",
            (image_id,),
        ).fetchall()
        zeros = con.execute(
            "SELECT COUNT(*) FROM annotations WHERE image_id = ? "
            "AND confidence = 0", (image_id,)).fetchone()[0]
        fails = con.execute(
            "SELECT p.model, f.error FROM failures f "
            "JOIN provenances p ON p.id = f.provenance_id WHERE f.image_id = ?",
            (image_id,),
        ).fetchall()

    name = os.path.basename(paths[0]) if paths else img["sha256"][:12]
    boxes = []
    for r in rows:
        if r["field"] == "text" and r["detail"]:
            try:
                for b in (json.loads(r["detail"]) or {}).get("boxes") or []:
                    x1, y1, x2, y2 = b["box"]
                    boxes.append((b.get("text", ""), x1 / 10, y1 / 10, x2 / 10, y2 / 10))
            except (ValueError, KeyError, TypeError):
                pass

    shot = [f'<div class="shot show" id="shot"><img src="/file/{image_id}" alt="{e(name)}">']
    for text, x1, y1, x2, y2 in boxes:
        shot.append(
            f'<div class="box" style="left:{x1:.2f}%;top:{y1:.2f}%;'
            f'width:{max(0, x2 - x1):.2f}%;height:{max(0, y2 - y1):.2f}%">'
            f"<span>{e(text)}</span></div>"
        )
    shot.append("</div>")

    left = ["".join(shot)]
    if boxes:
        left.append(
            '<p><label><input type="checkbox" checked '
            "onchange=\"document.getElementById('shot').classList.toggle('show')\"> "
            f"show {len(boxes)} ocr boxes</label></p>"
        )
    left.append(
        f'<p class="muted mono">{e(name)}<br>{img["width"]}×{img["height"]} '
        f'{e(img["mime"] or "")} · {img["bytes"]:,} bytes<br>'
        f'sha256 {e(img["sha256"])}</p>'
    )
    if len(paths) > 1:
        left.append(
            '<details><summary>%d paths</summary><p class="mono">%s</p></details>'
            % (len(paths), "<br>".join(e(p) for p in paths))
        )

    grouped = {}
    for r in rows:
        grouped.setdefault(r["field"], []).append(r)
    right = []
    for field in FIELD_ORDER + [f for f in grouped if f not in FIELD_ORDER]:
        rs = grouped.get(field)
        if not rs:
            continue
        right.append(f"<h2>{e(field)} <span class='muted'>({len(rs)})</span></h2>")
        right.append("<table><tr>%s</tr>" % "".join(
            sort_header(image_id, key, label, sort)
            for key, label in (("value", "value"), ("conf", "conf"),
                               ("model", "model"))))
        for r in rs:
            if field in LINKED_FIELDS:
                href = f'/value/{field}/{urllib.parse.quote(r["value"], safe="")}'
                val = f'<a href="{href}">{e(r["value"])}</a>'
            else:
                val = f'<span class="prose">{e(r["value"])}</span>'
            if field == "verdict" and r["detail"]:
                val += verdict_detail(r["detail"])
            if r["key"]:
                val = f'<span class="muted">{e(r["key"])}:</span> {val}'
            right.append(
                f"<tr><td>{val}</td><td>{conf_bar(r['confidence'])}</td>"
                f'<td><a class="badge" href="/provenance/{r["pid"]}">'
                f"{e(r['model'])}</a></td></tr>"
            )
        right.append("</table>")
    if zeros:
        right.append(f'<p class="muted">{zeros} value(s) scored 0 and are '
                     f'not shown.</p>')
    if fails:
        right.append("<h2>failures</h2><table>")
        for f in fails:
            right.append(
                f'<tr><td><span class="badge">{e(f["model"])}</span></td>'
                f'<td class="mono">{e(f["error"])}</td></tr>'
            )
        right.append("</table>")

    body = (
        f'<div class="detail"><div>{"".join(left)}</div>'
        f'<div>{"".join(right)}</div></div>'
    )
    return page(name, body)


def render_value(store, field, value, page_no):
    qs = f'{field}:"{value}"'
    rows, more, total = store.search(qs, page_no)
    with store.conn() as con:
        models = con.execute(
            "SELECT p.model, COUNT(*) n, ROUND(AVG(a.confidence), 3) c "
            "FROM annotations a JOIN provenances p ON p.id = a.provenance_id "
            "WHERE a.field = ? AND a.value = ? COLLATE NOCASE GROUP BY p.model "
            "ORDER BY n DESC",
            (field, value),
        ).fetchall()
        who = " ".join(
            f'<span class="chip">{e(m["model"])} ×{m["n"]}'
            + (f" · {m['c']:.2f}" if m["c"] is not None else "")
            + "</span>"
            for m in models
        )
        body = [
            f"<h1>{e(field)}: {e(value)} <span class='muted'>({total})</span></h1>",
            f"<p>{who}</p>",
            '<div class="layout"><div>',
            render_cards(store, con, rows) if rows else "<p class='muted'>nothing.</p>",
        ]
        nav = []
        base = f"/value/{field}/{urllib.parse.quote(value, safe='')}"
        if page_no:
            nav.append(f'<a href="{base}?page={page_no - 1}">← newer</a>')
        if more:
            nav.append(f'<a href="{base}?page={page_no + 1}">older →</a>')
        if nav:
            body.append('<div class="pager">' + " ".join(nav) + "</div>")
        body.append("</div>")
        body.append(render_sidebar(con))
        body.append("</div>")
    return page(f"{field}: {value}", "".join(body))


def render_provenance(store, pid):
    with store.conn() as con:
        p = con.execute("SELECT * FROM provenances WHERE id = ?", (pid,)).fetchone()
        if not p:
            return None
        paths = con.execute(
            "SELECT s.path FROM closure_paths c JOIN store_paths s "
            "ON s.id = c.store_path_id WHERE c.closure_id = ? ORDER BY s.path",
            (p["closure_id"],),
        ).fetchall()
        stats = con.execute(
            "SELECT field, COUNT(*) n, ROUND(AVG(confidence), 3) c FROM annotations "
            "WHERE provenance_id = ? GROUP BY field ORDER BY n DESC",
            (pid,),
        ).fetchall()
        n_img = con.execute(
            "SELECT COUNT(DISTINCT image_id) FROM annotations WHERE provenance_id = ?",
            (pid,),
        ).fetchone()[0]

    rows = "".join(
        f"<tr><td>{e(k)}</td><td class='mono'>{e(p[k])}</td></tr>"
        for k in ("model", "mode", "model_path", "runner_path", "engine", "created")
    )
    try:
        params = json.dumps(json.loads(p["params"]), indent=2, sort_keys=True)
    except ValueError:
        params = p["params"]
    body = [
        f'<h1>provenance {pid}: <span class="badge">{e(p["model"])}</span></h1>',
        f"<p class='muted'>{n_img} image(s) annotated by this build.</p>",
        f"<table>{rows}</table>",
        f"<h2>params</h2><pre class='mono'>{e(params)}</pre>",
        "<h2>fields</h2><table><tr><th>field</th><th>n</th><th>mean conf</th></tr>",
    ]
    for s in stats:
        mean = "" if s["c"] is None else f"{s['c']:.3f}"
        href = "/?q=" + urllib.parse.quote(f"model:{p['model']} field:{s['field']}")
        body.append(
            f'<tr><td><a href="{href}">{e(s["field"])}</a></td>'
            f'<td>{s["n"]}</td><td>{mean}</td></tr>'
        )
    body.append("</table>")
    body.append(
        f"<h2>nix store path tree <span class='muted'>({len(paths)} paths)</span></h2>"
    )
    if paths:
        body.append(
            "<details open><summary>closure</summary><p class='mono'>"
            + "<br>".join(e(r["path"]) for r in paths)
            + "</p></details>"
        )
    else:
        body.append("<p class='muted'>no closure recorded for this provenance.</p>")
    return page(f"provenance {pid}", "".join(body))


def render_stats(store):
    with store.conn() as con:
        totals = {
            k: con.execute(f"SELECT COUNT(*) FROM {t}").fetchone()[0]
            for k, t in [
                ("images", "images"),
                ("annotations", "annotations"),
                ("provenances", "provenances"),
                ("failures", "failures"),
                ("store paths", "store_paths"),
            ]
        }
        rows = con.execute(
            "SELECT * FROM model_field_stats ORDER BY model, field"
        ).fetchall()
        fields = con.execute(
            "SELECT field, COUNT(*) n, COUNT(DISTINCT image_id) imgs FROM annotations "
            "GROUP BY field ORDER BY n DESC"
        ).fetchall()
    body = [
        "<h1>store</h1><p>"
        + " · ".join(f"<b>{v:,}</b> {k}" for k, v in totals.items())
        + "</p>",
        "<h2>per model and field</h2>",
        "<table><tr><th>model</th><th>field</th><th>n</th>"
        "<th>with confidence</th><th>mean</th></tr>",
    ]
    for r in rows:
        body.append(
            f'<tr><td><a href="/?q=model:{urllib.parse.quote(r["model"])}">'
            f'{e(r["model"])}</a></td><td>{e(r["field"])}</td><td>{r["n"]}</td>'
            f'<td>{r["n_with_confidence"]}</td>'
            f'<td>{"" if r["mean_confidence"] is None else r["mean_confidence"]}</td></tr>'
        )
    body.append("</table><h2>per field</h2><table><tr><th>field</th><th>values</th>"
                "<th>images</th></tr>")
    for r in fields:
        body.append(
            f'<tr><td>{e(r["field"])}</td><td>{r["n"]}</td><td>{r["imgs"]}</td></tr>'
        )
    body.append("</table>")
    return page("stats", "".join(body))


# ---- thumbnails ----------------------------------------------------------


def thumbnail(path, sha, size, cache_dir):
    """Cached square-ish thumbnail; falls back to the original without Pillow."""
    if not cache_dir:
        return None
    out = os.path.join(cache_dir, sha[:2], f"{sha}_{size}.jpg")
    if os.path.exists(out):
        return out
    try:
        from PIL import Image, ImageOps
    except ImportError:
        return None
    try:
        os.makedirs(os.path.dirname(out), exist_ok=True)
        with Image.open(path) as im:
            im = ImageOps.exif_transpose(im)
            im = ImageOps.fit(im.convert("RGB"), (size, size), Image.LANCZOS)
            tmp = out + ".part"
            im.save(tmp, "JPEG", quality=82, optimize=True)
            os.replace(tmp, out)
        return out
    except Exception as exc:  # a broken image must not take the page down
        print(f"booru: thumbnail failed for {path}: {exc}", file=sys.stderr)
        return None


# ---- server --------------------------------------------------------------


class Handler(BaseHTTPRequestHandler):
    server_version = "llm-booru"
    store = None
    thumbs = None

    def log_message(self, fmt, *a):
        if os.environ.get("LLM_BOORU_VERBOSE"):
            super().log_message(fmt, *a)

    def send_html(self, text, code=200):
        data = text.encode()
        self.send_response(code)
        self.send_header("content-type", "text/html; charset=utf-8")
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(data)

    def send_json(self, obj, code=200):
        data = json.dumps(obj, indent=2).encode()
        self.send_response(code)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(data)

    def send_file(self, path, mime=None, immutable=False):
        try:
            with open(path, "rb") as f:
                data = f.read()
        except OSError:
            return self.send_html(page("404", "<h1>file is gone</h1>"), 404)
        self.send_response(200)
        self.send_header("content-type", mime or mimetypes.guess_type(path)[0]
                         or "application/octet-stream")
        self.send_header("content-length", str(len(data)))
        if immutable:
            self.send_header("cache-control", "public, max-age=31536000, immutable")
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(data)

    def do_HEAD(self):
        self.do_GET()

    def do_GET(self):
        url = urllib.parse.urlparse(self.path)
        parts = [urllib.parse.unquote(p) for p in url.path.strip("/").split("/") if p]
        args = urllib.parse.parse_qs(url.query)
        page_no = max(0, int((args.get("page") or ["0"])[0] or 0))
        qs = (args.get("q") or [""])[0]

        try:
            if not parts:
                return self.send_html(render_index(self.store, qs, page_no))
            if parts[0] == "stats":
                return self.send_html(render_stats(self.store))
            if parts[0] == "image" and len(parts) == 2:
                sort = (args.get("sort") or ["conf"])[0]
                html_text = render_image(self.store, int(parts[1]), sort)
                return self.send_html(html_text or page("404", "<h1>no such image</h1>"),
                                      200 if html_text else 404)
            if parts[0] == "provenance" and len(parts) == 2:
                html_text = render_provenance(self.store, int(parts[1]))
                return self.send_html(html_text or page("404", "<h1>no such provenance</h1>"),
                                      200 if html_text else 404)
            if parts[0] == "value" and len(parts) == 3:
                return self.send_html(
                    render_value(self.store, parts[1], parts[2], page_no)
                )
            if parts[0] in ("thumb", "file") and len(parts) == 2:
                image_id = int(parts[1])
                path, sha = self.store.file_for(image_id)
                if not path or not os.path.exists(path):
                    return self.send_html(page("404", "<h1>file is gone</h1>"), 404)
                if parts[0] == "file":
                    return self.send_file(path, immutable=True)
                size = min(1024, max(32, int((args.get("s") or ["256"])[0])))
                thumb = thumbnail(path, sha, size, self.thumbs)
                return self.send_file(thumb or path,
                                      "image/jpeg" if thumb else None, immutable=True)
            if parts[0] == "api" and len(parts) == 3 and parts[1] == "image":
                with self.store.conn() as con:
                    rows = [
                        dict(r)
                        for r in con.execute(
                            "SELECT model, field, key, value, confidence, detail "
                            "FROM annotation_rows WHERE image_id = ?",
                            (int(parts[2]),),
                        )
                    ]
                return self.send_json(rows)
        except ValueError:
            return self.send_html(page("400", "<h1>bad request</h1>"), 400)
        except sqlite3.Error as exc:
            return self.send_html(
                page("500", f"<h1>db error</h1><p class='mono'>{e(exc)}</p>"), 500
            )
        return self.send_html(page("404", "<h1>not found</h1>"), 404)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--db", required=True)
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8800)
    ap.add_argument("--thumbs", help="thumbnail cache dir (default: <db>.thumbs)")
    args = ap.parse_args()

    if not os.path.exists(args.db):
        sys.exit(f"booru: no such db: {args.db}")
    Handler.store = Store(os.path.abspath(args.db))
    Handler.thumbs = os.path.abspath(args.thumbs or args.db + ".thumbs")
    os.makedirs(Handler.thumbs, exist_ok=True)

    with Handler.store.conn() as con:
        counts = {
            t: con.execute(f"SELECT COUNT(*) FROM {t}").fetchone()[0]
            for t in ("images", "annotations", "provenances")
        }
    print(
        "booru: " + ", ".join(f"{v} {k[:-1]}(s)" for k, v in counts.items())
        + ("" if Handler.store.fts else "  [no FTS5: LIKE search]"),
        file=sys.stderr,
    )
    httpd = ThreadingHTTPServer((args.host, args.port), Handler)
    print(f"booru: http://{args.host}:{args.port}  (db {args.db})", file=sys.stderr)
    try:
        httpd.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
