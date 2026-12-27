"""Generate reproducible requests for oracle.go, including raw (hex) query bytes."""
import itertools
import json
import random
import sys

FONTS = "arial arial-bold arial-bold-italic arial-italic courier-new jetbrains-mono verdana verdana-bold verdana-bold-italic".split()
STYLES = "flat flat-square plastic flat-simple flat-square-simple plastic-simple".split()
SIZES = ["3.01", "4", "7.75", "10", "11", "11.5", "13", "16", "23.1", "39", "63.125", "128", "256", "512"]
LABELS = ["", "counter", "Wi Il.?", "café Åßœ ñ", "©<>\0+\r\n\t&\"'", "字🚀ש", "АБВ δέλτα", "12.3k", "a\u0301"]
COUNTS = [-2**63, -1, 0, 7, 10, 12345678, 2**63 - 1]


def emit(n, **args):
    print(json.dumps(dict(count=str(n), **args)))


def small():
    emit(0)

    for i, face in enumerate(FONTS):
        emit(COUNTS[i % len(COUNTS)], font=face, style=STYLES[i % 6],
             fontsize=SIZES[i], text=LABELS[i], bgcolor="#C0c", textcolor="00ffAB")

    emit(-2**63, raw="ff0061ed80802b80e2")
    emit(9, text="", style="unknown", fontsize="512")
    emit(1, text="a<&\0'>+\"", style="PLASTIC", font="ARIAL", fontsize="11.3")
    emit(2, style="odd-simple", fontsize="3", font="verdana-italic")

    for c in ["", "  ", "#", "#GGG", "red", "##fff", " #fFaBcD\u3000"]:
        emit(33, bgcolor=c)

    emit(0, textcolor="bad color")

    for x in ["NaN", "1_2", "0X1.cP3", "+0x_1.a_1p+3", "5e0", "3.00001", "1_2.3_4e0_0"]:
        emit(42, fontsize=x, text="edge", style="flat-square")


def matrix():
    for i, (font, size, style, j) in enumerate(itertools.product(FONTS, SIZES, STYLES, range(5))):
        emit(COUNTS[i % len(COUNTS)], font=font, style=style, fontsize=size,
             text=LABELS[(i + j) % len(LABELS)], textcolor="Fee", bgcolor="  #bADE09  ")


def randomized(n):
    rng = random.Random(13931)
    sizes = SIZES[:11] + [str(rng.uniform(3.001, 40)) for _ in range(24)]
    chars = "".join(map(chr, range(128))) + "".join(LABELS)

    for i in range(n):
        q = dict(font=rng.choice(FONTS + ["other", "VERDANA-BOLD"]),
                 fontsize=rng.choice(sizes), style=rng.choice(STYLES + ["", "unknown-simple", "PlAsTiC", "flat"]),
                 bgcolor=rng.choice(["abc", "  #fff ", "#aB101f", "FaC", "11ab89", "dce"]),
                 textcolor=rng.choice(["ff0", "#000000", "00a", "ffffaa"]))

        if i % 17 == 0:
            q["raw"] = rng.randbytes(rng.randrange(60)).hex()
        elif i % 3 == 0:
            q["text"] = "".join(chr(rng.randrange(0x2500)) for _ in range(rng.randrange(24)))
        else:
            q["text"] = "".join(rng.choices(chars, k=rng.randrange(40)))

        emit(rng.randrange(-2**63, 2**63), **q)


def glyphs():
    starts = list(range(0, 0x2700, 64)) + list(range(0xf000, 0x10000, 64))

    for f in FONTS:
        for size in ["4", "11", "13.75", "20", "36"]:
            for start in starts:
                emit(123, font=f, fontsize=size, text="".join(map(chr, range(start, start + 64))))


def edges():
    rng = random.Random(581)

    for size in ["NaN", "+NaN", "-NaN", "inf", "-Inf", "0000.004e4", "0x.8p+4", "0x_1.4p+03",
                 "1_.2", "1_2.", "0x123456789ABCDEF012345p-76", "0x3.00000000000001p0", "1e99999"]:
        if size == "inf":
            continue  # Positive infinity is outside the safe range for Go.

        emit(-22, fontsize=size, text="foo")

    for _ in range(500):
        size = rng.uniform(3, 32)
        emit(88, fontsize=size.hex(), font=rng.choice(FONTS), text="&abc", style="flat-square")

    for n in [100000, 200000]:
        emit(0, text="W"*n)

    emit(1, text="W"*70000, fontsize="512")


if __name__ == "__main__":
    if sys.argv[1] == "small":
        small()
    elif sys.argv[1] == "matrix":
        matrix()
    elif sys.argv[1] == "glyphs":
        glyphs()
    elif sys.argv[1] == "edges":
        edges()
    else:
        randomized(int(sys.argv[1]))
