// Package trouble watches what goes wrong in the background, so that the user
// hears of it once and of nothing that is over by itself (D164).
package trouble

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/disk"
)

const (
	kvNamespace = "trouble"
	kvOpen      = "open" // []core.Trouble
	kvTold      = "told" // map[core.Trouble.ID]telling

	interval = time.Minute
	// A service that ends and is started again looks well in between, so it
	// counts as failing until it was well for this long.
	wellAgain = 5 * time.Minute
	// failing is how long a service must fail, seen at least failingSeen
	// times: a restart for a deployment is no trouble.
	failing     = 3 * time.Minute
	failingSeen = 3
	// backupsEvery is how often the backups are asked for while none is in
	// trouble: each time the servers are asked too, over SSH.
	backupsEvery = 10 * time.Minute
	// lowFor is how long the disk may be short before it is told: caches are
	// deleted first.
	lowFor = 5 * time.Minute
	// tellAgain is how long the same trouble is not told again when it comes and
	// goes, unless it became worse.
	tellAgain = 24 * time.Hour
	// After a start not everything has been looked at yet, which says nothing
	// about what was wrong before.
	settling = 5 * time.Minute
)

type store interface {
	KVGet(ctx context.Context, ns, key string) ([]byte, error)
	KVPut(ctx context.Context, ns, key string, v []byte) error
}

type publisher interface {
	Publish(topic string, payload any)
}

// Sources are asked every minute. Those that are nil, or fail, are left out.
type Sources struct {
	Clusters func(context.Context) ([]core.ClusterView, error)
	Backups  func(context.Context) ([]core.BackupSetting, error)
	Disk     func(context.Context) (core.DiskStatus, error)
	// Update is the server's own update of Galactus, nil where it has none.
	Update  func() *core.ServerUpdate
	Project func(ctx context.Context, id string) (core.Project, error)
}

type Watch struct {
	src   Sources
	store store
	bus   publisher
	log   *slog.Logger
	now   func() time.Time

	began time.Time
	// backups are as last asked for, at backupsAt; only look uses them.
	backups   []core.BackupSetting
	backupsAt time.Time
	seen      map[string]*episode // by core.Trouble.ID; only look uses it
	told      map[string]telling  // of the last day, likewise

	mu   sync.Mutex
	open []core.Trouble
}

// episode is a trouble since it was first seen, told or not.
type episode struct {
	t     core.Trouble
	first time.Time
	bad   time.Time // when it was last seen, or could not be ruled out
	n     int
	told  bool
}

// telling is when the user last heard of a trouble.
type telling struct {
	At     time.Time `json:"at"`
	Severe bool      `json:"severe,omitempty"`
	About  string    `json:"about,omitempty"` // finding.about
}

// finding is a trouble as one look sees it.
type finding struct {
	core.Trouble
	after time.Duration // how long it must last
	seen  int           // and how often it must be seen
	about string        // what it is about, if the same ID can be about something new
}

func New(src Sources, st store, bus publisher, log *slog.Logger) *Watch {
	if log == nil {
		log = slog.Default()
	}
	return &Watch{src: src, store: st, bus: bus, log: log, now: time.Now}
}

// Open is what is wrong now, the oldest first.
func (w *Watch) Open() []core.Trouble {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]core.Trouble{}, w.open...)
}

// Run looks until ctx ends.
func (w *Watch) Run(ctx context.Context) {
	if !w.load(ctx) {
		return
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		w.look(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// load brings back what was wrong before a restart.
func (w *Watch) load(ctx context.Context) bool {
	w.began, w.seen = w.now(), map[string]*episode{}
	w.told = map[string]telling{}
	if b, err := w.store.KVGet(ctx, kvNamespace, kvTold); err == nil {
		if err := json.Unmarshal(b, &w.told); err != nil {
			w.log.Warn("trouble: what was told cannot be read", "err", err)
		}
	}
	var open []core.Trouble
	if b, err := w.store.KVGet(ctx, kvNamespace, kvOpen); err == nil {
		if err := json.Unmarshal(b, &open); err != nil {
			w.log.Warn("trouble: what was open cannot be read", "err", err)
		}
	}
	for _, t := range open {
		w.seen[t.ID] = &episode{t: t, first: t.Since, bad: w.began, told: true}
	}
	w.mu.Lock()
	w.open = open
	w.mu.Unlock()
	return ctx.Err() == nil
}

func (w *Watch) look(ctx context.Context) {
	found, unknown := w.find(ctx)
	if ctx.Err() != nil {
		return
	}
	now := w.now()
	still := map[string]bool{}
	for _, f := range found {
		e := w.seen[f.ID]
		if e == nil {
			e = &episode{first: now}
			w.seen[f.ID] = e
		}
		e.bad, still[f.ID] = now, true
		e.n++
		f.Since = e.first
		was := *e
		e.t = f.Trouble
		e.told = e.told || e.n >= max(1, f.seen) && now.Sub(e.first) >= f.after
		if e.told && (!was.told || was.t.Quiet || f.Severe && !was.t.Severe) {
			last, before := w.told[f.ID]
			e.t.Quiet = before && last.About == f.about && now.Sub(last.At) < tellAgain && (!f.Severe || last.Severe)
			if !e.t.Quiet {
				w.told[f.ID] = telling{At: now, Severe: f.Severe, About: f.about}
				w.saveTold(ctx, now)
			}
		}
	}
	for id, e := range w.seen {
		if still[id] {
			continue
		}
		if unknown(id) || now.Sub(w.began) < settling && e.told {
			e.bad = now // it may still be
			continue
		}
		wait := time.Duration(0)
		if e.t.Kind == core.TroubleService || e.t.Kind == core.TroubleDisk {
			wait = wellAgain
		}
		if now.Sub(e.bad) >= wait {
			delete(w.seen, id)
		}
	}
	open := []core.Trouble{}
	for _, e := range w.seen {
		if e.told {
			open = append(open, e.t)
		}
	}
	slices.SortFunc(open, func(a, b core.Trouble) int { return cmp.Or(a.Since.Compare(b.Since), cmp.Compare(a.ID, b.ID)) })

	w.mu.Lock()
	changed := !reflect.DeepEqual(open, append([]core.Trouble{}, w.open...))
	w.open = open
	w.mu.Unlock()
	if changed {
		b, _ := json.Marshal(open)
		if err := w.store.KVPut(ctx, kvNamespace, kvOpen, b); err != nil {
			w.log.Warn("trouble: storing what is open", "err", err)
		}
	}
	// Listeners may miss a message, and one of them may not have been able to
	// tell it.
	if changed || len(open) > 0 {
		w.bus.Publish(core.TopicTrouble, slices.Clone(open))
	}
}

func (w *Watch) saveTold(ctx context.Context, now time.Time) {
	maps.DeleteFunc(w.told, func(_ string, t telling) bool { return now.Sub(t.At) >= tellAgain })
	b, _ := json.Marshal(w.told)
	if err := w.store.KVPut(ctx, kvNamespace, kvTold, b); err != nil {
		w.log.Warn("trouble: storing what was told", "err", err)
	}
}

// find returns what is wrong, and which of the troubles that it does not
// return cannot be judged now.
func (w *Watch) find(ctx context.Context) ([]finding, func(id string) bool) {
	var out []finding
	blind := map[string]bool{} // IDs, and kinds of which nothing is known
	failed := func(kind core.TroubleKind, what string, err error) {
		blind[string(kind)] = true
		if ctx.Err() == nil {
			w.log.Warn("trouble: "+what, "err", err)
		}
	}
	silent := map[string]bool{} // services by backupID, on machines that do not answer
	if w.src.Clusters != nil {
		all, err := w.src.Clusters(ctx)
		if err != nil {
			failed(core.TroubleService, "looking at the clusters", err)
			failed(core.TroubleUpdate, "looking at the clusters", err)
		}
		for _, c := range all {
			page := "/deploy?cluster=" + url.QueryEscape(c.ID)
			down := map[string]bool{}
			for _, m := range c.Machines {
				id := "update/" + m.ID
				down[m.ID] = !m.Reachable
				switch {
				case !m.Reachable || m.Update == "" || m.Update == core.SystemUpdateSetup:
					blind[id] = true
				case m.Update == core.SystemUpdateFailed || m.Update == core.SystemUpdateSetupFailed:
					text := "The server " + m.Name + " (cluster " + c.Name + ") runs the version from before."
					if m.UpdateDetail != "" {
						text += " " + sentence(m.UpdateDetail)
					}
					out = append(out, finding{Trouble: core.Trouble{ID: id, Kind: core.TroubleUpdate, Title: "Update of " + m.Name + " failed", Text: text, URL: page}})
				}
			}
			for _, v := range c.Services {
				id := "service/" + v.ID
				busy := v.Moving || v.Restore != nil && v.Restore.EndedAt.IsZero()
				if down[v.MachineID] {
					silent[backupID(v.ProjectID, c.Name, v.Name)] = true
				}
				switch {
				case down[v.MachineID] || busy || v.State == "" || v.State == core.ServiceDown:
					blind[id] = true
				case v.State == core.ServiceFailing:
					text := "It ends or does not start, and is started again and again (cluster " + c.Name + "). Its log says why."
					title := " keeps failing"
					if v.Halted != "" {
						title, text = " is stopped", "Its server stopped it (cluster "+c.Name+"): "+sentence(v.Halted)
					}
					out = append(out, finding{after: failing, seen: failingSeen, about: v.DeploymentID, Trouble: core.Trouble{ID: id, Kind: core.TroubleService,
						Title: w.name(ctx, v.ProjectID) + ": " + v.Name + title, URL: page,
						Text: text}})
				}
			}
		}
	}
	if w.src.Backups != nil {
		if err := w.askBackups(ctx); err != nil {
			failed(core.TroubleBackup, "looking at the backups", err)
		}
		for _, b := range w.backups {
			if !b.Enabled || !b.RecoveryConfirmed {
				continue
			}
			tell := func(id, title, lastError string, last time.Time, overdue bool) {
				if lastError == "" && !overdue {
					return
				}
				text := "The last one that worked is older than the schedule allows."
				if lastError != "" {
					text = sentence(lastError)
				}
				if last.IsZero() {
					text += " There is no backup yet."
				} else {
					text += " The newest backup is from " + last.UTC().Format("2 Jan 15:04 UTC") + "."
				}
				if lastError != "" {
					title += " failed"
				} else {
					title += " is overdue"
				}
				out = append(out, finding{Trouble: core.Trouble{ID: id, Kind: core.TroubleBackup, Title: title, Text: text, URL: "/settings#backups"}})
			}
			if b.Kind == core.BackupOfState {
				tell("backup/state", "Backup of Galactus", cmp.Or(b.Problem, b.LastError), b.LastSuccess, b.Overdue)
				continue
			}
			if b.Problem != "" {
				tell("backup/projects", "Backup of project data", b.Problem, b.LastSuccess, false)
				continue
			}
			for _, i := range b.Items {
				id := backupID(i.ProjectID, i.Cluster, i.Name)
				if silent[id] {
					blind[id] = true // that its server is gone is told already
					continue
				}
				tell(id, w.name(ctx, i.ProjectID)+": backup of "+i.Name, i.LastError, i.LastSuccess, i.Overdue)
			}
		}
	}
	if w.src.Update != nil {
		if u := w.src.Update(); u != nil && u.Failed != nil {
			f := u.Failed
			commit := f.Commit[:min(10, len(f.Commit))]
			text := "Galactus runs the version from before; " + commit + " is not tried again."
			if f.Stuck {
				text = "The version before " + commit + " did not come up again either."
			}
			out = append(out, finding{Trouble: core.Trouble{ID: "update/galactus", Kind: core.TroubleUpdate, Severe: f.Stuck, Title: "Update of Galactus failed", Text: text, URL: "/nodes/@server"}})
		}
	}
	if w.src.Disk != nil {
		st, err := w.src.Disk(ctx)
		if err != nil || st.Level == core.DiskUnknown {
			blind[string(core.TroubleDisk)] = true
		} else {
			disks := append([]core.DiskSpace{{Level: st.Level, FreeBytes: st.FreeBytes, Doing: st.Doing}}, st.Further...)
			for i, d := range disks {
				id, name := "disk/"+d.Name, "The server's disk "+d.Name
				if i == 0 {
					id, name = "disk/main", "The server's disk"
				}
				f := finding{after: lowFor, Trouble: core.Trouble{ID: id, Kind: core.TroubleDisk, URL: "/nodes/@server#disks", Title: name + " is filling up"}}
				left := disk.GB(d.FreeBytes) + " free. "
				switch d.Level {
				case core.DiskUnknown:
					blind[id] = true
					continue
				case core.DiskLow:
					f.Text = left + "Caches were deleted, which was not enough."
				case core.DiskFull:
					f.after, f.Severe, f.Title = 0, true, name+" is nearly full"
					f.Text = left + "It gets nothing new until there is room again."
					if i == 0 {
						f.Text = left + "Nothing new starts until there is room again."
					}
				default:
					continue
				}
				if d.Doing != "" {
					f.Text += " " + d.Doing
				}
				out = append(out, f)
			}
		}
	}
	return out, func(id string) bool {
		kind, _, _ := strings.Cut(id, "/")
		return blind[id] || blind[kind]
	}
}

// askBackups keeps w.backups fresh; it is empty when that fails.
func (w *Watch) askBackups(ctx context.Context) error {
	trouble := false
	for id := range w.seen {
		trouble = trouble || strings.HasPrefix(id, "backup/")
	}
	if !trouble && !w.backupsAt.IsZero() && w.now().Sub(w.backupsAt) < backupsEvery {
		return nil
	}
	var err error
	if w.backups, err = w.src.Backups(ctx); err != nil {
		w.backups, w.backupsAt = nil, time.Time{}
		return err
	}
	w.backupsAt = w.now()
	return nil
}

func backupID(projectID, cluster, service string) string {
	return "backup/" + projectID + "/" + cluster + "/" + service
}

func (w *Watch) name(ctx context.Context, projectID string) string {
	if w.src.Project != nil {
		if p, err := w.src.Project(ctx, projectID); err == nil && p.Name != "" {
			return p.Name
		}
	}
	return "A project"
}

// sentence is the first line of an error as one.
func sentence(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if s == "" {
		return ""
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.ContainsAny(s[len(s)-1:], ".!?") {
		s += "."
	}
	return s
}
