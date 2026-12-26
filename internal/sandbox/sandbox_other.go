//go:build !linux

package sandbox

import (
	"io"
	"log/slog"

	"github.com/megakuul/galactus/internal/config"
)

// Runner is not implemented outside Linux: galactusd runs agent CLIs on the
// control plane only, and the control plane is a Linux server.
type Runner struct{}

type Process struct{}

func New(cfg config.Sandbox, log *slog.Logger) (*Runner, error) { return nil, ErrUnsupported }

func (r *Runner) Start(spec Spec) (*Process, error)  { return nil, ErrUnsupported }
func (r *Runner) VisiblePath(hostPath string) string { return hostPath }
func (r *Runner) Limits() string                     { return "" }
func (r *Runner) Visible(path string) bool           { return true }
func (r *Runner) Enabled() bool                      { return false }
func (r *Runner) Path() string                       { return "" }
func (r *Runner) MissingTools() []string             { return nil }
func (r *Runner) NixDaemon() bool                    { return false }

func (p *Process) Stdin() io.WriteCloser       { return nil }
func (p *Process) Stdout() io.Reader           { return nil }
func (p *Process) Stderr() io.Reader           { return nil }
func (p *Process) TTY() io.ReadWriter          { return nil }
func (p *Process) Resize(cols, rows int) error { return ErrUnsupported }
func (p *Process) Interrupt() error            { return ErrUnsupported }
func (p *Process) Terminate() error            { return ErrUnsupported }
func (p *Process) Kill()                       {}
func (p *Process) Done() <-chan struct{}       { return nil }
func (p *Process) Wait() (Exit, error)         { return Exit{}, ErrUnsupported }

// Processes, Look, Usage and Stop: see usage_linux.go.
type Processes struct{}

func Look() (*Processes, error)                { return nil, ErrUnsupported }
func (p *Process) Usage(*Processes) Usage      { return Usage{} }
func (p *Process) Stop(Command, string) error  { return ErrUnsupported }
