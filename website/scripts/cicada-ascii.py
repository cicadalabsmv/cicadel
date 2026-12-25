"""Render the Cicadel mark (design/cicada-mark.jpg) as ASCII art for the home page hero.

The page shows a heavy shell of dense glyphs over the mark's silhouette, which
crumbles and falls away to reveal the light, glowing cicada underneath.
Requires Pillow. Run from the repository root:

    python3 website/scripts/cicada-ascii.py
"""
import json
from pathlib import Path

from PIL import Image

SITE = Path(__file__).resolve().parents[1]
COLS = 64
CHAR_ASPECT = 0.55  # monospace glyph width / line height
RAMP = ' .:-=+*#%@'
HEAVY = '#%@&$8'


def main():
    image = Image.open(SITE / 'design/cicada-mark.jpg').convert('L')
    ink = image.point(lambda v: 255 if v < 128 else 0)
    left, top, right, bottom = ink.getbbox()
    pad = 12
    ink = ink.crop((left - pad, top - pad, right + pad, bottom + pad))
    width, height = ink.size
    cell_w = width / COLS
    cell_h = cell_w / CHAR_ASPECT
    rows = round(height / cell_h)
    art, shell = [], []
    for r in range(rows):
        line, heavy = '', ''
        for c in range(COLS):
            box = (int(c * cell_w), int(r * cell_h), int((c + 1) * cell_w), min(height, int((r + 1) * cell_h)))
            region = ink.crop(box)
            coverage = region.histogram()[255] / max(1, region.width * region.height)
            line += RAMP[min(len(RAMP) - 1, round(coverage * (len(RAMP) - 1)))]
            heavy += HEAVY[(r * 5 + c * 7) % len(HEAVY)] if coverage > 0.08 else ' '
        art.append(line.rstrip())
        shell.append(heavy.rstrip())
    out = {'cols': COLS, 'rows': rows, 'art': '\n'.join(art), 'shell': '\n'.join(shell)}
    (SITE / 'data/cicada.json').write_text(json.dumps(out) + '\n')
    print(f'Wrote {COLS}x{rows} ASCII cicada.')


if __name__ == '__main__':
    main()
