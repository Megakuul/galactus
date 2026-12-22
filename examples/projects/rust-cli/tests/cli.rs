//! Runs the built binary. Paths come from std::env::temp_dir and Path::join,
//! never from string concatenation, so the test runs unchanged on Windows.

use std::fs;
use std::io::Write;
use std::path::PathBuf;
use std::process::{Command, Stdio};

fn tally() -> Command {
    Command::new(env!("CARGO_BIN_EXE_tally"))
}

fn temp_file(name: &str, content: &[u8]) -> PathBuf {
    let dir = std::env::temp_dir().join(format!("tally-test-{}", std::process::id()));
    fs::create_dir_all(&dir).unwrap();
    let p = dir.join(name);
    fs::write(&p, content).unwrap();
    p
}

fn stdout_lines(out: &std::process::Output) -> Vec<String> {
    String::from_utf8(out.stdout.clone())
        .unwrap()
        .lines() // accepts "\n" and "\r\n"
        .map(str::to_owned)
        .collect()
}

#[test]
fn files_and_total() {
    let a = temp_file("a.txt", b"one two\nthree\n");
    let b = temp_file("b.txt", b"x\r\ny\r\n");
    let out = tally().arg(&a).arg(&b).output().unwrap();
    assert!(out.status.success());
    let lines = stdout_lines(&out);
    assert_eq!(lines.len(), 3);
    assert!(lines[0].starts_with("2 3 14 0 "), "{lines:?}");
    assert!(lines[1].starts_with("2 2 6 2 "), "{lines:?}");
    assert_eq!(lines[2], "4 5 20 2 total");
}

#[test]
fn stdin() {
    let mut child = tally()
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .unwrap();
    child
        .stdin
        .take()
        .unwrap()
        .write_all(b"hello world")
        .unwrap();
    let out = child.wait_with_output().unwrap();
    assert!(out.status.success());
    assert_eq!(stdout_lines(&out), vec!["1 2 11 0 -"]);
}

#[test]
fn missing_file_fails_but_counts_the_rest() {
    let a = temp_file("c.txt", b"z\n");
    let missing = std::env::temp_dir().join("tally-does-not-exist.txt");
    let out = tally().arg(&a).arg(&missing).output().unwrap();
    assert_eq!(out.status.code(), Some(1));
    assert_eq!(stdout_lines(&out).len(), 2);
    assert!(String::from_utf8_lossy(&out.stderr).contains("tally-does-not-exist.txt"));
}
