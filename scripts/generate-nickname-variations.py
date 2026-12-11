#!/usr/bin/env python3
"""Generate the nickname variation sequence table from pinned Unicode releases."""

import struct
from pathlib import Path
from urllib.request import urlopen


UCD = "https://www.unicode.org/Public/17.0.0/ucd/"
IVD = "https://www.unicode.org/ivd/data/2025-07-14/IVD_Sequences.txt"
OUT = Path(__file__).resolve().parents[1] / "internal/storage/nickname_variations.bin"


def records(url):
    with urlopen(url, timeout=30) as response:
        for line in response.read().decode("utf-8").splitlines():
            record = line.partition("#")[0].strip()
            if record:
                yield [field.strip() for field in record.split(";")]


def variation_pairs(url):
    for sequence, *_ in records(url):
        yield tuple(int(codepoint, 16) for codepoint in sequence.split())


def default_emoji_bases():
    for codepoints, prop, *_ in records(UCD + "emoji/emoji-data.txt"):
        if prop == "Emoji_Presentation":
            bounds = [int(codepoint, 16) for codepoint in codepoints.split("..")]
            yield from range(bounds[0], bounds[-1] + 1)


def selector_index(selector):
    # Match nicknameVariationSelectorIndex in internal/storage/nickname_variation.go.
    if 0x180B <= selector <= 0x180F:
        return selector - 0x180B
    if 0xFE00 <= selector <= 0xFE0F:
        return 5 + selector - 0xFE00
    if 0xE0100 <= selector <= 0xE01EF:
        return 21 + selector - 0xE0100
    raise ValueError(f"Unknown variation selector U+{selector:04X}")


def main():
    default_emoji = set(default_emoji_bases())
    pairs = dict.fromkeys(variation_pairs(IVD), False)
    compatibility_ideographs = {}
    for sequence, description, *_ in records(UCD + "StandardizedVariants.txt"):
        base, selector = (int(codepoint, 16) for codepoint in sequence.split())
        pairs[base, selector] = False
        prefix = "CJK COMPATIBILITY IDEOGRAPH-"
        if description.startswith(prefix):
            compatibility_ideographs[int(description[len(prefix):], 16)] = base, selector
    for base, selector in variation_pairs(UCD + "emoji/emoji-variation-sequences.txt"):
        pairs[base, selector] = selector == (0xFE0F if base in default_emoji else 0xFE0E)

    with OUT.open("wb") as dest:
        dest.write(struct.pack(">I", len(pairs)))
        for (base, selector), default_style in sorted(pairs.items()):
            key = (base << 9) | selector_index(selector)
            dest.write(struct.pack(">I", (key << 1) | default_style))
        for compatibility, (base, selector) in sorted(compatibility_ideographs.items()):
            dest.write(struct.pack(">III", compatibility, base, selector))


if __name__ == "__main__":
    main()
