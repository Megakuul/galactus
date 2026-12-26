package core

// What each agent can do in Galactus. This list is the one source: the API
// serves it, the console shows it and names the reason where something is
// missing, and docs/AGENTS-COMPARED.md is written from it (features_test.go).
// Whoever closes a gap, or finds a new one, changes it here.

// FeatureState says how far an agent has a feature.
type FeatureState string

const (
	FeatureYes    FeatureState = "yes"
	FeaturePartly FeatureState = "partly" // works in another or a lesser way
	FeatureNo     FeatureState = "no"
)

// GapReason is why an agent does not have all of a feature.
type GapReason string

const (
	GapCLI   GapReason = "cli"   // its CLI cannot
	GapTerms GapReason = "terms" // its provider does not allow or support it
	GapOpen  GapReason = "open"  // nobody has built it yet
)

// FeatureSupport is how far one agent has a feature.
type FeatureSupport struct {
	State  FeatureState `json:"state"`
	Reason GapReason    `json:"reason,omitempty"` // unless State is yes
	// Why says what is missing and why, Instead what does the job.
	Why     string `json:"why,omitempty"`
	Instead string `json:"instead,omitempty"`
}

// AgentFeature is one line of the comparison.
type AgentFeature struct {
	ID     string                       `json:"id"`
	Name   string                       `json:"name"`
	Agents map[AgentKind]FeatureSupport `json:"agents"`
}

// IDs of the features the console asks about (lib/features.js).
const (
	FeatureSideQuestions = "side_questions"
	FeatureUnattended    = "unattended"
	FeatureWindows       = "windows"
)

// ComparedAgents are the agents of AgentFeatures, in the order they are shown.
var ComparedAgents = []AgentKind{AgentClaude, AgentCodex, AgentAntigravity}

// FeaturesCheckedAt is when versions and terms were last read, and
// FeaturesCheckedWith what was read.
const (
	FeaturesCheckedAt   = "2026-12-26"
	FeaturesCheckedWith = "Claude Code 2.1.354, Codex 0.179.0, Antigravity 1.6.2"
)

func feature(id, name string, claude, codex, antigravity FeatureSupport) AgentFeature {
	return AgentFeature{ID: id, Name: name, Agents: map[AgentKind]FeatureSupport{
		AgentClaude: claude, AgentCodex: codex, AgentAntigravity: antigravity,
	}}
}

// AgentComparison is AgentFeatures as the API serves it.
type AgentComparison struct {
	CheckedAt   string         `json:"checked_at"`
	CheckedWith string         `json:"checked_with"`
	Agents      []AgentKind    `json:"agents"`
	Features    []AgentFeature `json:"features"`
}

func CompareAgents() AgentComparison {
	return AgentComparison{FeaturesCheckedAt, FeaturesCheckedWith, ComparedAgents, AgentFeatures()}
}

// AgentFeatures compares the agents.
func AgentFeatures() []AgentFeature {
	yes := FeatureSupport{State: FeatureYes}
	partly := func(r GapReason, why, instead string) FeatureSupport {
		return FeatureSupport{FeaturePartly, r, why, instead}
	}
	no := func(r GapReason, why, instead string) FeatureSupport {
		return FeatureSupport{FeatureNo, r, why, instead}
	}
	const (
		unattended = "Google's terms allow its CLI in scripts, but its developer forum says that requests nobody made are not supported on personal plans and can lock the account."
		standIn    = "A Claude or Codex account does it, if the project allows one (project settings, “Work that starts by itself”)."
		oneTurn    = "The CLI runs one turn and ends, and what it started ends with it."
		detached   = "The agent starts long work with “galactus run --detach”, which goes on by itself."
	)
	return []AgentFeature{
		feature("sessions", "Sessions: messages, queue, stop, pause, files and pictures, model and effort, jobs, delivery, going on after a restart or a limit", yes, yes, yes),
		feature("delegates", "Doing a part of another agent's work, checking it, taking a session over", yes, yes, yes),
		feature("chat", "Project chat", yes, yes, yes),
		feature(FeatureSideQuestions, "Side questions, with pictures and files", yes, yes,
			partly(GapCLI, "The CLI cannot copy a conversation outside its own terminal.", "A new conversation reads Galactus's record of the session and answers from that.")),
		feature("streaming", "Text appears while it is written", yes,
			no(GapCLI, "“codex exec” reports a message when it is finished.", "Each message, command and edit appears as soon as it is complete."), yes),
		feature("background", "Commands and sub-agents that go on after the turn", yes,
			no(GapCLI, oneTurn, detached), no(GapCLI, oneTurn, detached)),
		feature("terminal", "Opening the session in the agent's own terminal", yes, yes,
			partly(GapCLI, "A conversation begun there has an ID that the CLI tells nobody.", "It opens after the first message.")),
		feature("brief", "Edits wait until the request is understood", yes, yes, yes),
		feature("skills", "Skills of the project's audience", yes, yes, yes),
		feature("own_settings", "Each session has its own copy of the account's settings", yes, yes,
			no(GapOpen, "Its sessions share the settings folder of their account, so one can change it for the others.", "Use a Google account for one project only if that matters (project settings, Isolation).")),
		feature(FeatureUnattended, "Ideas that start by themselves", yes, yes, no(GapTerms, unattended, standIn)),
		feature("follow_up", "A session that stopped too early is checked and goes on", yes, yes,
			partly(GapTerms, unattended, "A Claude or Codex account looks at it and takes it over if something is left, if the project allows one (project settings, “Work that starts by itself”). Otherwise you are asked.")),
		feature(FeatureWindows, "The next 5-hour window starts by itself", yes, yes,
			no(GapTerms, unattended, "Claude and Codex accounts have it. Here a window starts when you use the account.")),
		feature("usage", "Usage is read while a turn runs, so that “Keep free for me” can stop it", yes, yes,
			partly(GapTerms, "Requests nobody made are not supported on Google's personal plans, so it is read when a session starts and when a turn ends.", "")),
		feature("move", "A session at a long limit moves to another account by itself", yes,
			no(GapTerms, "OpenAI's terms forbid getting around rate limits.", "The session names an account that is free, and you move it with one press."),
			no(GapTerms, "Google has suspended accounts that were switched automatically.", "The session names an account that is free, and you move it with one press.")),
		feature("move_conversation", "The conversation comes along to another account", yes, yes,
			partly(GapOpen, "Whether the CLI opens a conversation of another account has not been tried; it takes two Google accounts.", "A new conversation reads Galactus's record of the session.")),
		feature("pictures", "Making pictures", no(GapCLI, "The CLI has no tool for it.", "Any session has them made by an Antigravity account (“galactus imagine”)."),
			partly(GapOpen, "The CLI has a tool for it, but “galactus imagine” does not use it yet.", "A Codex session makes a picture when you ask it to, or has them made by an Antigravity account."), yes),
		feature("late_pictures", "Missing pictures are made later, when the quota is back", yes, yes,
			partly(GapTerms, unattended, "A Claude or Codex account takes the session over and has them made, if the project allows one. Otherwise you are asked once the quota is back.")),
	}
}
