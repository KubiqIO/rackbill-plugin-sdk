package plugin

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

type gameTestPanel struct {
	Provisioner
	GameServerManager
	t *testing.T
}

func (*gameTestPanel) Describe(context.Context) (ProvisionerInfo, error) {
	return ProvisionerInfo{Name: "game-panel", SupportsVM: true, SupportsGameServer: true}, nil
}

func gameTestRef() GameRef {
	return GameRef{TenantID: "co-2", ServiceID: "service-19", ExternalRef: "panel/server-42", Config: map[string]string{"cluster": "north"}}
}

func (p *gameTestPanel) checkRef(ref GameRef) {
	p.t.Helper()
	if want := gameTestRef(); !reflect.DeepEqual(ref, want) {
		p.t.Errorf("panel received server reference %+v, want %+v", ref, want)
	}
}

type gameDashboardPanel struct {
	gameTestPanel
	server    GameServer
	serverRef GameRef
	activity  GameActivityPage
	page      int
	err       error
}

func (p *gameDashboardPanel) GameServer(_ context.Context, ref GameRef) (GameServer, error) {
	p.serverRef = ref
	return p.server, p.err
}

func (p *gameDashboardPanel) GameActivity(_ context.Context, ref GameRef, page int) (GameActivityPage, error) {
	p.checkRef(ref)
	p.page = page
	return p.activity, p.err
}

func TestGameDashboardAndActivityRoundTrip(t *testing.T) {
	panel := &gameDashboardPanel{
		gameTestPanel: gameTestPanel{t: t},
		server: GameServer{
			Name: "Weekend world", Description: "Community server", Status: "restoring_backup",
			Address: "games.example.test:25565", SFTPHost: "files.example.test", SFTPPort: 2022, SFTPUsername: "player.42",
			Limits:        GameLimits{MemoryBytes: 8 << 30, SwapBytes: -1, DiskBytes: 32 << 30, CPUPct: 150, IOWeight: 500, Threads: "0-2", OOMKiller: true},
			FeatureLimits: GameFeatureLimits{Databases: 0, Backups: 3, Allocations: 2},
			Features:      []string{GameFeatureBackups, GameFeatureSchedules, GameFeatureActivity},
			DockerImage:   "example/game:2", Invocation: "game --world weekend", PanelURL: "https://panel.example.test/server/42",
			Details: map[string]string{"region": "north", "world": "weekend"},
		},
		activity: GameActivityPage{
			Page: 2, TotalPages: 6,
			Entries: []GameActivity{
				{ID: "evt-16", Event: "server:backup.complete", Description: "Saved weekend world", Actor: "operator", IP: "192.0.2.11",
					API: true, Properties: map[string]string{"backup": "b-5"}, TimestampUnix: 2_220_000_000},
				{ID: "evt-15", Event: "server:settings.rename", Actor: "player", TimestampUnix: 2_219_999_900},
			},
		},
	}
	provisioner := ProvisionerClient(dialProvisionerRPC(t, panel))
	ctx := t.Context()
	if info, err := provisioner.Describe(ctx); err != nil || !info.SupportsVM || !info.SupportsGameServer {
		t.Fatalf("game capability = %+v, err %v", info, err)
	}
	client := provisioner.(GameServerManager)
	server, err := client.GameServer(ctx, gameTestRef())
	if err != nil || !reflect.DeepEqual(server, panel.server) || !reflect.DeepEqual(panel.serverRef, gameTestRef()) {
		t.Fatalf("server for %+v = %+v, err %v", panel.serverRef, server, err)
	}
	page, err := client.GameActivity(ctx, gameTestRef(), 2)
	if err != nil || panel.page != 2 || !reflect.DeepEqual(page, panel.activity) {
		t.Fatalf("activity requested page %d, returned %+v, err %v", panel.page, page, err)
	}
	panel.err = status.Error(codes.Unavailable, "activity log unavailable")
	page, err = client.GameActivity(ctx, gameTestRef(), 2)
	if status.Code(err) != codes.Unavailable || !reflect.DeepEqual(page, GameActivityPage{}) {
		t.Fatalf("unavailable activity returned %+v, err %v", page, err)
	}
}

func TestGameServerRefusalAndOutage(t *testing.T) {
	panel := &gameDashboardPanel{gameTestPanel: gameTestPanel{t: t}}
	wire := dialProvisionerRPC(t, panel)
	client := ProvisionerClient(wire).(GameServerManager)
	ctx := t.Context()
	ref := gameTestRef()
	panel.err = fmt.Errorf("read server: %w", Refused("Server %s is being transferred.", "Weekend world"))
	// Non-Go hosts rely on the status code and provider message on the wire.
	_, err := wire.GetGameServer(ctx, &proto.GameServerRequest{Ref: &proto.GameRef{
		TenantId: ref.TenantID, ServiceId: ref.ServiceID, ExternalRef: ref.ExternalRef, Config: ref.Config,
	}})
	if got := status.Convert(err); got.Code() != codes.FailedPrecondition || got.Message() != "Server Weekend world is being transferred." {
		t.Fatalf("wire refusal = %v", err)
	}
	_, err = client.GameServer(ctx, ref)
	if reason, ok := IsRefused(err); !ok || reason != "Server Weekend world is being transferred." {
		t.Fatalf("wrapped panel refusal returned %v", err)
	}
	panel.err = status.Error(codes.Unavailable, "panel unavailable")
	_, err = client.GameServer(ctx, ref)
	if _, refused := IsRefused(err); refused || status.Code(err) != codes.Unavailable {
		t.Fatalf("panel outage returned %v", err)
	}
	panel.err = Refused("Select a server.")
	reply, err := wire.GetGameServer(ctx, &proto.GameServerRequest{})
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != "Select a server." ||
		reply != nil || !reflect.DeepEqual(panel.serverRef, GameRef{}) {
		t.Fatalf("missing server reference arrived as %+v, returned %+v, err %v", panel.serverRef, reply, err)
	}
}

// Every game operation is optional on the provisioner wire contract. A host
// probing a plain provisioner must get Unimplemented, including on actions
// where an empty response would otherwise mean the change succeeded.
func TestGameOperationsRequireGameServerCapability(t *testing.T) {
	game := ProvisionerClient(dialProvisionerRPC(t, testProvisioner{})).(GameServerManager)
	ctx, ref := t.Context(), gameTestRef()
	result := func(value any, err error) error {
		if value != nil && !reflect.ValueOf(value).IsZero() {
			return fmt.Errorf("returned a value %+v with error %v", value, err)
		}
		return err
	}
	for name, err := range map[string]error{
		"overview":        result(game.GameServer(ctx, ref)),
		"console session": result(game.GameConsole(ctx, ref)),
		"console command": game.GameCommand(ctx, ref, "list"),
		"list files":      result(game.GameFiles(ctx, ref, "/saves")),
		"read file":       result(game.GameFileRead(ctx, ref, "/saves/level.dat")),
		"write file":      game.GameFileWrite(ctx, ref, "/saves/level.dat", []byte("save")),
		"file action":     result(game.GameFileAction(ctx, ref, GameFileAction{Action: GameFileMkdir, Name: "worlds"})),
		"list backups":    result(game.GameBackups(ctx, ref)),
		"backup action":   result(game.GameBackupAction(ctx, ref, GameBackupAction{Action: GameBackupCreate, Name: "world"})),
		"list databases":  result(game.GameDatabases(ctx, ref)),
		"database action": result(game.GameDatabaseAction(ctx, ref, GameDatabaseAction{Action: GameDatabaseRotate, ID: "db-1"})),
		"list schedules":  result(game.GameSchedules(ctx, ref)),
		"schedule action": result(game.GameScheduleAction(ctx, ref, GameScheduleAction{Action: GameActionExecute, ID: "schedule-2"})),
		"task action":     result(game.GameTaskAction(ctx, ref, GameTaskAction{Action: GameActionDelete, ScheduleID: "schedule-2", ID: "task-1"})),
		"allocations":     result(game.GameAllocations(ctx, ref)),
		"allocation edit": result(game.GameAllocationAction(ctx, ref, GameAllocationAction{Action: GameAllocationPrimary, ID: "port-1"})),
		"list users":      result(game.GameUsers(ctx, ref)),
		"user action":     result(game.GameUserAction(ctx, ref, GameUserAction{Action: GameActionDelete, ID: "guest"})),
		"startup config":  result(game.GameStartup(ctx, ref)),
		"set variable":    result(game.GameVariableSet(ctx, ref, "MAX_PLAYERS", "20")),
		"settings":        game.GameSettings(ctx, ref, GameSettingsAction{Action: GameSettingsRename, Name: "New server"}),
		"activity":        result(game.GameActivity(ctx, ref, 1)),
	} {
		if _, refused := IsRefused(err); refused || status.Code(err) != codes.Unimplemented {
			t.Errorf("%s on a plain provisioner returned %v", name, err)
		}
	}
}

type gameBackupPanel struct {
	gameTestPanel
	list   GameBackupList
	action GameBackupAction
	reply  GameBackupActionResult
	err    error
}

func (p *gameBackupPanel) GameBackups(_ context.Context, ref GameRef) (GameBackupList, error) {
	p.checkRef(ref)
	return p.list, p.err
}

func (p *gameBackupPanel) GameBackupAction(_ context.Context, ref GameRef, in GameBackupAction) (GameBackupActionResult, error) {
	p.checkRef(ref)
	p.action = in
	return p.reply, p.err
}

func TestGameBackupInventoryAndActionsRoundTrip(t *testing.T) {
	finished := GameBackup{
		ID: "b-21", Name: "Before update", IgnoredFiles: []string{"logs/", "cache/"}, Bytes: 9 << 30, Checksum: "sha256:42",
		Successful: true, Locked: true, Completed: true, CreatedUnix: 2_220_000_000, CompletedUnix: 2_220_000_800,
	}
	pending := GameBackup{ID: "b-22", Name: "World save", IgnoredFiles: []string{"logs/", "cache/"}, Locked: true, CreatedUnix: 2_220_086_400}
	panel := &gameBackupPanel{gameTestPanel: gameTestPanel{t: t}, list: GameBackupList{Backups: []GameBackup{finished, pending}, Limit: 5}}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	ctx := t.Context()
	list, err := client.GameBackups(ctx, gameTestRef())
	if err != nil || !reflect.DeepEqual(list, panel.list) {
		t.Fatalf("backup inventory = %+v, err %v", list, err)
	}
	for _, tc := range []struct {
		in    GameBackupAction
		reply GameBackupActionResult
	}{
		{GameBackupAction{Action: GameBackupCreate, Name: pending.Name, Ignored: "logs/\ncache/", Locked: true}, GameBackupActionResult{Backup: &pending}},
		{GameBackupAction{Action: GameBackupDownload, ID: finished.ID}, GameBackupActionResult{URL: "https://files.example.test/download/b-21"}},
		{GameBackupAction{Action: GameBackupRestore, ID: finished.ID, Truncate: true}, GameBackupActionResult{}},
	} {
		t.Run(tc.in.Action, func(t *testing.T) {
			panel.reply = tc.reply
			got, err := client.GameBackupAction(ctx, gameTestRef(), tc.in)
			if err != nil || panel.action != tc.in || !reflect.DeepEqual(got, tc.reply) {
				t.Fatalf("panel received %+v, returned %+v, err %v", panel.action, got, err)
			}
		})
	}
	panel.err = Refused("Unlock this backup before deleting it.")
	panel.reply = GameBackupActionResult{Backup: &finished}
	result, err := client.GameBackupAction(ctx, gameTestRef(), GameBackupAction{Action: GameBackupDelete, ID: finished.ID})
	if reason, refused := IsRefused(err); !refused || reason != "Unlock this backup before deleting it." || result != (GameBackupActionResult{}) {
		t.Fatalf("deleting a locked backup returned %+v, err %v", result, err)
	}
	panel.err = status.Error(codes.Unavailable, "backup inventory offline")
	list, err = client.GameBackups(ctx, gameTestRef())
	if status.Code(err) != codes.Unavailable || len(list.Backups) != 0 || list.Limit != 0 {
		t.Fatalf("unavailable backup inventory returned %+v, err %v", list, err)
	}
}

type gameSchedulePanel struct {
	gameTestPanel
	list           []GameSchedule
	scheduleAction GameScheduleAction
	scheduleReply  *GameSchedule
	taskAction     GameTaskAction
	taskReply      *GameTask
	err            error
}

func (p *gameSchedulePanel) GameSchedules(_ context.Context, ref GameRef) ([]GameSchedule, error) {
	p.checkRef(ref)
	return p.list, p.err
}

func (p *gameSchedulePanel) GameScheduleAction(_ context.Context, ref GameRef, in GameScheduleAction) (*GameSchedule, error) {
	p.checkRef(ref)
	p.scheduleAction = in
	return p.scheduleReply, p.err
}

func (p *gameSchedulePanel) GameTaskAction(_ context.Context, ref GameRef, in GameTaskAction) (*GameTask, error) {
	p.checkRef(ref)
	p.taskAction = in
	return p.taskReply, p.err
}

func TestGameScheduleExecuteWithoutWireCron(t *testing.T) {
	panel := &gameSchedulePanel{gameTestPanel: gameTestPanel{t: t}}
	wire := dialProvisionerRPC(t, panel)
	// Only saving a schedule takes a cron expression. A host executing a
	// schedule can omit the nested cron message entirely.
	reply, err := wire.GameScheduleAction(t.Context(), &proto.GameScheduleActionRequest{
		Ref: gameRefToProto(gameTestRef()), Action: GameActionExecute, Id: "weekly",
	})
	want := GameScheduleAction{Action: GameActionExecute, ID: "weekly"}
	if err != nil || reply.GetSchedule() != nil || panel.scheduleAction != want {
		t.Fatalf("execute received %+v, returned %+v, err %v", panel.scheduleAction, reply, err)
	}
}

func TestGameSchedulesAndTasksRoundTrip(t *testing.T) {
	schedule := GameSchedule{
		ID: "sched-3", Name: "Weekly backup", Cron: GameCron{Minute: "15", Hour: "2", DayOfMonth: "*", Month: "1-6", DayOfWeek: "5"},
		CreatedUnix: 2_200_000_000, LastRunUnix: 2_220_000_000, NextRunUnix: 2_220_604_800,
		Tasks: []GameTask{
			{ID: "task-8", Sequence: 1, Action: "command", Payload: "say Saving the world"},
			{ID: "task-9", Sequence: 2, Action: "backup", Payload: "logs/", TimeOffset: 30, ContinueOnFailure: true},
		},
	}
	running := GameSchedule{
		ID: "sched-4", Name: "Restart", Active: true, Processing: true, OnlyWhenOnline: true,
		Tasks: []GameTask{{ID: "task-11", Sequence: 1, Action: "power", Payload: "restart", Queued: true}},
	}
	panel := &gameSchedulePanel{gameTestPanel: gameTestPanel{t: t}, list: []GameSchedule{schedule, running}}
	client := ProvisionerClient(dialProvisionerRPC(t, panel)).(GameServerManager)
	ctx := t.Context()
	list, err := client.GameSchedules(ctx, gameTestRef())
	if err != nil || !reflect.DeepEqual(list, panel.list) {
		t.Fatalf("schedules = %+v, err %v", list, err)
	}
	edited := schedule
	edited.Name, edited.Cron.Hour = "Friday archive", "4"
	edited.Active, edited.OnlyWhenOnline = true, true
	save := GameScheduleAction{
		Action: GameActionSave, ID: schedule.ID, Name: edited.Name, Cron: edited.Cron,
		Active: edited.Active, OnlyWhenOnline: edited.OnlyWhenOnline,
	}
	panel.scheduleReply = &edited
	got, err := client.GameScheduleAction(ctx, gameTestRef(), save)
	if err != nil || panel.scheduleAction != save || !reflect.DeepEqual(got, &edited) {
		t.Fatalf("save schedule received %+v, returned %+v, err %v", panel.scheduleAction, got, err)
	}
	updated := schedule.Tasks[1]
	updated.TimeOffset, updated.Payload = 120, "logs/\ncache/"
	task := GameTaskAction{
		Action: GameActionSave, ScheduleID: schedule.ID, ID: updated.ID, TaskAction: updated.Action,
		Payload: updated.Payload, TimeOffset: updated.TimeOffset, ContinueOnFailure: updated.ContinueOnFailure,
	}
	panel.taskReply = &updated
	saved, err := client.GameTaskAction(ctx, gameTestRef(), task)
	if err != nil || panel.taskAction != task || !reflect.DeepEqual(saved, &updated) {
		t.Fatalf("save task received %+v, returned %+v, err %v", panel.taskAction, saved, err)
	}
	panel.scheduleReply = nil
	execute := GameScheduleAction{Action: GameActionExecute, ID: schedule.ID}
	if got, err := client.GameScheduleAction(ctx, gameTestRef(), execute); err != nil || got != nil || panel.scheduleAction != execute {
		t.Fatalf("execute received %+v, returned %+v, err %v", panel.scheduleAction, got, err)
	}
	panel.taskReply = nil
	remove := GameTaskAction{Action: GameActionDelete, ScheduleID: schedule.ID, ID: updated.ID}
	if got, err := client.GameTaskAction(ctx, gameTestRef(), remove); err != nil || got != nil || panel.taskAction != remove {
		t.Fatalf("delete task received %+v, returned %+v, err %v", panel.taskAction, got, err)
	}
	const busy = "This schedule is already running."
	panel.err = Refused(busy)
	panel.scheduleReply, panel.taskReply = &running, &updated
	savedSchedule, err := client.GameScheduleAction(ctx, gameTestRef(), save)
	if reason, refused := IsRefused(err); !refused || reason != busy || savedSchedule != nil {
		t.Fatalf("rejected schedule edit returned %+v, err %v", savedSchedule, err)
	}
	saved, err = client.GameTaskAction(ctx, gameTestRef(), task)
	if reason, refused := IsRefused(err); !refused || reason != busy || saved != nil {
		t.Fatalf("rejected task edit returned %+v, err %v", saved, err)
	}
	panel.err = status.Error(codes.Unavailable, "schedule inventory unavailable")
	if list, err := client.GameSchedules(ctx, gameTestRef()); status.Code(err) != codes.Unavailable || len(list) != 0 {
		t.Fatalf("unavailable schedule inventory returned %+v, err %v", list, err)
	}
}
