package project

import "github.com/megakuul/galactus/internal/core"

func effectiveStandIn(v string) string {
	if v == "" {
		return core.StandInAuto
	}
	return v
}

func checkStandInValue(v string) (string, error) {
	switch v {
	case "", core.StandInAuto, core.StandInOff, string(core.AgentClaude), string(core.AgentCodex):
		return effectiveStandIn(v), nil
	}
	return "", invalid("stand_in must be %q, %q, %q or %q, not %q", core.StandInAuto, core.AgentClaude, core.AgentCodex, core.StandInOff, v)
}
