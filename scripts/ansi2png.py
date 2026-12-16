#!/usr/bin/env python3
"""Renders a terminal capture with colours (tmux capture-pane -e -p) as a PNG
screenshot in a window frame:

    scripts/ansi2png.py capture.ans out.png [columns rows]

Box lines and block characters are drawn as shapes, so borders and bars join
cleanly between rows. Needs Pillow and JetBrains Mono (fonts-jetbrains-mono).
"""
import re
import sys

from PIL import Image, ImageDraw, ImageFont

FONT = "/usr/share/fonts/truetype/jetbrains-mono/JetBrainsMono-Regular.ttf"
BOLD = "/usr/share/fonts/truetype/jetbrains-mono/JetBrainsMono-Bold.ttf"
SIZE = 26           # font size in px (the image is meant to be shown at half size)
LINE = 1.32         # cell height relative to the font size
PAD = 36            # space between frame and text
BAR = 56            # height of the title bar

PALETTE = [  # 16 colours, Dracula-like
    "#21222c", "#ff5555", "#50fa7b", "#f1fa8c", "#bd93f9", "#ff79c6", "#8be9fd", "#e6e6e6",
    "#6c7393", "#ff6e6e", "#69ff94", "#ffffa5", "#c9a7ff", "#ff92df", "#a4ffff", "#ffffff",
]
FG, BG = "#e6e6e6", "#282a36"


def xterm256(n):
    if n < 16:
        return PALETTE[n]
    if n < 232:
        n -= 16
        lv = [0, 95, 135, 175, 215, 255]
        return "#%02x%02x%02x" % (lv[n // 36], lv[n // 6 % 6], lv[n % 6])
    v = 8 + (n - 232) * 10
    return "#%02x%02x%02x" % (v, v, v)


def parse(text, cols, rows):
    """Returns rows of cells: (char, fg, bg, bold)."""
    grid = []
    for line in text.split("\n")[:rows]:
        fg, bg, bold, rev = None, None, False, False
        cells = []
        for part in re.split(r"(\x1b\[[0-9;:]*[A-Za-z])", line):
            if part.startswith("\x1b["):
                if not part.endswith("m"):
                    continue
                codes = [int(c) if c else 0 for c in part[2:-1].replace(":", ";").split(";")]
                i = 0
                while i < len(codes):
                    c = codes[i]
                    if c == 0:
                        fg, bg, bold, rev = None, None, False, False
                    elif c == 1:
                        bold = True
                    elif c == 22:
                        bold = False
                    elif c == 7:
                        rev = True
                    elif c == 27:
                        rev = False
                    elif 30 <= c <= 37:
                        fg = PALETTE[c - 30]
                    elif 90 <= c <= 97:
                        fg = PALETTE[c - 90 + 8]
                    elif 40 <= c <= 47:
                        bg = PALETTE[c - 40]
                    elif 100 <= c <= 107:
                        bg = PALETTE[c - 100 + 8]
                    elif c == 39:
                        fg = None
                    elif c == 49:
                        bg = None
                    elif c in (38, 48) and i + 1 < len(codes):
                        if codes[i + 1] == 5 and i + 2 < len(codes):
                            col = xterm256(codes[i + 2])
                            i += 2
                        elif codes[i + 1] == 2 and i + 4 < len(codes):
                            col = "#%02x%02x%02x" % tuple(codes[i + 2:i + 5])
                            i += 4
                        else:
                            col = None
                        if c == 38:
                            fg = col
                        else:
                            bg = col
                    i += 1
                continue
            for ch in part:
                f, b = fg or FG, bg
                if rev:
                    f, b = (bg or BG), (fg or FG)
                cells.append((ch, f, b, bold))
        cells = cells[:cols] + [(" ", FG, None, False)] * (cols - len(cells))
        grid.append(cells)
    while len(grid) < rows:
        grid.append([(" ", FG, None, False)] * cols)
    return grid


def draw_shape(d, ch, x, y, w, h, color):
    """Box lines, rounded corners and blocks; False if ch isn't one."""
    t = max(2, round(SIZE / 13))
    cx, cy = x + w // 2, y + h // 2
    if ch == "─":
        d.rectangle([x, cy - t // 2, x + w, cy - t // 2 + t - 1], fill=color)
    elif ch == "│":
        d.rectangle([cx - t // 2, y, cx - t // 2 + t - 1, y + h], fill=color)
    elif ch in "╭╮╰╯":
        r = min(w, h) // 2
        # horizontal and vertical half lines, joined by an arc
        right = ch in "╭╰"
        down = ch in "╭╮"
        hx0, hx1 = (cx + r, x + w) if right else (x, cx - r)
        vy0, vy1 = (cy + r, y + h) if down else (y, cy - r)
        d.rectangle([hx0, cy - t // 2, hx1, cy - t // 2 + t - 1], fill=color)
        d.rectangle([cx - t // 2, vy0, cx - t // 2 + t - 1, vy1], fill=color)
        bx = cx if right else cx - 2 * r
        by = cy if down else cy - 2 * r
        start = {"╭": 180, "╮": 270, "╰": 90, "╯": 0}[ch]
        d.arc([bx - t // 2, by - t // 2, bx + 2 * r + t // 2 - 1, by + 2 * r + t // 2 - 1], start, start + 90, fill=color, width=t)
    elif ch == "█":
        d.rectangle([x, y + h * 0.2, x + w, y + h * 0.8], fill=color)
    elif ch == "░":
        d.rectangle([x, y + h * 0.2, x + w, y + h * 0.8], fill=blend(color, BG, 0.25))
    else:
        return False
    return True


def blend(a, b, k):
    a, b = [int(a[i:i + 2], 16) for i in (1, 3, 5)], [int(b[i:i + 2], 16) for i in (1, 3, 5)]
    return "#%02x%02x%02x" % tuple(round(a[i] * k + b[i] * (1 - k)) for i in range(3))


def render(src, dst, cols, rows):
    grid = parse(open(src, encoding="utf-8").read(), cols, rows)
    font, bold = ImageFont.truetype(FONT, SIZE), ImageFont.truetype(BOLD, SIZE)
    cw = round(font.getlength("M"))
    ch = round(SIZE * LINE)
    W, H = cols * cw + 2 * PAD, rows * ch + 2 * PAD + BAR
    img = Image.new("RGBA", (W, H), (0, 0, 0, 0))
    d = ImageDraw.Draw(img)
    d.rounded_rectangle([0, 0, W - 1, H - 1], radius=18, fill=BG, outline="#44475a", width=2)
    for i, c in enumerate(["#ff5f57", "#febc2e", "#28c840"]):
        d.ellipse([28 + i * 36, 20, 28 + i * 36 + 18, 38], fill=c)
    asc, desc = font.getmetrics()
    for r, row in enumerate(grid):
        y = PAD + BAR + r * ch
        for c, (glyph, fg, bg, b) in enumerate(row):
            x = PAD + c * cw
            if bg:
                d.rectangle([x, y, x + cw, y + ch], fill=bg)
        for c, (glyph, fg, bg, b) in enumerate(row):
            x = PAD + c * cw
            if glyph == " " or draw_shape(d, glyph, x, y, cw, ch, fg):
                continue
            d.text((x, y + (ch - asc - desc) // 2), glyph, font=bold if b else font, fill=fg)
    img.save(dst, optimize=True)


if __name__ == "__main__":
    a = sys.argv[1:]
    render(a[0], a[1], int(a[2]) if len(a) > 2 else 100, int(a[3]) if len(a) > 3 else 28)
