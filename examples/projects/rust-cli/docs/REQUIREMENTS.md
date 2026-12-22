# tally: requirements

- R1 `tally FILE...` prints `lines words bytes crlf name` per file and a `total` row for more than one file.
- R2 Without files it reads standard input and names it "-".
- R3 A last line without a newline counts as a line. CRLF lines count once, and are reported in their own column.
- R4 An unreadable file is reported on stderr; the others are still counted; exit status 1.
- R5 `tally --version` prints the version, including the git revision in Nix builds.
- R6 The test suite passes unchanged on Linux, macOS and Windows.
- R7 No runtime dependencies besides the standard library.

## Out of scope for now

- Unicode-aware word splitting; counting characters.
- JSON output.
