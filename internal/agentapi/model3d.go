package agentapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
	"github.com/megakuul/galactus/internal/model3d"
)

// 3D models from pictures. The CLI uploads the pictures and downloads the
// result, so the server opens no path the sandbox names and the login to
// the service stays outside.

// models3D returns the service, or nil after answering that there is none for
// this session.
func (ss *session) models3D(w http.ResponseWriter, r *http.Request) *model3d.Service {
	if ss.srv.deps.Models3D == nil {
		writeUnavailable(w, "3D models from pictures are not available on this control plane")
		return nil
	}
	if !ss.mayUse(r.Context(), core.KindModel3D, "") {
		writeErr(w, http.StatusForbidden, wire.CodeForbidden, "only administrators and maintainers may spend the credits for 3D models, and the user this session works for or who wrote the last message is neither")
		return nil
	}
	return ss.srv.deps.Models3D
}

func writeModel3DErr(w http.ResponseWriter, err error) {
	if errors.Is(err, model3d.ErrUnavailable) {
		writeErr(w, http.StatusServiceUnavailable, wire.CodeUnavailable, err.Error())
		return
	}
	writeCoreErr(w, err)
}

func (ss *session) writeModel3D(w http.ResponseWriter, svc *model3d.Service, m model3d.Model) {
	writeJSON(w, wire.Model3D{ID: m.ID, Service: svc.Maker.Name(), State: m.State, Percent: m.Percent, Credits: m.Credits, Message: m.Message, Note: m.Note, Reused: m.Reused})
}

func (ss *session) handleModel3DStart(w http.ResponseWriter, r *http.Request) {
	svc := ss.models3D(w, r)
	if svc == nil {
		return
	}
	defer ss.enter()()
	bad := func(msg string) { writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, msg) }
	r.Body = http.MaxBytesReader(w, r.Body, int64(len(model3d.Sides))*wire.MaxModel3DPicture+1<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		bad("the pictures did not arrive: " + err.Error())
		return
	}
	defer r.MultipartForm.RemoveAll()
	o := model3d.Order{Quality: r.FormValue("quality")}
	var err error
	if o.Faces, err = strconv.Atoi(r.FormValue("faces")); err != nil {
		bad("faces must be a number")
		return
	}
	for _, side := range model3d.Sides {
		f, _, err := r.FormFile(side)
		if errors.Is(err, http.ErrMissingFile) {
			continue
		} else if err != nil {
			bad(err.Error())
			return
		}
		data, err := io.ReadAll(io.LimitReader(f, wire.MaxModel3DPicture+1))
		f.Close()
		if err != nil {
			bad("the " + side + " picture was cut off: " + err.Error())
			return
		}
		if len(data) > wire.MaxModel3DPicture {
			bad(fmt.Sprintf("the %s picture is larger than %s; scale it down", side, wire.FormatBytes(wire.MaxModel3DPicture)))
			return
		}
		o.Pictures = append(o.Pictures, model3d.Picture{Side: side, Data: data, Ext: wire.PictureExt(data)})
	}
	m, err := svc.Start(r.Context(), ss.s.ProjectID, ss.s.ID, o, r.FormValue("again") == "true")
	if err != nil {
		writeModel3DErr(w, err)
		return
	}
	ss.writeModel3D(w, svc, m)
}

func (ss *session) handleModel3D(w http.ResponseWriter, r *http.Request) {
	svc := ss.models3D(w, r)
	if svc == nil {
		return
	}
	defer ss.enter()()
	var wait time.Duration
	if v := r.URL.Query().Get("wait"); v != "" {
		var err error
		if wait, err = time.ParseDuration(v); err != nil || wait < 0 {
			writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, "wait must be a duration such as 50s")
			return
		}
	}
	m, err := svc.Wait(r.Context(), ss.s.ProjectID, r.PathValue("id"), min(wait, wire.MaxModel3DWait))
	if err != nil {
		writeModel3DErr(w, err)
		return
	}
	ss.writeModel3D(w, svc, m)
}

func (ss *session) handleModel3DFile(w http.ResponseWriter, r *http.Request) {
	svc := ss.models3D(w, r)
	if svc == nil {
		return
	}
	defer ss.enter()()
	rc, err := svc.Open(r.Context(), ss.s.ProjectID, r.PathValue("id"), r.URL.Query().Get("preview") != "")
	if err != nil {
		writeModel3DErr(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	if _, err := io.Copy(w, rc); err != nil {
		panic(http.ErrAbortHandler) // the client must not take it for complete
	}
}

func (ss *session) handleModel3DTools(w http.ResponseWriter, r *http.Request) {
	svc := ss.models3D(w, r)
	if svc == nil {
		return
	}
	tools, err := svc.Tools(r.Context())
	if err != nil {
		writeModel3DErr(w, err)
		return
	}
	writeJSON(w, tools)
}

func (ss *session) handleModel3DEdit(w http.ResponseWriter, r *http.Request) {
	svc := ss.models3D(w, r)
	if svc == nil {
		return
	}
	defer ss.enter()()
	bad := func(msg string) { writeErr(w, http.StatusBadRequest, wire.CodeBadRequest, msg) }
	r.Body = http.MaxBytesReader(w, r.Body, wire.MaxModel3DFile+1<<20)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		bad("the model did not arrive: " + err.Error())
		return
	}
	defer r.MultipartForm.RemoveAll()
	var e model3d.Edit
	if err := json.Unmarshal([]byte(r.FormValue("edit")), &e); err != nil {
		bad("edit: " + err.Error())
		return
	}
	f, _, err := r.FormFile("model")
	if err != nil {
		bad("the model is missing: " + err.Error())
		return
	}
	defer f.Close()
	m, err := svc.StartEdit(r.Context(), ss.s.ProjectID, ss.s.ID, f, e, r.FormValue("again") == "true")
	if err != nil {
		writeModel3DErr(w, err)
		return
	}
	ss.writeModel3D(w, svc, m)
}

func (ss *session) handleModel3DMoves(w http.ResponseWriter, r *http.Request) {
	svc := ss.models3D(w, r)
	if svc == nil {
		return
	}
	all, err := svc.Motions(r.Context(), r.URL.Query().Get("rig"))
	if err != nil {
		writeModel3DErr(w, err)
		return
	}
	writeJSON(w, all)
}
