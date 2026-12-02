package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type gameDatabasePanel struct {
	gameTestPanel
	list   GameDatabaseList
	action GameDatabaseAction
	result *GameDatabase
	err    error
}

func (p *gameDatabasePanel) GameDatabases(_ context.Context, ref GameRef) (GameDatabaseList, error) {
	p.checkRef(ref)
	return p.list, p.err
}

func (p *gameDatabasePanel) GameDatabaseAction(_ context.Context, ref GameRef, action GameDatabaseAction) (*GameDatabase, error) {
	p.checkRef(ref)
	p.action = action
	return p.result, p.err
}

func TestGameDatabaseInventoryAndActionsRoundTrip(t *testing.T) {
	world := GameDatabase{
		ID: "db-8", Name: "s42_world", Username: "world_writer", Password: "demo-password",
		Host: "db.example.test", Port: 3307, ConnectionsFrom: "192.0.2.%", MaxConnections: 12,
	}
	players := GameDatabase{
		ID: "db-9", Name: "s42_players", Username: "player_writer",
		Host: "players.example.test", Port: 3306, ConnectionsFrom: "%",
	}
	panel := &gameDatabasePanel{
		gameTestPanel: gameTestPanel{t: t},
		list:          GameDatabaseList{Databases: []GameDatabase{world}, Limit: 3},
	}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	if list, err := client.GameDatabases(ctx, ref); err != nil || !reflect.DeepEqual(list, panel.list) {
		t.Fatalf("GameDatabases returned %+v, err %v", list, err)
	}
	rotated := world
	rotated.Password = "replacement-password"
	for _, tc := range []struct {
		action GameDatabaseAction
		result *GameDatabase
	}{
		{GameDatabaseAction{Action: GameDatabaseCreate, Name: "players", Remote: players.ConnectionsFrom}, &players},
		{GameDatabaseAction{Action: GameDatabaseRotate, ID: world.ID}, &rotated},
		{GameDatabaseAction{Action: GameDatabaseDelete, ID: players.ID}, nil},
	} {
		t.Run(tc.action.Action, func(t *testing.T) {
			panel.result = tc.result
			got, err := client.GameDatabaseAction(ctx, ref, tc.action)
			if err != nil || panel.action != tc.action || !reflect.DeepEqual(got, tc.result) {
				t.Fatalf("panel received %+v, returned %+v, err %v", panel.action, got, err)
			}
		})
	}
	panel.err = Refused("The server has reached its database limit.")
	got, err := client.GameDatabaseAction(ctx, ref, GameDatabaseAction{Action: GameDatabaseCreate, Name: "stats", Remote: "%"})
	if reason, refused := IsRefused(err); !refused || reason != "The server has reached its database limit." || got != nil {
		t.Fatalf("database creation at limit returned %+v, err %v", got, err)
	}
	panel.err = status.Error(codes.Unavailable, "database inventory offline")
	list, err := client.GameDatabases(ctx, ref)
	if status.Code(err) != codes.Unavailable || len(list.Databases) != 0 || list.Limit != 0 {
		t.Fatalf("unavailable database inventory returned %+v, err %v", list, err)
	}
}
