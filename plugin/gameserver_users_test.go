package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type gameUsersPanel struct {
	gameTestPanel
	list   GameUserList
	err    error
	action GameUserAction
	result *GameUser
}

func (p *gameUsersPanel) GameUsers(_ context.Context, ref GameRef) (GameUserList, error) {
	p.checkRef(ref)
	return p.list, p.err
}

func (p *gameUsersPanel) GameUserAction(_ context.Context, ref GameRef, action GameUserAction) (*GameUser, error) {
	p.checkRef(ref)
	p.action = action
	return p.result, p.err
}

func TestGameUsersAndPermissionCatalogRoundTrip(t *testing.T) {
	user := GameUser{
		ID: "user-19", Username: "keeper", Email: "keeper@example.test", Image: "https://panel.example.test/avatars/19",
		TwoFactor: true, Permissions: []string{"file.read", "control.console"}, CreatedUnix: 2_220_000_000,
	}
	panel := &gameUsersPanel{gameTestPanel: gameTestPanel{t: t}, list: GameUserList{
		Users: []GameUser{user},
		Catalog: []GamePermissionGroup{
			{Key: "file", Description: "Server files", Permissions: []GamePermission{
				{Key: "file.read", Description: "List files"}, {Key: "file.update", Description: "Save changes"},
			}},
			{Key: "control", Description: "Server controls", Permissions: []GamePermission{
				{Key: "control.console", Description: "Send commands"},
			}},
		},
	}}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	list, err := client.GameUsers(ctx, ref)
	if err != nil || !reflect.DeepEqual(list, panel.list) {
		t.Fatalf("GameUsers returned %+v, err %v", list, err)
	}

	guest := GameUser{ID: "user-23", Username: "guest", Email: "guest@example.test", Permissions: []string{"file.read"}}
	invite := GameUserAction{Action: GameActionSave, Email: guest.Email, Permissions: guest.Permissions}
	panel.result = &guest
	got, err := client.GameUserAction(ctx, ref, invite)
	if err != nil || !reflect.DeepEqual(panel.action, invite) || !reflect.DeepEqual(got, &guest) {
		t.Fatalf("invite received %+v, returned %+v, err %v", panel.action, got, err)
	}
	cleared := user
	cleared.Permissions = nil
	panel.result = &cleared
	clearPermissions := GameUserAction{Action: GameActionSave, ID: user.ID, Permissions: []string{}}
	got, err = client.GameUserAction(ctx, ref, clearPermissions)
	if err != nil || got == nil || got.ID != user.ID || len(got.Permissions) != 0 {
		t.Fatalf("revoking permissions returned %+v, err %v", got, err)
	}
	if a := panel.action; a.Action != GameActionSave || a.ID != user.ID || a.Email != "" || len(a.Permissions) != 0 {
		t.Fatalf("panel received permission change %+v", a)
	}
	panel.result = nil
	remove := GameUserAction{Action: GameActionDelete, ID: guest.ID}
	got, err = client.GameUserAction(ctx, ref, remove)
	if err != nil || got != nil || panel.action.Action != GameActionDelete || panel.action.ID != guest.ID {
		t.Fatalf("remove received %+v, returned %+v, err %v", panel.action, got, err)
	}
	const reason = "You cannot grant this permission."
	panel.err, panel.result = Refused(reason), &guest
	got, err = client.GameUserAction(ctx, ref, invite)
	if message, refused := IsRefused(err); !refused || message != reason || got != nil {
		t.Fatalf("refused invitation returned %+v, err %v", got, err)
	}
	panel.err = status.Error(codes.Unavailable, "user directory unavailable")
	list, err = client.GameUsers(ctx, ref)
	if _, refused := IsRefused(err); refused || status.Code(err) != codes.Unavailable || len(list.Catalog) != 0 || len(list.Users) != 0 {
		t.Fatalf("unavailable catalog returned %+v, err %v", list, err)
	}
}
