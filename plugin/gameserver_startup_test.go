package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"rackbill.com/sdk/plugin/proto"
)

type gameStartupPanel struct {
	gameTestPanel
	startup GameStartup
	key     string
	value   string
	updated GameVariable
	action  GameSettingsAction
	err     error
}

func (p *gameStartupPanel) GameStartup(_ context.Context, ref GameRef) (GameStartup, error) {
	p.checkRef(ref)
	return p.startup, p.err
}

func (p *gameStartupPanel) GameVariableSet(_ context.Context, ref GameRef, key, value string) (GameVariable, error) {
	p.checkRef(ref)
	p.key, p.value = key, value
	return p.updated, p.err
}

func (p *gameStartupPanel) GameSettings(_ context.Context, ref GameRef, action GameSettingsAction) error {
	p.checkRef(ref)
	p.action = action
	return p.err
}

func TestGameStartupVariablesAndSettingsRoundTrip(t *testing.T) {
	players := GameVariable{
		Name: "Player slots", Description: "Maximum players online", EnvVariable: "MAX_PLAYERS",
		DefaultValue: "10", Value: "20", Editable: true, Rules: "required|integer|between:1,64",
	}
	panel := &gameStartupPanel{
		gameTestPanel: gameTestPanel{t: t},
		startup: GameStartup{
			Command: "world --players 20", RawCommand: "world --players {{MAX_PLAYERS}}",
			Variables: []GameVariable{
				players,
				{Name: "Build", EnvVariable: "BUILD", Value: "stable"},
			},
			DockerImage: "world:v3", DockerImages: map[string]string{"Current": "world:v3", "Previous": "world:v2"},
		},
	}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	if got, err := client.GameStartup(ctx, ref); err != nil || !reflect.DeepEqual(got, panel.startup) {
		t.Fatalf("GameStartup returned %+v, err %v", got, err)
	}
	panel.updated = players
	panel.updated.Value = "32"
	got, err := client.GameVariableSet(ctx, ref, players.EnvVariable, "032")
	if err != nil || panel.key != players.EnvVariable || panel.value != "032" || got != panel.updated {
		t.Fatalf("panel received variable %q=%q, returned %+v, err %v", panel.key, panel.value, got, err)
	}
	for _, action := range []GameSettingsAction{
		{Action: GameSettingsRename, Name: "Evening world", Description: "Friday games"},
		{Action: GameSettingsDockerImage, DockerImage: "world:v2"},
	} {
		if err := client.GameSettings(ctx, ref, action); err != nil || panel.action != action {
			t.Fatalf("panel received settings %+v, want %+v, err %v", panel.action, action, err)
		}
	}
	panel.err = Refused("Build is a read-only variable.")
	got, err = client.GameVariableSet(ctx, ref, "BUILD", "nightly")
	if reason, refused := IsRefused(err); !refused || reason != "Build is a read-only variable." || got != (GameVariable{}) {
		t.Fatalf("read-only variable write returned %+v, err %v", got, err)
	}
	panel.err = Refused("A backup is in progress.")
	reinstall := GameSettingsAction{Action: GameSettingsReinstall}
	err = client.GameSettings(ctx, ref, reinstall)
	if reason, refused := IsRefused(err); !refused || reason != "A backup is in progress." || panel.action != reinstall {
		t.Fatalf("panel received reinstall %+v, err %v", panel.action, err)
	}
	const reason = "Startup configuration is unavailable during installation."
	panel.err = Refused(reason)
	startup, err := client.GameStartup(ctx, ref)
	if message, refused := IsRefused(err); !refused || message != reason || !reflect.DeepEqual(startup, GameStartup{}) {
		t.Fatalf("refused startup settings returned %+v, err %v", startup, err)
	}
}

type sparseGameWireServer struct {
	proto.UnimplementedProvisionerServer
}

func (sparseGameWireServer) GetGameServer(context.Context, *proto.GameServerRequest) (*proto.GameServerResponse, error) {
	return &proto.GameServerResponse{Name: "Weekend world", Features: []string{GameFeatureConsole}}, nil
}

func (sparseGameWireServer) SetGameVariable(context.Context, *proto.GameVariableSetRequest) (*proto.GameVariableSetResponse, error) {
	return &proto.GameVariableSetResponse{}, nil
}

func TestGameClientWithOmittedWireMetadata(t *testing.T) {
	conn := pluginTestConn(t, func(server *grpc.Server) error {
		proto.RegisterProvisionerServer(server, sparseGameWireServer{})
		return nil
	})
	client := ProvisionerClient(proto.NewProvisionerClient(conn)).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	want := GameServer{Name: "Weekend world", Features: []string{GameFeatureConsole}}
	if got, err := client.GameServer(ctx, ref); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("server without limit metadata returned %+v, err %v", got, err)
	}
	// The host only has the variable values reported back by the panel.
	if got, err := client.GameVariableSet(ctx, ref, "MAX_PLAYERS", "32"); err != nil || got != (GameVariable{}) {
		t.Fatalf("omitted variable returned %+v, err %v", got, err)
	}
}
