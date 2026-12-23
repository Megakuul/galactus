package main

import (
	"net/http"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

const demoDiskFree, demoDiskTotal = 17 << 30, 37 << 30

// diskStatus is a disk with room; raising the limits shows what the console
// does without. Locked.
func (s *server) diskStatus() core.DiskStatus {
	st := core.DiskStatus{Settings: s.disk, Level: core.DiskOK, FreeBytes: demoDiskFree, TotalBytes: demoDiskTotal, CheckedAt: time.Now().UTC()}
	switch {
	case st.FreeBytes < uint64(s.disk.StopGB)<<30:
		st.Level = core.DiskFull
	case st.FreeBytes < uint64(s.disk.WarnGB)<<30:
		st.Level = core.DiskLow
	}
	return st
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
		return s.diskStatus(), nil
	})
	api("GET /disk/usage", func(*http.Request) (any, error) {
		return core.DiskUsage{MeasuredAt: time.Now().Add(-4 * time.Minute).UTC(), Kinds: []core.DiskKindUsage{
			{Kind: core.DiskSessions, Bytes: 310 << 20},
			{Kind: core.DiskCaches, Bytes: s.diskCaches},
			{Kind: core.DiskProjects, Bytes: 2300 << 20},
			{Kind: core.DiskLogs, Bytes: 180 << 20},
			{Kind: core.DiskSystem, Bytes: 9 << 30},
		}}, nil
	})
	api("POST /disk/clean", func(*http.Request) (any, error) {
		freed := s.diskCaches - s.diskCaches/4
		s.diskCaches -= freed
		return core.CacheCleanup{FreedBytes: int64(freed), AtWork: 2}, nil
	})
}
