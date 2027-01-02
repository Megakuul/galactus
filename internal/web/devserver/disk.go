package main

import (
	"cmp"
	"encoding/json"
	"hash/fnv"
	"net/http"
	"slices"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const demoDiskFree, demoDiskTotal = 17 << 30, 37 << 30

// diskStatus is a disk with room; raising the limits shows what the console
// does without. Locked.
func (s *server) diskStatus() core.DiskStatus {
	st := core.DiskStatus{Settings: s.disk, Level: core.DiskOK, FreeBytes: demoDiskFree, TotalBytes: demoDiskTotal, CheckedAt: time.Now().UTC(),
		Further: []core.DiskSpace{{Name: "/dev/sdb Volume", FreeBytes: 31 << 30, TotalBytes: 40 << 30}}}
	level := func(free uint64) core.DiskLevel {
		switch {
		case free < uint64(s.disk.StopGB)<<30:
			return core.DiskFull
		case free < uint64(s.disk.WarnGB)<<30:
			return core.DiskLow
		}
		return core.DiskOK
	}
	st.Level, st.Further[0].Level = level(st.FreeBytes), level(st.Further[0].FreeBytes)
	if st.Level != core.DiskOK {
		st.Doing = "Galactus moves files to another disk as soon as their sessions are between two turns."
	}
	return st
}

// trouble is what is wrong in the demo: the disk when its limits are raised,
// and servers whose update failed. Locked.
func (s *server) trouble() []core.Trouble {
	out := []core.Trouble{}
	for _, c := range s.clusterList() {
		for _, m := range c.Machines {
			if m.Update == core.SystemUpdateSetupFailed {
				out = append(out, core.Trouble{ID: "update/" + m.ID, Kind: core.TroubleUpdate, Title: "Update of " + m.Name + " failed", Since: time.Now().Add(-5 * time.Hour).UTC().Truncate(time.Hour),
					Text: "The server " + m.Name + " (cluster " + c.Name + ") runs the version from before: " + m.UpdateDetail + ".", URL: "/deploy?cluster=" + c.ID})
			}
		}
	}
	if st := s.diskStatus(); st.Level != core.DiskOK {
		t := core.Trouble{ID: "disk/main", Kind: core.TroubleDisk, Title: "The server's disk is filling up", Text: "17.0 GB free. " + st.Doing, URL: "/nodes/@server#disks", Since: st.CheckedAt}
		if st.Level == core.DiskFull {
			t.Severe, t.Title, t.Text = true, "The server's disk is nearly full", "17.0 GB free. Nothing new starts until there is room again. "+st.Doing
		}
		out = append(out, t)
	}
	return out
}

func (s *server) diskRoutes(api func(string, func(*http.Request) (any, error))) {
	api("GET /disk", func(*http.Request) (any, error) { return s.diskStatus(), nil })
	api("PUT /disk", func(r *http.Request) (any, error) {
		in := s.disk
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		if err := in.Validate(); err != nil {
			return nil, err
		}
		s.disk = in
		s.publish(core.TopicDisk, s.diskStatus())
		s.publish(core.TopicTrouble, s.trouble())
		return s.diskStatus(), nil
	})
	api("GET /trouble", func(*http.Request) (any, error) { return s.trouble(), nil })
	api("GET /disk/usage", func(*http.Request) (any, error) {
		return core.DiskUsage{MeasuredAt: time.Now().Add(-4 * time.Minute).UTC(), Disks: s.diskShares(), Work: s.diskWorks(),
			Limits: []core.CleanLimit{
				{Name: "Files of closed sessions, and caches their project shares", Limit: "7 days after the session is closed. Conversations and work that is nowhere else stay"},
				{Name: "Output of jobs", Limit: "after 30 days, and the oldest above 256 MB"},
				{Name: "The system's log", Limit: "after 1 month, and the oldest above 500 MB"},
				{Name: "Logs of Nix builds", Limit: "after 30 days"},
				{Name: "Earlier versions of this server", Limit: "the newest 5 stay, to go back to"},
			},
			Store: &core.StoreCleanup{At: time.Now().Add(-3 * time.Hour).UTC(), FreedBytes: 4400 << 20, Stage: 1, BelowBytes: 12 << 30},
			Kinds: []core.DiskKindUsage{
				{Kind: core.DiskSessions, Bytes: 310 << 20},
				{Kind: core.DiskCaches, Bytes: s.diskCaches},
				{Kind: core.DiskProjects, Bytes: 2300 << 20},
				{Kind: core.DiskDatabase, Bytes: 420 << 20},
				{Kind: core.DiskLogs, Bytes: 180 << 20},
				{Kind: core.DiskSystem, Bytes: 9 << 30},
			}}, nil
	})
	api("GET /disk/work", func(*http.Request) (any, error) { return s.diskWorks(), nil })
	api("POST /disk/move", func(r *http.Request) (any, error) {
		var in core.DiskMove
		if err := decode(r, &in); err != nil {
			return nil, err
		}
		w := core.DiskWork{Kind: core.DiskWorkMove, ProjectID: in.ProjectID, SessionID: in.SessionID, From: "Main disk", To: "/dev/sdb Volume"}
		if in.To == core.DiskMain {
			w.From, w.To = w.To, w.From
		}
		for id, x := range s.sess {
			if id != in.SessionID && (in.SessionID != "" || x.ProjectID != in.ProjectID) {
				continue
			}
			w.Title = x.Title
			w.Bytes += demoBytes(id)
			s.diskMoved[id] = in.To != core.DiskMain
		}
		if in.SessionID == "" {
			if p := s.projects[in.ProjectID]; p != nil {
				w.Title = p.Name
			}
		}
		return s.diskBegin(w), nil
	})
	api("POST /disk/free", func(r *http.Request) (any, error) {
		return s.diskBegin(core.DiskWork{Kind: core.DiskWorkFree, Title: "Main disk", From: "Main disk", Bytes: 3 << 30}), nil
	})
	api("GET /disk/sessions/{id}", func(r *http.Request) (any, error) {
		x := s.sess[r.PathValue("id")]
		if x == nil {
			return nil, core.ErrNotFound
		}
		f := core.DiskFiles{SessionID: x.ID, State: x.State, Bytes: demoBytes(x.ID)}
		if x.State == core.SessionRunning {
			f.Lost = "2 commits that were not pushed and 3 changed files"
		}
		return f, nil
	})
	api("POST /disk/sessions/{id}/remove", func(r *http.Request) (any, error) {
		x := s.sess[r.PathValue("id")]
		if x == nil {
			return nil, core.ErrNotFound
		}
		s.diskGone[x.ID] = true
		return s.diskBegin(core.DiskWork{Kind: core.DiskWorkRemove, SessionID: x.ID, ProjectID: x.ProjectID, Title: x.Title, Bytes: demoBytes(x.ID)}), nil
	})
	api("GET /disk/sessions/{id}/room", func(r *http.Request) (any, error) {
		x := s.sess[r.PathValue("id")]
		if x == nil {
			return nil, core.ErrNotFound
		}
		n := int64(demoBytes(x.ID))
		out := core.SessionRoom{SessionID: x.ID, State: x.State, CleanBytes: n / 3, AssetBytes: n / 6, PackBytes: n, ArchiveBytes: n / 3}
		if s.roomGone[x.ID+"/clean"] {
			out.CleanBytes = 0
		}
		if s.roomGone[x.ID+"/assets"] {
			out.AssetBytes = 0
		}
		if x.Packed {
			out.Pack, out.CleanBytes, out.AssetBytes = core.PackPacked, 0, 0
		}
		return out, nil
	})
	api("POST /disk/sessions/{id}/room", func(r *http.Request) (any, error) {
		x := s.sess[r.PathValue("id")]
		if x == nil {
			return nil, core.ErrNotFound
		}
		var in struct {
			Action core.StorageAction `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, core.ErrInvalid
		}
		switch in.Action {
		case core.StoragePack:
			x.State, x.Packed = core.SessionPaused, true
			return core.CacheCleanup{}, nil
		case core.StorageUnpack:
			x.State, x.Packed = core.SessionIdle, false
			return core.CacheCleanup{}, nil
		}
		if s.roomGone == nil {
			s.roomGone = map[string]bool{}
		}
		s.roomGone[x.ID+"/"+string(in.Action)] = true
		return core.CacheCleanup{FreedBytes: int64(demoBytes(x.ID)) / 3}, nil
	})
	api("POST /disk/clean", func(*http.Request) (any, error) {
		freed := s.diskCaches - s.diskCaches/4
		s.diskCaches -= freed
		return core.CacheCleanup{FreedBytes: int64(freed), AtWork: 2}, nil
	})
}

// demoBytes is how much a session takes, the same at every look.
func demoBytes(id string) uint64 {
	h := fnv.New32a()
	h.Write([]byte(id))
	return uint64(40+h.Sum32()%1900) << 20
}

// demoWork is how long something about the disks takes.
const demoWork = 8 * time.Second

func (s *server) diskBegin(w core.DiskWork) []core.DiskWork {
	w.ID, w.State, w.StartedAt = core.NewID(), core.DiskWorkRunning, time.Now().UTC()
	s.diskWork = append([]core.DiskWork{w}, s.diskWork...)
	return s.diskWorks()
}

// diskWorks is what is being done, as far as it is by now: locked.
func (s *server) diskWorks() []core.DiskWork {
	out := []core.DiskWork{}
	for i := range s.diskWork {
		w := &s.diskWork[i]
		if since := time.Since(w.StartedAt); since < demoWork {
			w.DoneBytes = uint64(float64(w.Bytes) * float64(since) / float64(demoWork))
		} else if w.EndedAt.IsZero() {
			w.State, w.DoneBytes, w.FreedBytes, w.EndedAt = core.DiskWorkDone, w.Bytes, w.Bytes, w.StartedAt.Add(demoWork)
		}
		out = append(out, *w)
	}
	if s.diskStatus().Level != core.DiskOK {
		for _, x := range sorted(s.sess, func(a, b *core.Session) bool { return a.ID < b.ID }) {
			if x.State == core.SessionRunning && !s.diskMoved[x.ID] {
				return append([]core.DiskWork{{ID: "auto", Kind: core.DiskWorkMove, State: core.DiskWorkWaiting, Auto: true, ProjectID: x.ProjectID, SessionID: x.ID, Title: x.Title, From: "Main disk", To: "/dev/sdb Volume",
					Bytes: demoBytes(x.ID), DoneBytes: demoBytes(x.ID), Detail: "Copied. It changes over as soon as the session is between two turns.", StartedAt: time.Now().Add(-time.Minute).UTC()}}, out...)
			}
		}
	}
	return out
}

// diskShares is what both disks hold: locked.
func (s *server) diskShares() []core.DiskShare {
	st := s.diskStatus()
	out := []core.DiskShare{
		{ID: core.DiskMain, DiskSpace: core.DiskSpace{Name: "Main disk", Level: st.Level, FreeBytes: st.FreeBytes, TotalBytes: st.TotalBytes}, CacheBytes: s.diskCaches, FinishedBytes: 700 << 20,
			Others: []core.DiskKindUsage{{Kind: core.DiskSystem, Bytes: 9 << 30}, {Kind: core.DiskLogs, Bytes: 180 << 20}}},
		{ID: "volume", DiskSpace: st.Further[0], Others: []core.DiskKindUsage{{Kind: core.DiskSystem, Bytes: 90 << 20}}},
	}
	for i := range out {
		out[i].Projects = []core.DiskProject{}
		for _, p := range s.projects {
			d := core.DiskProject{ProjectID: p.ID, Name: p.Name, Sessions: []core.DiskSession{}}
			if i == 0 {
				d.RepoBytes, d.CacheBytes = demoBytes(p.ID)/3, demoBytes(p.ID+"c")
				d.Bytes = d.RepoBytes + d.CacheBytes
			}
			for _, x := range s.sess {
				if n := demoBytes(x.ID); x.ProjectID == p.ID && s.diskMoved[x.ID] == (i == 1) && !s.diskGone[x.ID] {
					d.Sessions = append(d.Sessions, core.DiskSession{SessionID: x.ID, Title: x.Title, State: x.State, Bytes: n, CacheBytes: n / 3, TreeBytes: n / 2, SavedBytes: n / 50})
					d.Bytes += n
				}
			}
			slices.SortFunc(d.Sessions, func(a, b core.DiskSession) int { return cmp.Compare(b.Bytes, a.Bytes) })
			if d.Bytes > 0 {
				out[i].Projects = append(out[i].Projects, d)
			}
		}
		slices.SortFunc(out[i].Projects, func(a, b core.DiskProject) int { return cmp.Compare(b.Bytes, a.Bytes) })
	}
	return out
}
