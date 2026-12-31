"""Turns the tabs at the beginning of lines into spaces."""

import argparse
import re
import sys


def untab(line, width=4):
    head = re.match(rb"[ \t]*", line).group()
    return head.expandtabs(width) + line[len(head):]


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("-n", type=int, default=4, choices=range(1, 17), metavar="WIDTH", help="spaces per tab stop, 1 to 16 (default 4)")
    width = p.parse_args().n
    for line in sys.stdin.buffer:
        sys.stdout.buffer.write(untab(line, width))


if __name__ == "__main__":
    main()
