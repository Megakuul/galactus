package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// The routes in this file turn a machine reachable over SSH into a fleet
// machine (docs/machines.md) or one of the production cluster. The installation erases a disk and leaves this
// server with a root login there, so it needs a fresh passkey confirmation.

func (s *Server) machines(w http.ResponseWriter) core.Machines {
	if s.deps.Machines == nil {
		missing(w, "installing machines")
		return nil
	}
	return s.deps.Machines
}

func (s *Server) listMachines(w http.ResponseWriter, r *http.Request) {
	m := s.machines(w)
	if m == nil {
		return
	}
	v, err := m.MachineInstalls(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	out := struct {
		// Unavailable says why this server cannot install machines.
		Unavailable string `json:"unavailable,omitempty"`
		// ClusterUnavailable: the same for machines of the cluster.
		ClusterUnavailable string `json:"cluster_unavailable,omitempty"`
		// RestartWaits is the installation a restart of Galactus waits for.
		RestartWaits string                `json:"restart_waits,omitempty"`
		Installs     []core.MachineInstall `json:"installs"`
	}{RestartWaits: m.RestartWaits(), Installs: list(v)}
	if err := m.MachinesReady(core.MachineFleet); err != nil {
		out.Unavailable = err.Error()
	}
	if err := m.MachinesReady(core.MachineCluster); err != nil {
		out.ClusterUnavailable = err.Error()
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) lookAtMachine(w http.ResponseWriter, r *http.Request) {
	m := s.machines(w)
	if m == nil {
		return
	}
	var in core.MachineLogin
	if !readJSON(w, r, &in, false) {
		return
	}
	v, err := m.LookAtMachine(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	v.Disks = list(v.Disks)
	writeJSON(w, http.StatusOK, v)
}

// machineTokenTTL covers the build on the machine: the token is used at its
// first boot.
const machineTokenTTL = 3 * time.Hour

func (s *Server) installMachine(w http.ResponseWriter, r *http.Request) {
	m := s.machines(w)
	if m == nil || !s.requireFresh(w, r) {
		return
	}
	var in core.MachineInstallRequest
	if !readJSON(w, r, &in, false) {
		return
	}
	if in.Role != core.MachineCluster {
		var err error
		if in.EnrolToken, err = s.deps.Nodes.NewEnrolToken(r.Context(), machineTokenTTL); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	v, err := m.InstallMachine(r.Context(), in)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) machineLogs(w http.ResponseWriter, r *http.Request) {
	m := s.machines(w)
	if m == nil {
		return
	}
	ctx, cancel := s.streamContext(r)
	defer cancel()
	l := newLogStream(w)
	err := m.MachineLog(ctx, r.PathValue("id"), l, truthy(r.URL.Query().Get("follow")))
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		err = nil
	}
	s.endLogStream(w, r, l, err)
}
