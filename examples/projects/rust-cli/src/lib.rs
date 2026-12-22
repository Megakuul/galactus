//! Counting, kept free of I/O so it is tested the same way on every OS.

/// Counts of one input.
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub struct Counts {
    pub lines: u64,
    pub words: u64,
    pub bytes: u64,
    /// Lines ending in "\r\n". Reported because a file checked out on
    /// Windows often differs from the same file on Linux only in this.
    pub crlf: u64,
}

impl Counts {
    /// Counts `data`. A last line without a terminating newline still
    /// counts as a line, unlike `wc -l`.
    pub fn of(data: &[u8]) -> Counts {
        let mut c = Counts {
            bytes: data.len() as u64,
            ..Counts::default()
        };
        let mut in_word = false;
        for (i, &b) in data.iter().enumerate() {
            if b == b'\n' {
                c.lines += 1;
                if i > 0 && data[i - 1] == b'\r' {
                    c.crlf += 1;
                }
            }
            let space = b.is_ascii_whitespace();
            if !space && !in_word {
                c.words += 1;
            }
            in_word = !space;
        }
        if data.last().is_some_and(|&b| b != b'\n') {
            c.lines += 1;
        }
        c
    }

    pub fn add(&mut self, o: Counts) {
        self.lines += o.lines;
        self.words += o.words;
        self.bytes += o.bytes;
        self.crlf += o.crlf;
    }
}

/// One output line: counts and a name, separated by single spaces.
pub fn format_row(c: Counts, name: &str) -> String {
    format!("{} {} {} {} {}", c.lines, c.words, c.bytes, c.crlf, name)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn empty() {
        assert_eq!(Counts::of(b""), Counts::default());
    }

    #[test]
    fn last_line_without_newline_counts() {
        let c = Counts::of(b"one two\nthree");
        assert_eq!((c.lines, c.words, c.bytes, c.crlf), (2, 3, 13, 0));
    }

    #[test]
    fn crlf_lines_count_like_lf_lines() {
        let lf = Counts::of(b"a b\nc\n");
        let crlf = Counts::of(b"a b\r\nc\r\n");
        assert_eq!((lf.lines, lf.words), (crlf.lines, crlf.words));
        assert_eq!(crlf.crlf, 2);
        assert_eq!(lf.crlf, 0);
    }

    #[test]
    fn non_ascii_is_counted_in_bytes() {
        let c = Counts::of("grüße welt\n".as_bytes());
        assert_eq!((c.lines, c.words, c.bytes), (1, 2, 13));
    }

    #[test]
    fn totals_add_up() {
        let mut t = Counts::default();
        t.add(Counts::of(b"a\n"));
        t.add(Counts::of(b"b c\r\n"));
        assert_eq!(format_row(t, "total"), "2 3 7 1 total");
    }
}
