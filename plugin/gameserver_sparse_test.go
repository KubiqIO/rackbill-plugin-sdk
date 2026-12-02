package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"rackbill.com/sdk/plugin/proto"
)

// ProvisionerClient also accepts in-process implementations. These replies
// contain nil Go pointers before any protobuf serialization takes place.
type localGameInventory struct{ proto.ProvisionerClient }

func (localGameInventory) ListGameFiles(context.Context, *proto.GameFilesRequest, ...grpc.CallOption) (*proto.GameFilesResponse, error) {
	return &proto.GameFilesResponse{Files: []*proto.GameFile{{Name: "config"}, nil, {Name: "world.dat", IsFile: true}}}, nil
}

func (localGameInventory) ListGameBackups(context.Context, *proto.GameServerRequest, ...grpc.CallOption) (*proto.GameBackupsResponse, error) {
	return &proto.GameBackupsResponse{Limit: 5, Backups: []*proto.GameBackup{{Id: "nightly", Locked: true}, nil, {Id: "manual"}}}, nil
}

func (localGameInventory) ListGameDatabases(context.Context, *proto.GameServerRequest, ...grpc.CallOption) (*proto.GameDatabasesResponse, error) {
	return &proto.GameDatabasesResponse{Limit: 4, Databases: []*proto.GameDatabase{{Id: "world", Port: 3306}, nil, {Id: "stats", Port: 5432}}}, nil
}

func (localGameInventory) ListGameSchedules(context.Context, *proto.GameServerRequest, ...grpc.CallOption) (*proto.GameSchedulesResponse, error) {
	return &proto.GameSchedulesResponse{Schedules: []*proto.GameSchedule{
		{Id: "nightly", Tasks: []*proto.GameTask{{Id: "notify"}, nil, {Id: "save"}}},
		nil,
		{Id: "weekly", Tasks: []*proto.GameTask{{Id: "rotate"}}},
	}}, nil
}

func (localGameInventory) ListGameAllocations(context.Context, *proto.GameServerRequest, ...grpc.CallOption) (*proto.GameAllocationsResponse, error) {
	return &proto.GameAllocationsResponse{Limit: 6, Allocations: []*proto.GameAllocation{
		{Id: "a4", Ip: "192.0.2.44", Primary: true}, nil, {Id: "a6", Ip: "2001:db8::44"},
	}}, nil
}

func (localGameInventory) ListGameUsers(context.Context, *proto.GameServerRequest, ...grpc.CallOption) (*proto.GameUsersResponse, error) {
	return &proto.GameUsersResponse{Users: []*proto.GameUser{{Id: "owner", TwoFactor: true}, nil, {Id: "guest"}}}, nil
}

func TestGameInventoryPreservesSparseGoReplies(t *testing.T) {
	client := ProvisionerClient(localGameInventory{}).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	check := func(name string, got, want any, err error) {
		t.Helper()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %+v, want %+v, err %v", name, got, want, err)
		}
	}
	files, err := client.GameFiles(ctx, ref, "/")
	check("files", files, []GameFile{{Name: "config"}, {}, {Name: "world.dat", IsFile: true}}, err)
	backups, err := client.GameBackups(ctx, ref)
	check("backups", backups, GameBackupList{Limit: 5, Backups: []GameBackup{{ID: "nightly", Locked: true}, {}, {ID: "manual"}}}, err)
	databases, err := client.GameDatabases(ctx, ref)
	check("databases", databases, GameDatabaseList{Limit: 4, Databases: []GameDatabase{{ID: "world", Port: 3306}, {}, {ID: "stats", Port: 5432}}}, err)
	schedules, err := client.GameSchedules(ctx, ref)
	check("schedules", schedules, []GameSchedule{
		{ID: "nightly", Tasks: []GameTask{{ID: "notify"}, {}, {ID: "save"}}},
		{},
		{ID: "weekly", Tasks: []GameTask{{ID: "rotate"}}},
	}, err)
	allocations, err := client.GameAllocations(ctx, ref)
	check("allocations", allocations, GameAllocationList{Limit: 6, Allocations: []GameAllocation{
		{ID: "a4", IP: "192.0.2.44", Primary: true}, {}, {ID: "a6", IP: "2001:db8::44"},
	}}, err)
	users, err := client.GameUsers(ctx, ref)
	check("users", users.Users, []GameUser{{ID: "owner", TwoFactor: true}, {}, {ID: "guest"}}, err)
}
