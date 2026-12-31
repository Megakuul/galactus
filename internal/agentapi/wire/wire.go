// Package wire is the protocol between the `galactus` CLI inside a session
// sandbox and the agent API server (internal/agentapi) on the other end of the
// session's unix socket. It is plain HTTP/1.1 with JSON bodies, except for
// job and exec streams, which use the small framing below.
//
// Every request is implicitly scoped to the session that owns the socket, so
// no request carries a session or project ID.
//
// The JSON field names are also what the CLI prints with --json, so they are
// a contract with the agents' scripts: add fields, do not rename them.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/proto"
)

// EnvSocket names the environment variable holding the socket path.
const EnvSocket = "GALACTUS_SOCKET"

// HTTP paths. {id} is a job, question, preview or deployment ID; {cluster}
// is the name of a cluster.
const (
	PathNodes          = "/v1/nodes"                       // GET -> []NodeView
	PathRun            = "/v1/run"                         // POST RunRequest, upgrades to frames
	PathJobs           = "/v1/jobs"                        // GET -> []JobInfo
	PathJobCancel      = "/v1/jobs/{id}/cancel"            // POST -> JobInfo
	PathJobLogs        = "/v1/jobs/{id}/logs"              // GET [?follow=1] -> frames
	PathQuestions      = "/v1/questions"                   // GET -> []core.Question (open), POST AskRequest -> core.Question
	PathQuestionImages = "/v1/question-images"             // POST ?name=, the picture as the body -> QuestionImage
	PathQuestion       = "/v1/questions/{id}"              // GET [?wait=1&timeout=5m] -> core.Question
	PathScreens        = "/v1/screens"                     // POST ScreenRequest -> ScreenView
	PathScreen         = "/v1/screens/{id}"                // DELETE -> ScreenView
	PathScreenshot     = "/v1/screenshot"                  // GET ?node= or ?job= -> image/png
	PathPR             = "/v1/pr"                          // POST PRRequest -> ShipResult (the older name of PathShip)
	PathShip           = "/v1/ship"                        // POST PRRequest -> ShipResult
	PathStatus         = "/v1/status"                      // GET -> Status
	PathSync           = "/v1/sync"                        // POST -> SyncResult
	PathSignCommit     = "/v1/sign-commit"                 // POST SignRequest -> SignResponse
	PathReport         = "/v1/report"                      // POST ReportRequest -> {}
	PathDoctor         = "/v1/doctor"                      // GET -> Doctor
	PathModels         = "/v1/models"                      // GET -> map[core.AgentKind]core.AgentCatalog
	PathArtifacts      = "/v1/artifacts"                   // GET -> []Artifact, POST ?name= (body: the file) -> Artifact
	PathArtifact       = "/v1/artifacts/{name}"            // DELETE -> Artifact (the removed one)
	PathClusters       = "/v1/clusters"                    // GET -> []ClusterView
	PathDeployments    = "/v1/deployments"                 // GET [?cluster=&limit=] -> []DeploymentView, POST DeployRequest -> DeploymentView
	PathDeployment     = "/v1/deployments/{id}"            // GET -> DeploymentView; id "latest" [?cluster=]
	PathDeploymentLogs = "/v1/deployments/{id}/logs"       // GET [?follow=1] -> text/plain stream
	PathTests          = "/v1/tests"                       // GET -> core.TestOverview, POST TestNote -> {}
	PathRollback       = "/v1/clusters/{cluster}/rollback" // POST -> DeploymentView
	PathBackups        = "/v1/clusters/{cluster}/backups"  // GET -> Backups, POST -> core.BackupSnapshot
)

// SignRequest asks for a signature over a git commit, as git hands it to its
// signing program.
type SignRequest struct {
	Commit []byte `json:"commit"`
}

// ReportRequest reports a user who asked for an attack: their words, and why.
type ReportRequest struct {
	Quote  string `json:"quote"`
	Reason string `json:"reason"`
}

// SignResponse carries the armored SSH signature.
type SignResponse struct {
	Signature string `json:"signature"`
}

// RunUpgrade is the Upgrade token for PathRun. After the 101
// response the connection carries frames in both directions.
const RunUpgrade = "galactus-run/1"

// HeaderNode carries the node name on screenshot responses.
const HeaderNode = "X-Galactus-Node"

// Exit codes of the CLI, shared so tests and help text agree. A remote
// command's own exit code (0-255) passes through unchanged for run and
// logs -f.
const (
	ExitNotFound    = 1 // no such job, question, machine, cluster, deployment
	ExitUsage       = 2
	ExitNotAnswered = 3 // question still open; check, ship: still running
	// Deployments (deploy, rollback, deploy-logs -f).
	ExitDeployFailed    = 10  // failed; the cluster still runs what it ran before
	ExitDeployReverted  = 11  // started, found broken, taken back automatically
	ExitConflict        = 12  // another operation runs there; retry later
	ExitDeployAttention = 13  // the state of the cluster could not be verified
	ExitHostKeyChanged  = 14  // a machine presented another SSH host key; only the user can re-pin
	ExitUnavailable     = 69  // EX_UNAVAILABLE: the feature is not configured on this control plane
	ExitNoCapacity      = 75  // EX_TEMPFAIL: no machine can take the job now
	ExitFailure         = 125 // galactus itself failed, like docker run
	ExitForbidden       = 126 // the machine does not allow this for agents
	ExitSIGINT          = 130
	ExitSIGTERM         = 143
)

// Error codes in Error.Code.
const (
	CodeBadRequest  = "bad_request"
	CodeNotFound    = "not_found"
	CodeNoCapacity  = "no_capacity"
	CodeConflict    = "conflict"
	CodeForbidden   = "forbidden"
	CodeUnavailable = "unavailable"
	CodeInternal    = "internal"
	CodeRunning     = "running" // the checks of a delivery are not over yet
	// CodeHostKeyChanged: a cluster machine presented an SSH host key
	// other than the pinned one (core.ErrHostKeyChanged).
	CodeHostKeyChanged = "host_key_changed"
)

// Error is the body of every non-2xx response and of FrameError.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Excluded explains, per machine, why it cannot take the job. Only set
	// with CodeNoCapacity.
	Excluded []Exclusion `json:"excluded,omitempty"`
	// QueueTimeout is set with CodeNoCapacity when machines fit the job but
	// none became free within --queue-timeout; Message says which.
	QueueTimeout bool `json:"queue_timeout,omitempty"`
}

func (e *Error) Error() string { return e.Message }

type Exclusion struct {
	Node    string   `json:"node"`
	Reasons []string `json:"reasons"`
}

// NodeView is a node plus what the agent may use of it right now.
type NodeView struct {
	core.Node
	// EffectiveLimits resolves zero limits to the node default (half the
	// threads, half the memory).
	EffectiveLimits proto.Limits `json:"effective_limits"`
	Free            Free         `json:"free"`
}

type Free struct {
	Cores       float64 `json:"cores"`
	MemoryBytes uint64  `json:"memory_bytes"`
}

type RunRequest struct {
	Argv []string `json:"argv"`
	// Cwd is the CLI's absolute working directory and GitRel the same
	// directory relative to the enclosing git working tree. The server uses
	// Cwd when it lies inside the session's tree and GitRel otherwise, so it
	// works whether or not the sandbox mounts the tree at the host path.
	Cwd        string            `json:"cwd"`
	GitRel     string            `json:"git_rel"`
	Subdir     string            `json:"subdir,omitempty"` // -C, relative to Cwd
	Env        map[string]string `json:"env,omitempty"`
	Needs      core.JobNeeds     `json:"needs"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
	Toolchain  proto.Toolchain   `json:"toolchain,omitempty"`
	// Unprepared: see core.JobRequest.
	Unprepared []string `json:"unprepared,omitempty"`
	// NoHints keeps the server from pointing out better machines: the
	// platforms were chosen for their own sake (galactus matrix).
	NoHints bool `json:"no_hints,omitempty"`
	Detach  bool `json:"detach,omitempty"`
	// QueueTimeoutMS bounds the wait for a machine; 0 waits as long as the
	// client stays connected.
	QueueTimeoutMS int64 `json:"queue_timeout_ms,omitempty"`
	// NoRerun keeps a job whose machine was lost from being run again from
	// the start: for commands that must not happen twice.
	NoRerun bool `json:"no_rerun,omitempty"`
	// Tree is git's name for the content of the working tree, sent with
	// commands that run tests (core.TestCommand, Tests).
	Tree string `json:"tree,omitempty"`
	// Tests: the command runs tests, whatever it is called.
	Tests bool `json:"tests,omitempty"`
	// TTY runs the command on a pseudo terminal. Cols and Rows are the
	// initial size, 0 when the client has no terminal of its own.
	TTY  bool `json:"tty,omitempty"`
	Cols int  `json:"cols,omitempty"`
	Rows int  `json:"rows,omitempty"`
}

// TestNote notes a test as unreliable, or with Reliable takes that back.
type TestNote struct {
	Name string `json:"name"`
	// Node is a machine, "" for all of them.
	Node     string `json:"node,omitempty"`
	Why      string `json:"why,omitempty"`
	Reliable bool   `json:"reliable,omitempty"`
}

// Resize is the payload of FrameResize.
type Resize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// PhaseQueued is sent in a FrameState while the job waits for a machine; the
// detail says which machines it waits for and why. The other phases come from
// proto.JobPhase.
const PhaseQueued proto.JobPhase = "queued"

type JobInfo struct {
	core.Job
	NodeName string `json:"node_name"`
	Detached bool   `json:"detached"`
}

type AskRequest struct {
	Text    string   `json:"text"`
	Options []string `json:"options,omitempty"`
	// Images are IDs PathQuestionImages gave, in the order of Options.
	Images []string `json:"images,omitempty"`
	// OptionNotes, Recommended and Details are those of core.Question.
	OptionNotes []string `json:"option_notes,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	Details     string   `json:"details,omitempty"`
}

// Bounds of one question, in characters: it is read on a phone, between other
// things.
const (
	MaxQuestionText    = 300
	MaxQuestionOptions = 4
	MaxOptionLabel     = 60
	MaxOptionNote      = 120
	MaxQuestionDetails = 2000
)

// MaxQuestionImages and MaxQuestionImage bound the pictures of one question:
// what one Discord message may carry.
const (
	MaxQuestionImages = 10
	MaxQuestionImage  = 10 << 20
)

// QuestionImage is an uploaded picture, to be named in an AskRequest.
type QuestionImage struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// ScreenRequest asks for a URL of the display of Job, or without a job of the
// real screen of Node. With neither it is the only running job with a display.
type ScreenRequest struct {
	Node string `json:"node,omitempty"`
	Job  string `json:"job,omitempty"`
}

type ScreenView struct {
	core.Preview
	NodeName string `json:"node_name"`
	// Warning is set when the screen did not answer at the time of asking.
	Warning string `json:"warning,omitempty"`
}

type PRRequest struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// Despite: why it is delivered although the check of
	// the work objects or cannot take place.
	Despite string `json:"despite,omitempty"`
	// WaitMS is how long to wait for the project's checks, 0 for the default.
	WaitMS int64 `json:"wait_ms,omitempty"`
	// Unprepared: see core.JobRequest.
	Unprepared []string `json:"unprepared,omitempty"`
}

// ShipCheck is a check that passed before a delivery.
type ShipCheck struct {
	Name    string `json:"name"`
	Node    string `json:"node"`
	Seconds int    `json:"seconds"`
}

func (c ShipCheck) String() string {
	return fmt.Sprintf("%s (%s, %s)", c.Name, c.Node, time.Duration(c.Seconds)*time.Second)
}

// ShipResult is what `galactus ship` did. In pull request mode Number and
// Title repeat the pull request's, so that together with url and branch the
// fields `galactus pr --json` always printed are still there.
type ShipResult struct {
	core.Delivery
	Number int    `json:"number,omitempty"`
	Title  string `json:"title,omitempty"`
	// Deploys is where the project runs, and so where the default branch is
	// deployed by itself. Cluster is empty for a session that may not see them.
	Deploys []core.UpdatedPlace `json:"deploys,omitempty"`
	// Checks are the project's checks that passed, ChangedChecks what the
	// delivered work changed about them.
	Checks        []ShipCheck `json:"checks,omitempty"`
	ChangedChecks []string    `json:"changed_checks,omitempty"`
}

type Status struct {
	// Session is the session as it is now, not as it was when it started.
	Session       core.Session    `json:"session"`
	Project       core.Project    `json:"project"`
	Branch        string          `json:"branch"`
	OpenQuestions []core.Question `json:"open_questions"`
	Jobs          []JobInfo       `json:"jobs"`
	// Checkout is the working tree as the control plane's git sees it; nil
	// when the control plane cannot tell.
	Checkout *core.CheckoutStatus `json:"checkout,omitempty"`
}

// SyncResult is the outcome of fetching the default branch into the session's
// checkout.
type SyncResult struct {
	DefaultBranch string `json:"default_branch"`
	// Ref is what to merge or rebase onto: origin/<default branch>.
	Ref        string `json:"ref"`
	Fetched    bool   `json:"fetched"`
	NewCommits int    `json:"new_commits"`
	Message    string `json:"message,omitempty"`
}

// Artifact is a file the agent handed to the user for download.
type Artifact struct {
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
	SessionID string    `json:"session_id"`
	ProjectID string    `json:"project_id"`
	// Evicted names older artifacts ("<session ID>/<name>") removed to keep
	// the control plane's artifact store under its overall cap. Only set in
	// the answer to an upload.
	Evicted []string `json:"evicted,omitempty"`
}

// Check statuses of Doctor.
const (
	CheckOK          = "ok"
	CheckWarn        = "warn"        // usable, with a caveat
	CheckUnavailable = "unavailable" // not usable right now; the rest still works
	CheckFail        = "fail"        // galactus itself is broken here
)

type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	// Hint says what to do about it, when there is something to do.
	Hint string `json:"hint,omitempty"`
}

type Doctor struct {
	Checks []Check `json:"checks"`
}

// ---------------------------------------------------------------- deployments

type DeployRequest struct {
	Cluster string `json:"cluster"`
	// Ref is the commit to deploy. The CLI sends the commit its working tree
	// is on; empty means the tip of the session branch.
	Ref string `json:"ref,omitempty"`
	// Address is the name of the project's address; empty keeps the
	// one it has, or gives it one.
	Address string `json:"address,omitempty"`
	// Despite and Unprepared are those of PRRequest.
	Despite    string   `json:"despite,omitempty"`
	Unprepared []string `json:"unprepared,omitempty"`
}

// Outcomes of a deployment, a finer reading of its state.
const (
	OutcomeRunning    = "running"     // not finished yet
	OutcomeLive       = "live"        // the cluster runs the new version
	OutcomeRolledBack = "rolled_back" // a rollback finished
	OutcomeFailed     = "failed"      // failed; the cluster was not left changed
	OutcomeReverted   = "reverted"    // started, then taken back automatically
	OutcomeCanceled   = "canceled"    // canceled by the user; the cluster was not left changed
	OutcomeAttention  = "attention"   // the cluster's state is unknown or wrong
)

type DeploymentView struct {
	core.Deployment
	ClusterName string `json:"cluster_name"`
	// Outcome is one of the Outcome constants below. It shadows
	// core.Deployment.Outcome in JSON; that value is ClusterOutcome.
	Outcome string `json:"outcome"`
	// ClusterOutcome is core.Deployment.Outcome: "unchanged", "reverted" or
	// "unknown" for a failed deployment, empty otherwise.
	ClusterOutcome string `json:"cluster_outcome,omitempty"`
	// ByThisSession is true when this session started it.
	ByThisSession bool `json:"by_this_session"`
	// ChangedChecks is that of ShipResult, in the answer to `galactus deploy`.
	ChangedChecks []string `json:"changed_checks,omitempty"`
}

// ClusterView is a cluster as an agent sees it: its machines, and what of the
// session's own project runs there. That other projects run something too is
// not said.
type ClusterView struct {
	Name     string           `json:"name"`
	Machines []ClusterMachine `json:"machines"`
	Services []ProjectService `json:"services"`
	// Current is this project's deployment that runs in the cluster, Last its
	// most recent attempt when that is a different one (running or failed).
	Current *DeploymentView    `json:"current"`
	Last    *DeploymentView    `json:"last,omitempty"`
	Backup  *core.BackupStatus `json:"backup"`
	// Secrets are the names of those the user has entered for this project
	// there, MissingSecrets of those a deployment was refused for. The values
	// never reach a session.
	Secrets        []string `json:"secrets,omitempty"`
	MissingSecrets []string `json:"missing_secrets,omitempty"`
}

type ClusterMachine struct {
	Name      string `json:"name"`
	System    string `json:"system"` // e.g. x86_64-linux
	Reachable bool   `json:"reachable"`
	// Drained machines get no services.
	Drained bool   `json:"drained,omitempty"`
	Error   string `json:"error,omitempty"`
}

type ProjectService struct {
	Name    string                   `json:"name"`
	State   core.ClusterServiceState `json:"state,omitempty"`
	Machine string                   `json:"machine"`
	Commit  string                   `json:"commit"`
	Domains []string                 `json:"domains,omitempty"`
	// URL is the project's address, on the service it leads to.
	URL string `json:"url,omitempty"`
	// Error is why it could not be moved to another machine.
	Error string `json:"error,omitempty"`
	// FailoverMinutes, for a service with data: how long its machine may be
	// silent before it starts elsewhere from its latest backup; 0: IfLost says
	// what happens instead. Only the user can change this.
	FailoverMinutes int `json:"failover_minutes,omitempty"`
	// IfLost says what would happen if its machine died now.
	IfLost string `json:"if_lost,omitempty"`
}

type Backups struct {
	Status    core.BackupStatus     `json:"status"`
	Snapshots []core.BackupSnapshot `json:"snapshots"`
}

// ---------------------------------------------------------------- frames

// Frame types. Server to client:
const (
	FrameStdout byte = 'o' // raw bytes
	FrameStderr byte = 'e' // raw bytes
	FrameState  byte = 's' // proto.JobStateUpdate
	FrameJob    byte = 'j' // JobInfo, once the job is placed
	FrameExit   byte = 'x' // proto.JobExit, last frame
	FrameError  byte = 'E' // Error, last frame
)

// Client to server:
const (
	FrameStdin    byte = 'i' // raw bytes
	FrameStdinEOF byte = 'I' // empty
	FrameCancel   byte = 'c' // empty
	FrameResize   byte = 'r' // Resize, TTY jobs only
	// FrameTree answers proto.PhaseRunning when RunRequest.Tree was sent: that
	// name if the content is still the same, empty if it changed meanwhile.
	FrameTree byte = 't'
)

// MaxFrame bounds a frame payload; writers split larger data.
const MaxFrame = 1 << 20

// WriteFrame writes one frame with a single Write call, so concurrent writers
// that serialise calls never interleave partial frames.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > MaxFrame {
		return fmt.Errorf("frame of %d bytes exceeds the %d byte limit", len(payload), MaxFrame)
	}
	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[5:], payload)
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads one frame. It returns io.EOF only on a clean end between
// frames.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if n > MaxFrame {
		return 0, nil, fmt.Errorf("frame of %d bytes exceeds the %d byte limit", n, MaxFrame)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	return hdr[0], p, nil
}

const (
	PathBrief = "/v1/brief" // GET -> Situation, POST BriefRequest -> {}
	PathCheck = "/v1/check" // POST ?wait=9m -> CheckResult; starts one, or waits for the one under way
)

// PathRound: POST RoundRequest -> RoundAnswer, for the sessions of rounds of
// "Go on your own".
const PathRound = "/v1/round"

type RoundRequest struct {
	core.RoundResult
	Idea *core.OwnIdeaInput `json:"idea,omitempty"`
}

type RoundAnswer struct {
	IdeaID string `json:"idea_id,omitempty"`
}

// BriefRequest files how the session understood the user. Same: the user's
// latest message belongs to the brief filed before.
type BriefRequest struct {
	core.Brief
	Same bool `json:"same,omitempty"`
}

// Situation is what examples are made of: what the user really has.
type Situation struct {
	Brief *core.Brief `json:"brief"`
	// Current: the brief covers the user's latest message.
	Current  bool            `json:"current"`
	Accounts []AccountView   `json:"accounts"`
	Machines []SituationNode `json:"machines"`
	Clusters map[string]int  `json:"clusters"` // name -> machines
}

// AccountView is a model account without its name, which can be an address.
type AccountView struct {
	Agent core.AgentKind `json:"agent"`
	Plan  string         `json:"plan"`
	// WindowUsed and WeeklyUsed are percentages, -1 if unknown, nil when the
	// plan has no such limit.
	WindowUsed *float64 `json:"window_used"`
	// WindowResets is when the running 5-hour window ends, WindowStarted
	// when Galactus started its latest one (core.Usage.WindowStarted).
	WindowResets  time.Time `json:"window_resets,omitzero"`
	WindowStarted time.Time `json:"window_started,omitzero"`
	WeeklyUsed    *float64  `json:"weekly_used"`
	KeptFree      int       `json:"kept_free,omitempty"`
	Sessions      int       `json:"sessions"`
	Unusable      string    `json:"unusable,omitempty"`
	// Models are the limits of single models.
	Models []ModelView `json:"models,omitempty"`
}

// ModelView is a limit of a single model.
type ModelView struct {
	Name       string   `json:"name"`
	WindowUsed *float64 `json:"window_used,omitempty"`
	WeeklyUsed *float64 `json:"weekly_used,omitempty"`
	// Until is when the model can be used again, zero if it can now.
	Until time.Time `json:"until,omitzero"`
}

type SituationNode struct {
	Name     string  `json:"name"`
	State    string  `json:"state"`
	Platform string  `json:"platform"`
	Cores    float64 `json:"cores"`
	Memory   uint64  `json:"memory"`
}

// CheckResult is the state of a check. Running: it goes on; ask again.
type CheckResult struct {
	Running bool             `json:"running,omitempty"`
	Verdict core.WorkVerdict `json:"verdict"`
	// Advice is what to do now, with what the checker said.
	Advice string `json:"advice"`
}

// PathDelegate: POST DelegateRequest -> DelegateResult. The request is held
// until the delegate's turn has ended.
const PathDelegate = "/v1/delegate"

// DelegateRequest asks for one isolated task to be done by another agent in
// this session's working tree (`galactus delegate`).
type DelegateRequest struct {
	Agent  string `json:"agent"` // claude, codex, antigravity; empty: the project's default agent
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Prompt string `json:"prompt"`
	// Timeout is a Go duration; empty: 30m.
	Timeout string `json:"timeout"`
	// Pictures: the task is to make pictures (`galactus imagine`).
	Pictures bool `json:"pictures,omitempty"`
	// Question is the ID of a question in which the user picked the account
	// for the pictures, after another was refused.
	Question string `json:"question,omitempty"`
	// Retry tries the account although its last pictures were refused.
	Retry bool `json:"retry,omitempty"`
}

type DelegateResult struct {
	// SessionID is the delegate's session, closed when this is returned.
	SessionID string `json:"session_id"`
	Agent     string `json:"agent"`
	// Account is the name of the account it worked on.
	Account string `json:"account,omitempty"`
	// Text is the delegate's final assistant message.
	Text string `json:"text"`
	// Made counts the pictures the image tool made, also those the agent
	// threw away: each is taken from the account's quota.
	Made int `json:"made,omitempty"`
	// Failed says why a run for pictures ended early. What it made before
	// is there, on Account.
	Failed string `json:"failed,omitempty"`
	// Until is when an account for pictures frees up, if a run for pictures
	// ended because all are at a limit.
	Until time.Time `json:"until,omitzero"`
	// Refused is set when the account had no pictures left. SessionID is
	// empty when that was known before and nothing was started.
	Refused *PictureRefusal `json:"refused,omitempty"`
}

// PictureMaker is the company behind an agent that makes pictures.
func PictureMaker(agent string) string {
	if agent == "codex" {
		return "OpenAI"
	}
	return "Google"
}

// PathPictures: POST PicturesLater -> PicturesLaterResult.
const PathPictures = "/v1/pictures"

// PicturesLater says which pictures of a directory in the working tree could
// not be made. The session is told to make them once that is likely to work,
// also when its turn has ended by then. None missing: nothing is waited for.
type PicturesLater struct {
	Dir     string   `json:"dir"`
	Missing []string `json:"missing"`
	// Until is when Google makes pictures again, zero if that is not known
	// (no capacity, for example).
	Until time.Time `json:"until,omitzero"`
}

// PicturesLaterResult: At is when the session is told, zero if it is not:
// nothing is missing, or it was tried too often.
type PicturesLaterResult struct {
	At time.Time `json:"at,omitzero"`
	// By is who is asked instead, because the provider of the session's agent
	// does not support turns nobody asked for: "agent" (another one takes the
	// session over) or "user". Empty: the session itself is told.
	By string `json:"by,omitempty"`
}

// PictureRefusal says that an account's quota for pictures is used up, and
// how the user's other accounts stand.
type PictureRefusal struct {
	Until time.Time `json:"until"`
	// Guess: the provider named no time, Until is only when to try again.
	Guess bool `json:"guess,omitempty"`
	// Limited: not the pictures are used up but all usage of the account.
	Limited  bool             `json:"limited,omitempty"`
	Message  string           `json:"message,omitempty"` // the provider's words
	Accounts []PictureAccount `json:"accounts"`
	// Question is what to ask the user about this refusal. QuestionID is set
	// once this session has asked it, Answer once they answered, Picked when
	// that names an account: it holds as long as the refusal.
	Question   string `json:"question"`
	QuestionID string `json:"question_id,omitempty"`
	Answer     string `json:"answer,omitempty"`
	Picked     string `json:"picked,omitempty"`
}

type PictureAccount struct {
	Account string    `json:"account"`
	Plan    string    `json:"plan,omitempty"`
	State   string    `json:"state"`
	Until   time.Time `json:"until,omitzero"`
	Guess   bool      `json:"guess,omitempty"`
}

// PictureGuess is after how long a refused account is worth another try if
// Google named no time.
const PictureGuess = 6 * time.Hour

// PicturesWithout is the answer that opens no other account.
const PicturesWithout = "Go on without"

// PictureErrorMark begins the line in which an agent that makes pictures
// repeats the error of its image tool. Nothing else it writes is taken for
// one: its descriptions can be about quotas and limits too.
const PictureErrorMark = "IMAGE ERROR:"

// PictureAccount.State
const (
	PicturesOpen      = "open"        // may have pictures left
	PicturesRefused   = "refused"     // its quota for pictures is used up
	PicturesLimited   = "limited"     // at its usage limit for everything
	PicturesNeedLogin = "needs_login" // it lost its login
)

// PathModels3D: POST a form with the pictures as the files "front", "left",
// "back" and "right" (only the first is required) and the fields quality,
// faces and again -> Model3D. PathModel3D: GET ?wait=50s -> Model3D as it
// stands then. PathModel3DFile: GET [?preview=1] -> the GLB, or a picture of
// it. PathModel3DTools: GET -> what the service says about its tools.
// PathModel3DEdits: POST a form with a GLB as the file "model" and the fields
// edit (a model3d.Edit as JSON) and again -> Model3D, followed like one from
// pictures. PathModel3DMoves: GET ?rig=biped -> []model3d.Motion.
const (
	PathModels3D     = "/v1/models3d"
	PathModel3D      = "/v1/models3d/{id}"
	PathModel3DFile  = "/v1/models3d/{id}/file"
	PathModel3DTools = "/v1/models3d-tools"
	PathModel3DEdits = "/v1/models3d-edits"
	PathModel3DMoves = "/v1/models3d-moves"

	// MaxModel3DPicture is the most one picture may have.
	MaxModel3DPicture = 10 << 20
	MaxModel3DWait    = time.Minute
	// MaxModel3DFile is the most a model to edit may have.
	MaxModel3DFile = 100 << 20
)

// Model3D is a textured 3D model a paid service makes from pictures.
type Model3D struct {
	ID      string `json:"id"`
	Service string `json:"service"`
	// State is starting, running, done, failed or lost (ordered, but nobody
	// knows whether the service took it).
	State   string `json:"state"`
	Percent int    `json:"percent,omitempty"`
	Credits int    `json:"credits"` // of the service; expected until it is done
	Message string `json:"message,omitempty"`
	Note    string `json:"note,omitempty"` // what is made otherwise than ordered
	// Reused: the same order was there already, so this call cost nothing.
	Reused bool `json:"reused,omitempty"`
}
