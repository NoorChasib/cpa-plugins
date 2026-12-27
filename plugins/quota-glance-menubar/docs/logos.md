# Provider logos

The Lettered pair and Split pill can draw a small provider logo at the
top-right of each number, and the Stacked pair and Stacked pill one over each
letter (Settings → Menu bar → Badge). The logos are plain
SVG files bundled with the app:

| Provider ID in the summary | File |
| --- | --- |
| `claude` | `Resources/Logos/claude.svg` |
| `codex` | `Resources/Logos/codex.svg` |
| `xai` | `Resources/Logos/xai.svg` |

The files are the Claude spark, the OpenAI blossom (for Codex) and the Grok
mark (for xAI), with their fills set to `currentColor` and the OpenAI
`viewBox` cropped to a square around its ink, so all three fill the badge
alike. A provider without a readable file gets no badge; the number keeps its
letter, and it is spaced and checked for look-alike letters as if badges
were off.

## Replacing a logo

1. Replace the files above, keeping their names. Each must be a
   single-colour SVG with a square `viewBox` drawn close around the mark: the
   whole `viewBox` is fitted into the badge, so empty space inside it shrinks
   the logo. The small "glyph" or "symbol" version of a brand mark works best
   at 9pt.
2. Review `Tests/GlanceCoreTests/LogoMarkTests.swift` if the artwork changes.
   The renderer supports strokes, but the three shipped marks use fills only.
   The tests check a square viewBox, ink covering more than 98% of its width
   or height, tight horizontal bounds and less than 2% empty space on the
   right. They also check that the first Codex fill uses the even-odd rule
   and that xAI has two painted shapes. If the replacement uses different
   artwork, review and update the corresponding artwork checks with it.
3. Run the tests for the three bundled files.

   ```sh
   cd plugins/quota-glance-menubar
   make test
   ```

4. Build (`make install` or `make dmg`). `scripts/build-app.sh` copies every
   `Resources/Logos/*.svg` into `Contents/Resources/Logos/`, and
   `scripts/verify-bundle.sh` fails if any of the three is missing.

To add a badge for another provider, add `Resources/Logos/<providerID>.svg`
using the summary's provider ID (1–64 ASCII letters, digits, `_` or `-`).
The app discovers the file by name. Add the provider to the logo tests and
bundle verifier to cover it in the same checks.

## What the files may contain

The app draws every painted shape in the readout's one ink: colours in the
file are ignored, `fill="none"` and zero opacity are honoured, so a file with
a coloured fill still draws as a solid mark. Supported:

- `path` (all commands, including arcs), `circle`, `ellipse`, `rect` (with
  `rx`/`ry`), `line`, `polyline`, `polygon`;
- nested `g` and `svg`, with `transform` (`matrix`, `translate`, `scale`,
  `rotate`, `skewX`, `skewY`);
- `fill`, `stroke`, `stroke-width`, `stroke-linecap`, `stroke-linejoin`,
  `fill-rule`, `opacity`, `fill-opacity`, `stroke-opacity`, `display`, and
  the same properties inside `style="…"`.

Skipped: `defs`, `clipPath`, `mask`, `symbol`/`use`, gradients, patterns,
filters, text and embedded images. Brand SVGs exported for print sometimes
use these; flatten them to plain paths first (for example, in a vector
editor, "Outline stroke" and "Flatten").

If a file cannot be read (no `viewBox` or `width`/`height`, invalid path
data, or no painted shapes), that provider has no badge. `make test`
checks only the providers named in `LogoMarkTests`.

## How they are drawn

Each logo is fitted into a 9 × 9pt square, 1pt after the number, its top 3pt
above the digits' cap height, as the board specifies. It is drawn as vectors
into the same template image as the letters and numbers, so it is crisp on
Retina displays and follows light and dark menu bars, the highlight and
Increase Contrast like the rest of the readout. The Split pill centres each
half's ink using the logo's own ink bounds, so a logo with empty space on
its right is not pushed off-centre. The Stacked pair and Stacked pill fit it
into an 8 × 8pt square instead, centred over the letter, the two centred
together on the digits; the Stacked pill centres by the logo's ink the same
way.

The same files supply the 14pt logos in Settings' windows list and the 12pt
logos in each row's pop-up menu.

## Brand marks

Anthropic, OpenAI and xAI each publish rules for using their marks. The
bundled files are the owner's choice of marks, used only to name the
provider beside its own reading.
