package filetext

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime/debug"
	"strings"
	"time"
)

// A few bytes can be made to take any amount of memory once they are parsed,
// in more ways than limits in the parsers can cover. So Galactus reads no
// attached file itself: this executable does, as a process of its own that the
// caller starts in a sandbox (Command), with an end to the memory it gets.

// HelperMemory is what the helper may take, and each program it starts.
const HelperMemory = 1 << 30

// toolTimeout bounds one program that reads a file.
const toolTimeout = 30 * time.Second

// Tools are the programs the helper starts for what Go cannot parse.
var Tools = []string{"bsdtar", "bsdcat", "pdftotext", "pdfimages", "pdftoppm"}

const helperArg = "__galactus-readfile"

// Command returns the arguments that make this executable read file, called
// name, and write what it finds to its output for Decode. It unpacks into the
// directory it runs in. tools has the paths of those of Tools that there are.
func Command(self string, tools map[string]string, timeout time.Duration, name, file string) []string {
	argv := []string{self, helperArg, timeout.String(), name, file}
	for n, p := range tools {
		argv = append(argv, n+"="+p)
	}
	return argv
}

// Decode reads what the helper wrote. An error says that it did not get there.
func Decode(src io.Reader) (Content, error) {
	var c Content
	err := gob.NewDecoder(io.LimitReader(src, 256<<20)).Decode(&c)
	return c, err
}

// Before main, like the forwarder of the sandbox: it must work for galactusd
// and for every test program.
func init() {
	if len(os.Args) < 5 || os.Args[1] != helperArg {
		return
	}
	if err := help(os.Args[2], os.Args[3], os.Args[4], os.Args[5:]); err != nil {
		fmt.Fprintln(os.Stderr, "reading the file:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func help(timeout, name, file string, tools []string) error {
	if err := limitSelf(HelperMemory); err != nil {
		return err
	}
	debug.SetMemoryLimit(HelperMemory / 4 * 3)
	most, err := time.ParseDuration(timeout)
	if err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	paths := map[string]string{}
	for _, t := range tools {
		if n, p, ok := strings.Cut(t, "="); ok {
			paths[n] = p
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), most)
	defer cancel()
	c, err := Reader{Tool: runner(paths), Dir: "."}.Read(ctx, name, f)
	if err != nil {
		return err
	}
	return gob.NewEncoder(os.Stdout).Encode(c)
}

func runner(paths map[string]string) Tool {
	return func(ctx context.Context, out io.Writer, name string, args []string, file string) error {
		bin := paths[name]
		if bin == "" {
			return fmt.Errorf("%s: %w", name, ErrNoTool)
		}
		ctx, cancel := context.WithTimeout(ctx, toolTimeout)
		defer cancel()
		argv := make([]string, len(args))
		for i, a := range args {
			argv[i] = strings.ReplaceAll(a, "{}", file)
		}
		cmd := exec.CommandContext(ctx, bin, argv...)
		cmd.Stdout, cmd.WaitDelay = out, time.Second
		return errors.Join(cmd.Run(), ctx.Err())
	}
}
