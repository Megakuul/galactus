package model3d

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Studio is Tripo Studio (https://studio.tripo3d.ai), used through its MCP
// server with the credits of the account that logged in. The prepaid credit
// of Tripo's developer API is another purse and plays no part.
type Studio struct {
	auth  OAuth
	mcp   *mcp
	plain bool // tests: files may be at http addresses
}

func NewStudio() *Studio {
	const oauth, resource = "https://oauth.tripo3d.ai", "https://msapi.tripo3d.ai/mcp"
	return &Studio{
		auth: OAuth{
			Authorize: oauth + "/oauth2/auth", Token: oauth + "/oauth2/token", Register: oauth + "/oauth2/register", Revoke: oauth + "/oauth2/revoke",
			Resource: resource, Scope: "asset:read asset:download asset:upload asset:create task:read billing:read offline_access",
		},
		mcp: &mcp{url: resource, pause: 2 * time.Second},
	}
}

// studioModel is the version to order.
const studioModel = "v3.5-20261108"

// studioQuality are the names a texture size may go by and what a model costs
// by Tripo's list of 2026-12-25: 30, 5 for PBR, 10, 20 or 30 for the texture
// and 15 for the detailed shape.
var studioQuality = map[string]struct {
	texture, geometry []any
	credits           int
}{
	"standard": {[]any{"standard", "2k", "2K", 2048, "2048"}, []any{"standard"}, 45},
	"high":     {[]any{"detailed", "high", "4k", "4K", 4096, "4096"}, []any{"detailed"}, 70},
	"max":      {[]any{"extreme_detailed", "extreme", "ultra", "8k", "8K", 8192, "8192"}, []any{"detailed"}, 80},
}

var (
	objectKeys = []string{"object_key", "image_key", "image_object_key", "file_key", "key"}
	taskIDs    = []string{"task_id", "id"}
)

func (t *Studio) Name() string        { return "Tripo" }
func (t *Studio) OAuth() OAuth        { return t.auth }
func (t *Studio) Credits(o Order) int { return studioQuality[o.Quality].credits }

// studioTask is where a model stands: it is made first and exported then,
// each a task of its own.
type studioTask struct {
	Make   string `json:"make"`
	Model  string `json:"model,omitempty"`
	Wrap   string `json:"wrap,omitempty"` // the task that exports it
	Export string `json:"export,omitempty"`
	Tries  int    `json:"tries,omitempty"` // exports that failed
}

func (s studioTask) String() string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Tripo publishes no codes for its refusals, so its words have to tell.
var (
	planText = regexp.MustCompile(`(?i)\bplans?\b|member|subscri|upgrade|premium|\btier\b|entitle`)
	goneText = regexp.MustCompile(`(?i)not[ _]found|no longer|does not exist|deleted`)
)

// errSeveral: Tripo itself does not take several pictures from this account.
var errSeveral = fmt.Errorf("%w several pictures", ErrRefused)

// Start orders from all pictures. Tripo's free plan takes only one, and a
// refused order costs nothing: then the front has to do. It does not for
// any other reason, such as an argument: that is to be put right, not paid for.
func (t *Studio) Start(ctx context.Context, token, id string, o Order) (task, note string, err error) {
	task, err = t.order(ctx, token, id, o)
	if !errors.Is(err, errSeveral) {
		return task, "", err
	}
	o.Pictures = o.Pictures[:1]
	task, ferr := t.order(ctx, token, id+"-front", o)
	if errors.Is(ferr, ErrUnsure) || errors.Is(ferr, ErrBadToken) {
		return "", "", ferr
	} else if ferr != nil {
		return "", "", fmt.Errorf("%w; and from the front picture alone: %w", err, ferr)
	}
	return task, "made from the front picture alone, because Tripo did not take several, as on its free plan: " + err.Error(), nil
}

func (t *Studio) order(ctx context.Context, token, id string, o Order) (string, error) {
	name := "tripo_image_to_model"
	if len(o.Pictures) > 1 {
		name = "tripo_multiview_to_model"
	}
	// several marks a refusal that the front picture alone may get around.
	several := func(err error) error {
		if len(o.Pictures) > 1 && (errors.Is(err, errNoTool) || errors.Is(err, ErrRefused) && planText.MatchString(err.Error())) {
			return fmt.Errorf("%w: %w", errSeveral, err)
		}
		return err
	}
	tl, err := t.mcp.tool(ctx, token, name)
	if err != nil {
		return "", several(certain(err))
	}
	q := studioQuality[o.Quality]
	fine := o.Quality != Qualities[0] // what is paid extra must arrive
	wishes := []wish{
		{names: []string{"idempotency_key"}, values: []any{id}, need: true},
		{names: []string{"family"}, values: []any{"hd", "HD"}},
		{names: []string{"model_version", "version", "model"}, values: []any{studioModel, "v3.5"}},
		{names: []string{"texture", "with_texture", "enable_texture"}, values: []any{true}},
		{names: []string{"pbr", "enable_pbr", "with_pbr"}, values: []any{true}},
		{names: []string{"texture_quality", "texture_resolution", "texture_size"}, values: q.texture, need: fine},
		{names: []string{"geometry_quality", "geometry", "geometry_detail"}, values: q.geometry, need: fine},
		{names: []string{"face_limit", "max_faces", "faces"}, values: []any{o.Faces}},
	}
	pictures := func(keys []string) []wish {
		if len(keys) == 1 {
			return append(wishes, wish{names: append([]string{"image", "input"}, objectKeys...), values: []any{keys[0]}, need: true})
		}
		all := wishes
		for i, p := range o.Pictures {
			all = append(all, wish{names: []string{p.Side, p.Side + "_key", p.Side + "_image_key", p.Side + "_object_key", p.Side + "_image"}, values: []any{keys[i]}, need: true})
		}
		return all
	}
	// Whether the tool takes this is known before a picture is sent anywhere.
	if _, err := tl.arguments(pictures(make([]string, len(o.Pictures)))); err != nil {
		return "", err
	}
	keys := make([]string, len(o.Pictures))
	for i, p := range o.Pictures {
		if keys[i], err = t.upload(ctx, token, p); err != nil {
			return "", certain(fmt.Errorf("the %s picture was not taken: %w", p.Side, err))
		}
	}
	args, err := tl.arguments(pictures(keys))
	if err != nil {
		return "", err
	}
	out, err := t.mcp.call(ctx, token, name, args)
	if err != nil {
		return "", several(err)
	}
	task := findString(out, "task_id")
	if task == "" {
		task = findString(find(out, "task"), "id")
	}
	if task == "" {
		return "", fmt.Errorf("%w: it named no task", errShape)
	}
	return studioTask{Make: task}.String(), nil
}

// certain is for errors before anything was ordered.
func certain(err error) error {
	if errors.Is(err, ErrUnsure) {
		return fmt.Errorf("it did not answer, so nothing was ordered: %s", strings.TrimPrefix(err.Error(), ErrUnsure.Error()+": "))
	}
	return err
}

func (t *Studio) upload(ctx context.Context, token string, p Picture) (string, error) {
	kind := map[string]string{".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp"}[p.Ext]
	const name = "tripo_create_image_upload_grant"
	tl, err := t.mcp.tool(ctx, token, name)
	if err != nil {
		return "", err
	}
	args, err := tl.arguments([]wish{
		{names: []string{"content_type"}, values: []any{kind}, need: true},
		{names: []string{"size_bytes"}, values: []any{len(p.Data)}, need: true},
	})
	if err != nil {
		return "", err
	}
	out, err := t.mcp.call(ctx, token, name, args)
	if err != nil {
		return "", err
	}
	to, key := findString(out, "upload_url"), findString(out, "object_key")
	if to == "" || key == "" {
		return "", fmt.Errorf("%w: %s gave no address for the picture", errShape, name)
	}
	u, err := t.address(to)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", u, bytes.NewReader(p.Data))
	if err != nil {
		return "", errors.New("it named an address for the picture that is none")
	}
	req.Header.Set("Content-Type", kind)
	headers, _ := find(out, "required_headers").(map[string]any)
	for k, v := range headers {
		switch s := fmt.Sprint(v); {
		case strings.EqualFold(k, "Host"):
			req.Host = s
		case !strings.EqualFold(k, "Content-Length"): // is set from the picture
			req.Header.Set(k, s)
		}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("the upload broke off: %w", unsigned(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("the upload was answered with %s", resp.Status)
	}
	return key, nil
}

// unsigned takes the address, which opens the file for anybody, out of an
// error of net/http.
func unsigned(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

func (t *Studio) address(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" && !t.plain {
		return "", errors.New("it named a file that is not at an https address")
	}
	return s, nil
}

func (t *Studio) task(ctx context.Context, token, id string) (out any, status string, err error) {
	const name = "tripo_get_model_task"
	tl, err := t.mcp.tool(ctx, token, name)
	if err != nil {
		return nil, "", err
	}
	args, err := tl.arguments([]wish{{names: taskIDs, values: []any{id}, need: true}})
	if err != nil {
		return nil, "", err
	}
	if out, err = t.mcp.call(ctx, token, name, args); err != nil {
		return nil, "", err
	}
	if status = findString(out, "status"); status == "" {
		return nil, "", fmt.Errorf("%w: %s gave no status", errShape, name)
	}
	return out, status, nil
}

func ended(status string) bool {
	switch status {
	case "fail", "failed", "expire", "expired", "cancel", "cancelled", "banned":
		return true
	}
	return false
}

func (t *Studio) Task(ctx context.Context, token, task string) (Progress, error) {
	p := Progress{State: Running, Credits: -1, Task: task}
	var at studioTask
	if err := json.Unmarshal([]byte(task), &at); err != nil || at.Make == "" {
		return p, fmt.Errorf("%w: this order is not one of Tripo Studio", ErrRefused)
	}
	if at.Model == "" {
		out, status, err := t.task(ctx, token, at.Make)
		if err != nil {
			return p, err
		}
		if n, ok := find(out, "progress").(float64); ok {
			if n > 0 && n <= 1 && status != "success" {
				n *= 100
			}
			p.Percent = int(n)
		}
		if n, ok := find(out, "credits_consumed", "consumed_credits", "credit_cost", "credits").(float64); ok {
			p.Credits = int(math.Ceil(n))
		}
		if ended(status) {
			p.State = Failed
			p.Message = strings.TrimSpace("Tripo ended it as " + status + ". " + clip(findString(out, "error_message", "message", "error"), 300))
			return p, nil
		}
		if status != "success" {
			return p, nil
		}
		if at.Model = findString(out, "model_ids", "model_id"); at.Model == "" {
			return p, fmt.Errorf("%w: the task is done but names no model", errShape)
		}
		p.Task = at.String()
	}
	// From here on it is paid for. What goes wrong with the file is said, and
	// tried again when somebody asks for the model again.
	p.Percent = 99
	link, err := t.export(ctx, token, &at)
	p.Task = at.String()
	switch {
	case errors.Is(err, ErrBadToken):
		return p, err
	case errors.Is(err, ErrRefused) && goneText.MatchString(err.Error()):
		p.State, p.Message = Lost, "Tripo no longer has the model: "+err.Error()
		return p, nil
	case errors.Is(err, ErrRefused) && !errors.Is(err, errLater):
		p.State, p.Percent, p.Message = Done, 100, "Tripo made a model and does not hand out its file: "+err.Error()+". Its free plan only lets models of older versions be downloaded, and few of them a month; a paid plan at studio.tripo3d.ai solves that, and the model is then fetched without paying again"
		return p, nil
	case err != nil:
		return p, err
	case link == "":
		return p, nil
	}
	p.State, p.Percent, p.URL = Done, 100, link
	p.PreviewURL = t.preview(ctx, token, at.Model)
	return p, nil
}

// export has the model wrapped as a GLB and returns a fresh address of it, or
// "" while that takes.
func (t *Studio) export(ctx context.Context, token string, at *studioTask) (string, error) {
	if at.Export == "" && at.Wrap == "" {
		const name = "tripo_export_model"
		tl, err := t.mcp.tool(ctx, token, name)
		if err != nil {
			return "", err
		}
		args, err := tl.arguments([]wish{
			{names: []string{"source_model_id", "model_id"}, values: []any{at.Model}, need: true},
			{names: []string{"format"}, values: []any{"glb", "GLB"}, need: true},
			{names: []string{"texture_packaging"}, values: []any{"embedded"}},
			// The same model is exported once, however often this is asked.
			{names: []string{"idempotency_key"}, values: []any{fmt.Sprintf("galactus-export-%s-%d", at.Model, at.Tries)}},
		})
		if err != nil {
			return "", err
		}
		out, err := t.mcp.call(ctx, token, name, args)
		if err != nil {
			return "", err
		}
		at.Export = findString(out, "export_id")
		at.Wrap = cmp.Or(findString(out, "task_id"), findString(find(out, "task"), "id"))
		if at.Export == "" && at.Wrap == "" {
			return "", fmt.Errorf("%w: %s named neither task nor export", errShape, name)
		}
	}
	if at.Export == "" {
		out, status, err := t.task(ctx, token, at.Wrap)
		if err != nil {
			return "", err
		}
		if ended(status) {
			at.Wrap = ""
			at.Tries++
			return "", fmt.Errorf("%w: the export ended as %s %s", ErrRefused, status, clip(findString(out, "error_message", "message", "error"), 300))
		}
		if status != "success" {
			return "", nil
		}
		if at.Export = findString(out, "export_id"); at.Export == "" {
			return "", fmt.Errorf("%w: the export is done but has no ID", errShape)
		}
	}
	const name = "tripo_get_model_export"
	tl, err := t.mcp.tool(ctx, token, name)
	if err != nil {
		return "", err
	}
	args, err := tl.arguments([]wish{{names: []string{"export_id", "id"}, values: []any{at.Export}, need: true}})
	if err != nil {
		return "", err
	}
	out, err := t.mcp.call(ctx, token, name, args)
	if err != nil {
		return "", err
	}
	return findString(out, "download_url"), nil
}

// preview is Tripo's own picture of a model. Nothing depends on it.
func (t *Studio) preview(ctx context.Context, token, model string) string {
	const name = "tripo_get_model_asset"
	tl, err := t.mcp.tool(ctx, token, name)
	if err != nil {
		return ""
	}
	args, err := tl.arguments([]wish{{names: []string{"model_id", "asset_id", "id"}, values: []any{model}, need: true}})
	if err != nil {
		return ""
	}
	out, err := t.mcp.callOnce(ctx, token, name, args)
	if err != nil {
		return ""
	}
	return findString(out, "image_url", "rendered_image_url", "preview_url", "thumbnail_url")
}

// Tools is what the server says about its tools, for whoever has to find out
// why an order does not work.
func (t *Studio) Tools(ctx context.Context, token string) (json.RawMessage, error) {
	t.mcp.close()
	_, tools, err := t.mcp.open(ctx, token)
	if err != nil {
		return nil, err
	}
	return json.Marshal(tools)
}

// Fetch downloads a file. The login does not go along.
func (t *Studio) Fetch(ctx context.Context, address string) (io.ReadCloser, error) {
	u, err := t.address(address)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, errors.New("it named a file at an address that is none")
	}
	req.Header.Set("User-Agent", "galactus")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, unsigned(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("the file could not be fetched: %s", resp.Status)
	}
	return resp.Body, nil
}
