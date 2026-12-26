package model3d

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// studioSteps is what each step of an edit costs by Tripo's list of
// 2026-12-26. Low poly is 5 for the triangles and 30 for the method.
var studioSteps = map[string]int{StepParts: 40, StepFill: 30, StepLowPoly: 35, StepRig: 20, StepMotion: 20, StepMove: 10}

var studioTools = map[string]string{
	StepImport: "tripo_import_model", StepParts: "tripo_segment_model", StepFill: "tripo_complete_model", StepLowPoly: "tripo_smart_low_poly_model",
	StepRig: "tripo_rig_model", StepMotion: "tripo_text_to_motion", StepMove: "tripo_retarget_model",
}

func (t *Studio) StepCredits(kind string) int { return studioSteps[kind] }

func (t *Studio) StartEdit(ctx context.Context, token string, file io.ReadSeeker, size int64, steps []Step) (string, error) {
	at := studioTask{Edit: steps}
	// A skeleton is not worth its price when the movements cannot follow.
	for _, st := range steps {
		if _, err := t.mcp.tool(ctx, token, studioTools[st.Kind]); err != nil {
			return "", err
		}
	}
	if steps[0].Task != "" {
		return at.String(), nil
	}
	key, err := t.send(ctx, token, "tripo_create_model_upload_grant", wish{names: []string{"format"}, values: []any{"glb"}, need: true}, "application/octet-stream", file, size)
	if err != nil {
		return "", fmt.Errorf("the model was not taken: %w", err)
	}
	steps[0].Task, err = t.submit(ctx, token, studioTools[StepImport], steps[0], []wish{{names: []string{"resource_key", "object_key"}, values: []any{key}, need: true}})
	if err != nil {
		return "", err
	}
	return at.String(), nil
}

// submit orders a step. Its key makes a repeated call find the first order.
func (t *Studio) submit(ctx context.Context, token, name string, st Step, wishes []wish) (string, error) {
	tl, err := t.mcp.tool(ctx, token, name)
	if err != nil {
		return "", err
	}
	args, err := tl.arguments(append(wishes, wish{names: []string{"idempotency_key"}, values: []any{fmt.Sprintf("galactus-%s-%d", st.Key, st.Try)}, need: true}))
	if err != nil {
		return "", err
	}
	out, err := t.mcp.call(ctx, token, name, args)
	if err != nil {
		return "", err
	}
	id := cmp.Or(findString(out, "task_id"), findString(find(out, "task"), "id"))
	if id == "" {
		return "", fmt.Errorf("%w: %s named no task", errShape, name)
	}
	return id, nil
}

// edit gets an edit as far as it goes now, and reports whether its steps are
// done. A failure that is final is in p.
func (t *Studio) edit(ctx context.Context, token string, at *studioTask, p *Progress) (done bool, err error) {
	model := ""
	fail := func(st Step, why string) (bool, error) {
		p.State, p.Message = Failed, fmt.Sprintf("the step %s did not work: %s", st.Kind, why)
		return false, nil
	}
	for i := range at.Edit {
		st := &at.Edit[i]
		if st.Result == "" && st.Task == "" {
			name, wishes, err := t.stepOrder(*st, model, at.Edit)
			if err != nil {
				return false, err
			}
			st.Task, err = t.submit(ctx, token, name, *st, wishes)
			switch {
			case errors.Is(err, ErrBadToken), errors.Is(err, ErrUnsure), errors.Is(err, errLater):
				return false, err // asked again, which its key makes safe
			case err != nil:
				return fail(*st, err.Error())
			}
		}
		if st.Result == "" {
			out, status, err := t.task(ctx, token, st.Task)
			if err != nil {
				return false, err
			}
			if ended(status) {
				return fail(*st, strings.TrimSpace("Tripo ended it as "+status+". "+clip(findString(out, "error_message", "message", "error"), 300)))
			}
			if status != "success" {
				p.Percent = 95 * i / len(at.Edit)
				return false, nil
			}
			switch st.Kind {
			case StepMotion:
				st.Result = findString(out, "motion_id")
			case StepMove:
				st.Result = st.Task // exports name a movement by its task
			default:
				st.Result = findString(out, "model_ids", "model_id")
			}
			if st.Result == "" {
				return false, fmt.Errorf("%w: the step %s is done but names nothing", errShape, st.Kind)
			}
		}
		if st.Kind != StepMotion && st.Kind != StepMove {
			model = st.Result
		}
	}
	at.Model = model
	return true, nil
}

func (t *Studio) stepOrder(st Step, model string, all []Step) (name string, wishes []wish, err error) {
	name = studioTools[st.Kind]
	need := func(name string, v any) wish { return wish{names: []string{name}, values: []any{v}, need: true} }
	from := need("source_model_id", model)
	switch st.Kind {
	case StepParts:
		return name, []wish{from, need("segmentation_granularity", st.Arg)}, nil
	case StepFill:
		return name, []wish{from}, nil
	case StepLowPoly:
		return name, []wish{from, need("face_limit", int(st.Number)), need("quad", false), need("do_bake", true)}, nil
	case StepRig:
		return name, []wish{from, need("topology", st.Arg)}, nil
	case StepMotion:
		return name, []wish{need("segments", []any{map[string]any{"prompt": st.Arg, "duration_seconds": st.Number}})}, nil
	case StepMove:
		motion, source := st.Arg, "preset"
		for _, o := range all {
			if o.Kind == StepMotion && o.Key == st.Arg {
				motion, source = o.Result, "user_generated"
			}
		}
		return name, []wish{from, need("motion_id", motion), need("motion_source", source)}, nil
	}
	return "", nil, fmt.Errorf("%w: nobody knows the step %s", ErrRefused, st.Kind)
}

// clips are the movements an export takes along.
func clips(steps []Step) (out []any) {
	for _, st := range steps {
		if st.Kind == StepMove {
			out = append(out, st.Result)
		}
	}
	return out
}

func (t *Studio) Motions(ctx context.Context, token, body string) (out []Motion, err error) {
	const name = "tripo_list_motion_presets"
	tl, err := t.mcp.tool(ctx, token, name)
	if err != nil {
		return nil, err
	}
	for next, page := "", 0; page < 20; page++ {
		wishes := []wish{{names: []string{"topology"}, values: []any{body}, need: true}, {names: []string{"page_size"}, values: []any{50}}}
		if next != "" {
			wishes = append(wishes, wish{names: []string{"page_token"}, values: []any{next}, need: true})
		}
		args, err := tl.arguments(wishes)
		if err != nil {
			return nil, err
		}
		answer, err := t.mcp.call(ctx, token, name, args)
		if err != nil {
			return nil, err
		}
		out = append(out, motions(answer)...)
		if next = findString(answer, "next_page_token"); next == "" {
			break
		}
	}
	return out, nil
}

// motions finds the presets in an answer, however deep they are.
func motions(v any) (out []Motion) {
	switch v := v.(type) {
	case []any:
		for _, x := range v {
			out = append(out, motions(x)...)
		}
	case map[string]any:
		if id, _ := v["motion_id"].(string); id != "" {
			title, _ := v["title"].(string)
			kind, _ := v["action_type"].(string)
			return []Motion{{ID: id, Title: title, Kind: kind}}
		}
		for _, k := range sortedKeys(v) {
			out = append(out, motions(v[k])...)
		}
	}
	return out
}
