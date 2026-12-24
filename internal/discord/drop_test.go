package discord

import (
	"context"
	"testing"

	dg "github.com/bwmarrin/discordgo"
)

func TestDropProjectDeletesChannel(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.bot.setAPI(h.api)
	mine, err := h.api.CreateChannel("g", channelNamed("rocket"))
	if err != nil {
		t.Fatal(err)
	}
	other, _ := h.api.CreateChannel("g", channelNamed("garden"))
	h.bot.kvPut(ctx, nsProjectChan, "proj1", mine.ID)
	h.bot.kvPut(ctx, nsProjectChan, "proj2", other.ID)
	h.bot.record(ctx, histEntry{Key: "a", ProjectID: "proj1", Text: "x"})
	h.bot.record(ctx, histEntry{Key: "b", ProjectID: "proj2", Text: "y"})
	for range 2 { // the second time there is nothing left to delete
		if err := h.bot.DropProject(ctx, "proj1", []string{"s1"}); err != nil {
			t.Fatal(err)
		}
	}
	if h.api.channels[mine.ID] != nil || h.api.channels[other.ID] == nil {
		t.Errorf("channels %v", h.api.channels)
	}
	if es := h.bot.history(ctx); len(es) != 1 || es[0].ProjectID != "proj2" {
		t.Errorf("history %+v", es)
	}
}

func channelNamed(name string) dg.GuildChannelCreateData {
	return dg.GuildChannelCreateData{Name: name}
}
