package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type gameConsolePanel struct {
	gameTestPanel
	session GameConsole
	command string
	err     error
}

func (p *gameConsolePanel) GameConsole(_ context.Context, ref GameRef) (GameConsole, error) {
	p.checkRef(ref)
	return p.session, p.err
}

func (p *gameConsolePanel) GameCommand(_ context.Context, ref GameRef, command string) error {
	p.checkRef(ref)
	p.command = command
	return p.err
}

func TestGameConsoleSessionAndCommandRoundTrip(t *testing.T) {
	panel := &gameConsolePanel{
		gameTestPanel: gameTestPanel{t: t},
		session: GameConsole{
			Protocol: GameConsoleWings, WebsocketURL: "wss://wings.example.test/api/servers/42/ws",
			Headers: map[string]string{"Origin": "https://panel.example.test"},
			Token:   "first-test-ticket", ExpiresUnix: 2_220_000_000,
			CAPEM: "test daemon CA", InsecureSkipVerify: true,
		},
	}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	if got, err := client.GameConsole(ctx, ref); err != nil || !reflect.DeepEqual(got, panel.session) {
		t.Fatalf("GameConsole returned %+v, err %v", got, err)
	}
	panel.session.Token = "renewed-test-ticket"
	panel.session.ExpiresUnix += 60
	if got, err := client.GameConsole(ctx, ref); err != nil || !reflect.DeepEqual(got, panel.session) {
		t.Fatalf("console refresh returned %+v, err %v", got, err)
	}
	const command = "say Round 2 starts in 30 seconds!"
	if err := client.GameCommand(ctx, ref, command); err != nil || panel.command != command {
		t.Fatalf("panel received command %q, err %v", panel.command, err)
	}

	panel.err = Refused("Commands are disabled during backup.")
	err := client.GameCommand(ctx, ref, command)
	if reason, refused := IsRefused(err); !refused || reason != "Commands are disabled during backup." {
		t.Fatalf("command refusal returned %v", err)
	}
	panel.err = status.Error(codes.Unavailable, "panel offline")
	got, err := client.GameConsole(ctx, ref)
	if _, refused := IsRefused(err); refused || status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, GameConsole{}) {
		t.Fatalf("offline console returned %+v, err %v", got, err)
	}
}
