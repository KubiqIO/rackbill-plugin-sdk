package plugin

import (
	"context"
	"reflect"
	"testing"
)

type gameAllocationPanel struct {
	gameTestPanel
	list   GameAllocationList
	action GameAllocationAction
	reply  *GameAllocation
	err    error
}

func (p *gameAllocationPanel) GameAllocations(_ context.Context, ref GameRef) (GameAllocationList, error) {
	p.checkRef(ref)
	return p.list, p.err
}

func (p *gameAllocationPanel) GameAllocationAction(_ context.Context, ref GameRef, in GameAllocationAction) (*GameAllocation, error) {
	p.checkRef(ref)
	p.action = in
	return p.reply, p.err
}

func TestGameNetworkAllocationsRoundTrip(t *testing.T) {
	primary := GameAllocation{ID: "alloc-13", IP: "192.0.2.33", Alias: "play.example.test", Port: 25565, Notes: "Game", Primary: true}
	voice := GameAllocation{ID: "alloc-27", IP: "2001:db8::42", Port: 65535, Notes: "Voice"}
	panel := &gameAllocationPanel{
		gameTestPanel: gameTestPanel{t: t},
		list:          GameAllocationList{Allocations: []GameAllocation{primary, voice}, Limit: 4},
	}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	list, err := client.GameAllocations(ctx, ref)
	if err != nil || !reflect.DeepEqual(list, panel.list) {
		t.Fatalf("allocation list = %+v, want %+v, err %v", list, panel.list, err)
	}
	updated := voice
	updated.Notes = "Team voice (夜)"
	edit := GameAllocationAction{Action: GameAllocationNotes, ID: voice.ID, Notes: updated.Notes}
	panel.reply = &updated
	got, err := client.GameAllocationAction(ctx, ref, edit)
	if err != nil || panel.action != edit || got == nil || *got != updated {
		t.Fatalf("edit received %+v, returned %+v, err %v", panel.action, got, err)
	}
	panel.reply = nil
	remove := GameAllocationAction{Action: GameAllocationDelete, ID: voice.ID}
	if got, err := client.GameAllocationAction(ctx, ref, remove); err != nil || panel.action != remove || got != nil {
		t.Fatalf("delete received %+v, returned %+v, err %v", panel.action, got, err)
	}
	panel.err = Refused("The primary allocation cannot be removed.")
	remove.ID = primary.ID
	got, err = client.GameAllocationAction(ctx, ref, remove)
	if reason, refused := IsRefused(err); !refused || reason != "The primary allocation cannot be removed." || got != nil || panel.action != remove {
		t.Fatalf("primary deletion received %+v, returned %+v, err %v", panel.action, got, err)
	}
	const reason = "Allocations are unavailable during transfer."
	panel.err = Refused(reason)
	list, err = client.GameAllocations(ctx, ref)
	if message, refused := IsRefused(err); !refused || message != reason || len(list.Allocations) != 0 || list.Limit != 0 {
		t.Fatalf("refused allocation list returned %+v, err %v", list, err)
	}
}
