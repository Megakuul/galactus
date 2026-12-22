package main

import (
	"time"

	"github.com/megakuul/galactus/internal/core"
)

// seedInfo is what a checked account of the demo says about its CLI. The
// Claude and Codex lists are the ones the real CLIs printed on 2026-12-22
// (internal/usageprobe/testdata); Antigravity's list is made up, because its
// CLI was never seen signed in.
func seedInfo(provider core.AgentKind, plan string, at time.Time) core.AgentInfo {
	efforts := []string{"low", "medium", "high", "xhigh", "max"}
	info := core.AgentInfo{Plan: plan, LoggedIn: true, CheckedAt: at}
	switch provider {
	case core.AgentClaude:
		info.CLIVersion = "2.1.347"
		info.Models = []core.Model{
			{ID: "default", Name: "Opus 5.5", Resolved: "claude-opus-5-5", Description: "For complex work and everyday tasks", Efforts: efforts, Default: true, Features: []string{"fast mode", "auto mode", "adaptive thinking"}},
			{ID: "opus", Name: "Opus 5.5", Resolved: "claude-opus-5-5", Description: "For complex work and everyday tasks", Efforts: efforts, Features: []string{"fast mode", "auto mode", "adaptive thinking"}},
			{ID: "claude-fable-5-2", Name: "Fable 5.2", Description: "For your toughest challenges", Efforts: efforts, Features: []string{"fast mode", "auto mode", "adaptive thinking"}},
			{ID: "sonnet", Name: "Sonnet 5.5", Resolved: "claude-sonnet-5-5", Description: "Most efficient for simpler tasks", Efforts: efforts, Features: []string{"auto mode", "adaptive thinking"}},
			{ID: "haiku", Name: "Haiku 5.5", Resolved: "claude-haiku-5-5", Description: "Fastest for quick answers", Efforts: efforts, Features: []string{"auto mode", "adaptive thinking"}},
			{ID: "claude-fable-5-1", Name: "Fable 5.1", Description: "For your toughest challenges", Efforts: efforts, Legacy: true},
			{ID: "claude-opus-5", Name: "Opus 5", Description: "For complex work and everyday tasks", Efforts: efforts, Legacy: true},
			{ID: "claude-haiku-4-5-20251001", Name: "Haiku 4.5", Description: "Fastest for quick answers", Legacy: true},
		}
	case core.AgentCodex:
		info.CLIVersion = "0.177.4"
		codex := append(append([]string{}, efforts...), "ultra")
		info.Models = []core.Model{
			{ID: "gpt-6.3-astra", Name: "GPT-6.3-Astra", Description: "Our most capable and intuitive model.", Efforts: append(codex, "persistent"), DefaultEffort: "low", Default: true, Features: []string{"image input", "audio input", "fast mode"}},
			{ID: "gpt-6.2-sol", Name: "GPT-6.2-Sol", Description: "Fast, go-to model for coding and everyday work.", Efforts: codex, DefaultEffort: "low", Features: []string{"image input", "fast mode"}},
			{ID: "gpt-6.2-astra", Name: "GPT-6.2-Astra", Description: "Previous generation model for complex coding and professional work.", Efforts: codex, DefaultEffort: "low", Features: []string{"image input", "fast mode"}},
			{ID: "gpt-6.1-terra", Name: "GPT-6.1 Terra", Description: "Efficient model that excels at visual understanding and computer use.", Efforts: codex, DefaultEffort: "low", Features: []string{"image input", "fast mode"}},
		}
	case core.AgentAntigravity:
		info.CLIVersion = "1.5.29"
		agy := []string{"none", "low", "medium", "high", "xhigh", "max"}
		info.Models = []core.Model{
			{ID: "gemini-3.5-pro", Name: "Gemini 3.5 Pro", Efforts: agy, Default: true},
			{ID: "gemini-3.5-flash", Name: "Gemini 3.5 Flash", Efforts: agy},
		}
	}
	return info
}
