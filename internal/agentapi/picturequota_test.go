package agentapi

import (
	"encoding/json"
	"testing"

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
