package agentapi

import (
	"encoding/json"
	"testing"

	"github.com/megakuul/galactus/internal/agentapi/wire"
	"github.com/megakuul/galactus/internal/core"
)

func TestPictureWatch(t *testing.T) {
	type ev struct {
		kind core.EventKind
		data string
	}
	image := ev{core.EventToolUse, `{"id":"i","name":"generate_image"}`}
	refused := ev{core.EventToolResult, `{"id":"i","output":"image quota exceeded, resets in 5d","is_error":true}`}
	made := ev{core.EventToolResult, `{"id":"i","output":"saved"}`}
	for name, c := range map[string]struct {
		evs         []ev
		limit, made bool
	}{
		"refused":           {[]ev{image, refused}, true, false},
		"made, refused":     {[]ev{image, made, image, refused}, true, true},
		"refused, made":     {[]ev{image, refused, image, made}, false, true},
		"another tool":      {[]ev{{core.EventToolUse, `{"id":"b","name":"run_command"}`}, {core.EventToolResult, `{"id":"b","output":"Disk quota exceeded","is_error":true}`}}, false, false},
		"described":         {[]ev{image, made, {core.EventAssistant, `{"text":"1.jpg: a sign, weekly quota used up"}`}}, false, true},
		"repeated by agent": {[]ev{{core.EventAssistant, `{"text":"1.jpg: a tank\n**IMAGE ERROR:** You have exhausted your quota on this model. Resets in 5d 3h"}`}}, true, false},
		"other error":       {[]ev{{core.EventAssistant, `{"text":"IMAGE ERROR: blocked by a filter\n\nThe sign says image quota exceeded"}`}}, false, false},
	} {
		var w pictureWatch
		for _, e := range c.evs {
			w.see(core.Event{Kind: e.kind, Data: json.RawMessage(e.data)})
		}
		if (w.limit != nil) != c.limit || w.made != c.made {
			t.Errorf("%s: limit %+v, made %v", name, w.limit, w.made)
		}
	}
}

func TestReadPictureAnswer(t *testing.T) {
	as := []core.Account{{ID: "a", Label: "Main"}, {ID: "b", Label: "Second"}, {ID: "b2", Label: "Second"}, {ID: "n", Label: "Not mine"}, {ID: "w", Label: "Work"}}
	for _, c := range []struct {
		answer  string
		options []string
		id      string
		no      bool
	}{
		{"Second", []string{"Second"}, "b", false},
		{"second", []string{"Second"}, "b", false},
		{"Yes, take Second", []string{"Second"}, "b", false},
		{"yes", []string{"Second"}, "b", false},
		{"ja bitte", []string{"Second"}, "b", false},
		{"yes", []string{"Second", "Second (2)"}, "", false},
		{"use second (2)", []string{"Second", "Second (2)"}, "b2", false},
		{"take Not mine", []string{"Second", "Not mine"}, "n", false},
		{"Second or Not mine", []string{"Second", "Not mine"}, "", false},
		{"not Second", []string{"Second"}, "", false},
		{"Second, but only tomorrow", []string{"Second"}, "", false},
		{"leave Work alone", []string{"Work"}, "", false},
		{"anything except Work", []string{"Second", "Work"}, "", false},
		{"I will do the work myself", []string{"Work"}, "", false},
		{"stop using Work", []string{"Work"}, "", false},
		{"nimm Work bitte", []string{"Work"}, "w", false},
		{"go on with the Work account", []string{"Work"}, "w", false},
		{"what is Second?", []string{"Second"}, "", false},
		{"take Main", []string{"Second"}, "", false}, // not offered
		{"no", []string{"Second"}, "", true},
		{"Nein danke", []string{"Second"}, "", true},
		{"go on without", []string{"Second"}, "", true},
		{"", []string{"Second"}, "", false},
	} {
		q := core.Question{Answered: true, Answer: c.answer, Options: append(c.options, wire.PicturesWithout)}
		if id, no := readPictureAnswer(q, as); id != c.id || no != c.no {
			t.Errorf("%q of %q: %q, no %v", c.answer, c.options, id, no)
		}
	}
	if id, no := readPictureAnswer(core.Question{Answer: "Second", Options: []string{"Second"}}, as); id != "" || no {
		t.Error("an unanswered question opened an account")
	}
}
