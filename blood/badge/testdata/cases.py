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


if __name__ == "__main__":
    if sys.argv[1] == "small":
        small()
    elif sys.argv[1] == "matrix":
        matrix()
    else:
        randomized(int(sys.argv[1]))
