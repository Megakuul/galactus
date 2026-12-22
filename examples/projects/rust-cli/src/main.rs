use std::io::{self, Read, Write};
use std::path::Path;
use std::process::ExitCode;

use tally::{Counts, format_row};

const USAGE: &str = "usage: tally [--version] [FILE...]

Prints, per file, the number of lines, words, bytes and CRLF line endings,
then the file name. With several files a total follows. Without files it
reads standard input. Exit status 1 if a file could not be read.";

fn version() -> &'static str {
    // Set by the Nix build from git; cargo builds report Cargo.toml's.
    option_env!("TALLY_VERSION").unwrap_or(env!("CARGO_PKG_VERSION"))
}

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match args.first().map(String::as_str) {
        Some("-h" | "--help") => {
            println!("{USAGE}");
            return ExitCode::SUCCESS;
        }
        Some("--version") => {
            println!("tally {}", version());
            return ExitCode::SUCCESS;
        }
        _ => {}
    }

    let mut out = io::stdout().lock();
    if args.is_empty() {
        let mut data = Vec::new();
        if let Err(e) = io::stdin().read_to_end(&mut data) {
            eprintln!("tally: stdin: {e}");
            return ExitCode::FAILURE;
        }
        let _ = writeln!(out, "{}", format_row(Counts::of(&data), "-"));
        return ExitCode::SUCCESS;
    }

    let mut total = Counts::default();
    let mut failed = false;
    for name in &args {
        match std::fs::read(Path::new(name)) {
            Ok(data) => {
                let c = Counts::of(&data);
                total.add(c);
                let _ = writeln!(out, "{}", format_row(c, name));
            }
            Err(e) => {
                eprintln!("tally: {name}: {e}");
                failed = true;
            }
        }
    }
    if args.len() > 1 {
        let _ = writeln!(out, "{}", format_row(total, "total"));
    }
    if failed {
        ExitCode::FAILURE
    } else {
        ExitCode::SUCCESS
    }
}
