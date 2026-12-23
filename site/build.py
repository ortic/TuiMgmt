#!/usr/bin/env python3
"""Builds the website in site/ into a folder for GitHub Pages.

The version, the download links and the release's highlights come from the
newest published release on GitHub and are written into the page, so it
needs nothing from GitHub when it's viewed. Without a release yet, the page
offers building from source instead. .github/workflows/pages.yml runs this
when the site changes and when a release is published; locally:

    python3 site/build.py                    # into dist-site/
    python3 -m http.server -d dist-site      # http://localhost:8000

GH_TOKEN (or GITHUB_TOKEN) is used for the API call when set; without it
GitHub allows 60 calls an hour. --release-json takes the release from a file
instead (the API's JSON for one release), --no-release builds the page as if
there were none.
"""

import argparse
import html
import json
import os
import re
import shutil
import sys
import urllib.error
import urllib.request
from datetime import datetime
from pathlib import Path

REPO = "ortic/TuiMgmt"
ROOT = Path(__file__).resolve().parent.parent
SITE = ROOT / "site"

# What each file of a release is, from its name, in the page's order.
KINDS = [
    (r"install\.sh", "install.sh (amd64 and arm64)"),
    (r"tuimgmt_[^_]+_amd64\.deb", "Debian package, amd64 (.deb)"),
    (r"tuimgmt_[^_]+_arm64\.deb", "Debian package, arm64 (.deb)"),
    (r"tuimgmt-linux-amd64", "Binary, amd64"),
    (r"tuimgmt-linux-arm64", "Binary, arm64"),
]
# Files that releases before tuimgmt-fleet don't have.
OPTIONAL = [
    (r"tuimgmt-fleet-darwin-arm64", "tuimgmt-fleet for your computer, macOS (Apple silicon)"),
    (r"tuimgmt-fleet-darwin-amd64", "tuimgmt-fleet for your computer, macOS (Intel)"),
    (r"tuimgmt-fleet-linux-amd64", "tuimgmt-fleet for your computer, Linux amd64"),
    (r"tuimgmt-fleet-linux-arm64", "tuimgmt-fleet for your computer, Linux arm64"),
]
CHECKSUMS = "SHA256SUMS"


def fetch_latest():
    """The newest release, or None when there is none yet."""
    req = urllib.request.Request(
        f"https://api.github.com/repos/{REPO}/releases/latest",
        headers={"Accept": "application/vnd.github+json", "User-Agent": "tuimgmt-site-build"},
    )
    token = os.environ.get("GH_TOKEN") or os.environ.get("GITHUB_TOKEN")
    if token:
        req.add_header("Authorization", f"Bearer {token}")
    try:
        with urllib.request.urlopen(req, timeout=30) as res:
            return json.load(res)
    except urllib.error.HTTPError as e:
        if e.code == 404:
            return None
        raise


def classify(assets):
    """[(label, asset)] in the page's order, and the problems found."""
    found, problems = [], []
    used = {CHECKSUMS}
    for pattern, label in KINDS + OPTIONAL:
        match = [a for a in assets if re.fullmatch(pattern, a["name"])]
        if not match and (pattern, label) in OPTIONAL:
            continue
        if len(match) != 1:
            problems.append(f"{len(match)} files match {pattern}")
            continue
        used.add(match[0]["name"])
        found.append((label, match[0]))
    if not any(a["name"] == CHECKSUMS for a in assets):
        problems.append(f"no {CHECKSUMS}")
    for a in assets:
        if a["name"] not in used:
            print(f"::warning::{a['name']} isn't on the download page; add it to KINDS in site/build.py")
    return found, problems


def size(n):
    if n < 1048576:
        return f"{n / 1024:.0f} KB"
    return f"{n / 1048576:.1f} MB"


def esc(text):
    return html.escape(text, quote=True)


def inline_md(text):
    """The Markdown of a release note line: code, bold, italics, links, #123."""
    out = []
    for part in re.split(r"(`[^`]+`)", text):
        if part.startswith("`") and part.endswith("`") and len(part) > 1:
            out.append(f"<code>{esc(part[1:-1])}</code>")
            continue
        part = esc(part)
        part = re.sub(r"\[([^\]]+)\]\((https?://[^)\s]+)\)", r'<a href="\2">\1</a>', part)
        part = re.sub(r"\*\*(.+?)\*\*", r"<strong>\1</strong>", part)
        part = re.sub(r"(?<![\w*])\*(?!\s)(.+?)(?<!\s)\*(?![\w*])", r"<em>\1</em>", part)
        part = re.sub(r"(?<![\w/&])#(\d+)\b", rf'<a href="https://github.com/{REPO}/issues/\1">#\1</a>', part)
        out.append(part)
    return "".join(out)


def highlights(body):
    """The bullets under "## Highlights" in the release notes, as <li>s."""
    match = re.search(r"^## Highlights\s*$(.*?)(?=^## |\Z)", body or "", re.M | re.S)
    if not match:
        return ""
    items = []
    for line in match.group(1).splitlines():
        if re.match(r"^[-*] ", line):
            items.append(line[2:].strip())
        elif line.startswith("  ") and items:
            items[-1] += " " + line.strip()
    return "\n".join(f"<li>{inline_md(item)}</li>" for item in items)


def cut(page, name):
    """Removes the block <!-- name --> … <!-- /name -->."""
    return re.sub(rf"<!-- {name} -->.*?<!-- /{name} -->\n?", "", page, flags=re.S)


def keep(page, name):
    """Keeps the block's content, drops its markers."""
    return re.sub(rf"<!-- /?{name} -->\n?", "", page)


def render(release, base_url):
    page = (SITE / "index.html").read_text(encoding="utf-8")
    values = {"base_url": esc(base_url.rstrip("/") + "/")}

    if release is None:
        page = keep(cut(cut(page, "release"), "highlights"), "unreleased")
        values["version_note"] = "Not released yet · build it from source"
    else:
        found, problems = classify(release["assets"])
        if problems:
            sys.exit(
                f"The page can't offer every file of {release['tag_name']}:\n  "
                + "\n  ".join(problems)
                + "\nFix the release or KINDS in site/build.py."
            )
        tag = release["tag_name"]
        date = datetime.fromisoformat(release["published_at"].replace("Z", "+00:00"))
        checksums = next(a for a in release["assets"] if a["name"] == CHECKSUMS)
        deb = next(a for label, a in found if a["name"].endswith("_amd64.deb"))
        values.update({
            "tag": esc(tag),
            "version": esc(tag.removeprefix("v")),
            "date": f"{date:%B} {date.day}, {date.year}",
            "release_url": esc(release["html_url"]),
            "checksums_url": esc(checksums["browser_download_url"]),
            "deb_name": esc(deb["name"]),
            "deb_url": esc(deb["browser_download_url"]),
            "highlights": highlights(release.get("body")),
            "links": "\n".join(
                f'<li><a href="{esc(a["browser_download_url"])}">{esc(label)}</a>'
                f'<span class="size">{size(a["size"])}</span></li>'
                for label, a in found
            ),
        })
        values["version_note"] = f"Version {values['version']} · {values['date']}"
        page = keep(cut(page, "unreleased"), "release")
        page = cut(page, "highlights") if not values["highlights"] else keep(page, "highlights")

    def fill(match):
        key = match.group(1)
        if key not in values:
            sys.exit(f"site/index.html: no value for {{{{{key}}}}}")
        return values[key]

    return re.sub(r"\{\{\s*(\w+)\s*\}\}", fill, page)


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--out", type=Path, default=ROOT / "dist-site")
    parser.add_argument("--base-url", default="https://ortic.github.io/TuiMgmt/",
                        help="where the site is published, for its canonical and preview links")
    parser.add_argument("--release-json", type=Path, help="the release's API JSON instead of asking GitHub")
    parser.add_argument("--no-release", action="store_true", help="build the page as if there were no release")
    args = parser.parse_args()

    if args.no_release:
        release = None
    elif args.release_json:
        release = json.loads(args.release_json.read_text())
    else:
        release = fetch_latest()
    page = render(release, args.base_url)

    out = args.out
    if out.exists():
        shutil.rmtree(out)
    out.mkdir(parents=True)
    (out / "index.html").write_text(page, encoding="utf-8")
    for name in ("style.css", "site.js", "icon.svg"):
        shutil.copy2(SITE / name, out / name)
    shots = out / "img"
    shots.mkdir()
    for name in sorted(set(re.findall(r"img/([\w-]+\.png)", page))):
        shutil.copy2(ROOT / "docs" / "img" / name, shots / name)
    print(f"{release['tag_name'] if release else 'no release'}: {out / 'index.html'}")


if __name__ == "__main__":
    main()
