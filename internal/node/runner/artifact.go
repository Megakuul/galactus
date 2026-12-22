package runner

import (
	"archive/tar"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Build results leave a node the way everything else does: as the output of
// a job. A job whose argv is
//
//	galactus-node cat <file>...
//	galactus-node tar <path>...
//
// runs the helper itself in the workspace (see Runner.selfArgv) and streams
// the files, or a tar archive of files and directories, through its stdout.
// Job output is binary safe, ordered, flow controlled and survives a
// reconnect, so nothing else is needed, and it works the same on Windows,
// which has no cat.

// artifactBuffer is large so that a file travels in few, big output chunks.
const artifactBuffer = 1 << 20

// CatMain writes the named files to out. It returns the process exit code.
func CatMain(paths []string, out, errOut io.Writer) int {
	if len(paths) == 0 {
		fmt.Fprintln(errOut, "galactus-node cat: no file given")
		return 2
	}
	buf := make([]byte, artifactBuffer)
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			fmt.Fprintf(errOut, "galactus-node cat: %v\n", err)
			return 1
		}
		_, err = io.CopyBuffer(onlyWriter{out}, onlyReader{f}, buf)
		f.Close()
		if err != nil {
			fmt.Fprintf(errOut, "galactus-node cat: %s: %v\n", p, err)
			return 1
		}
	}
	return 0
}

// onlyWriter and onlyReader hide ReadFrom and WriteTo, so that io.CopyBuffer
// really uses the large buffer instead of the kernel's 64 KiB pipe steps.
type onlyWriter struct{ io.Writer }
type onlyReader struct{ io.Reader }

// TarMain writes a tar archive of the named files and directories to out.
// Paths are stored as given, slash-separated; symbolic links are stored as
// links and not followed.
func TarMain(paths []string, out, errOut io.Writer) int {
	if len(paths) == 0 {
		fmt.Fprintln(errOut, "galactus-node tar: no path given")
		return 2
	}
	tw := tar.NewWriter(out)
	buf := make([]byte, artifactBuffer)
	add := func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		link := ""
		if fi.Mode()&fs.ModeSymlink != 0 {
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		} else if !fi.Mode().IsRegular() && !fi.IsDir() {
			return nil // sockets, devices: not build results
		}
		h, err := tar.FileInfoHeader(fi, filepath.ToSlash(link))
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(p)
		if fi.IsDir() {
			h.Name += "/"
		}
		// Who built it on the node means nothing where it is unpacked.
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		// Exactly the size in the header, even if the file grows meanwhile.
		_, err = io.CopyBuffer(onlyWriter{tw}, io.LimitReader(f, h.Size), buf)
		return err
	}
	for _, p := range paths {
		if err := filepath.WalkDir(filepath.Clean(p), add); err != nil {
			fmt.Fprintf(errOut, "galactus-node tar: %v\n", err)
			return 1
		}
	}
	if err := tw.Close(); err != nil {
		fmt.Fprintf(errOut, "galactus-node tar: %v\n", err)
		return 1
	}
	return 0
}
