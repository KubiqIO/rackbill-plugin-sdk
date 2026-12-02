package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	sdk "rackbill.com/sdk/plugin"
)

const scaffoldToken = "example-credential-for-scaffold-tests"

func scaffoldConfig(t *testing.T) map[string]string {
	t.Helper()
	// Even a fully configured scaffold must leave the provider untouched.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("disabled scaffold sent an HTTP %s request to its provider", r.Method)
		w.WriteHeader(http.StatusNotImplemented)
	}))
	t.Cleanup(server.Close)
	return map[string]string{"api_url": server.URL, "api_token": scaffoldToken, "project": "team-5", "plan": "small"}
}

type scaffoldReply struct {
	value any
	err   error
}

func returned(value any, err error) scaffoldReply { return scaffoldReply{value: value, err: err} }

func checkScaffoldCalls(t *testing.T, calls func(context.Context) map[string]scaffoldReply) {
	t.Helper()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer stop()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
	}{
		{"unsupported", t.Context(), nil},
		{"canceled", canceled, context.Canceled},
		{"deadline exceeded", expired, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for operation, reply := range calls(tc.ctx) {
				if reply.value != nil && !reflect.ValueOf(reply.value).IsZero() {
					t.Errorf("%s returned a value of type %T", operation, reply.value)
				}
				if tc.err != nil {
					if !errors.Is(reply.err, tc.err) {
						t.Errorf("%s returned %v, want %v", operation, reply.err, tc.err)
					}
					continue
				}
				st := status.Convert(reply.err)
				if st.Code() != codes.Unimplemented || !strings.Contains(st.Message(), operation) {
					t.Errorf("%s returned %v, want an Unimplemented error naming the operation", operation, reply.err)
				}
				if strings.Contains(st.Message(), scaffoldToken) {
					t.Errorf("%s exposed the configured credential in its error", operation)
				}
			}
		})
	}
}

func TestScaffoldServiceAndBackupOperations(t *testing.T) {
	p := exampleProvisioner{}
	service := sdk.ServiceActionInput{TenantID: "tenant-a", ServiceID: "service-17", ExternalRef: "node-a/17", Config: scaffoldConfig(t)}
	order := sdk.ProvisionInput{TenantID: service.TenantID, ServiceID: service.ServiceID, AccountID: "account-9",
		Label: "web.example.test", Config: service.Config}
	renewal := sdk.ServiceRenewInput{TenantID: service.TenantID, ServiceID: service.ServiceID, ExternalRef: service.ExternalRef,
		Config: service.Config, PeriodEnd: time.Unix(2_200_000_000, 0)}
	panel := sdk.PanelRef(service)
	target := sdk.BackupTarget{TargetRef: "archive", Namespace: "tenant-a/service-17"}
	backup := sdk.ServiceBackupInput{TenantID: service.TenantID, ServiceID: service.ServiceID, ExternalRef: service.ExternalRef,
		Config: service.Config, Target: target, Label: sdk.SnapshotManual}
	restore := sdk.ServiceRestoreInput{TenantID: service.TenantID, ServiceID: service.ServiceID, ExternalRef: service.ExternalRef,
		Config: service.Config, Target: target, SnapshotID: "snapshot-4"}
	checkScaffoldCalls(t, func(ctx context.Context) map[string]scaffoldReply {
		return map[string]scaffoldReply{
			"Provision":         returned(p.Provision(ctx, order)),
			"Suspend":           returned(p.Suspend(ctx, service)),
			"Unsuspend":         returned(p.Unsuspend(ctx, service)),
			"Terminate":         returned(p.Terminate(ctx, service)),
			"RenewService":      returned(p.RenewService(ctx, renewal)),
			"NodeCapacity":      returned(p.NodeCapacity(ctx, service.TenantID, service.Config)),
			"ListConfigOptions": returned(p.ListConfigOptions(ctx, service.TenantID, "plan", service.Config)),
			"PanelLoginURL":     returned(p.PanelLoginURL(ctx, panel, "2001:db8::14")),
			"PanelUsage":        returned(p.PanelUsage(ctx, panel)),
			"BackupService":     returned(p.BackupService(ctx, backup)),
			"BackupJob":         returned(p.BackupJob(ctx, service.TenantID, service.Config, "job-4")),
			"RestoreService":    returned(p.RestoreService(ctx, restore)),
		}
	})
}

func TestScaffoldGuestManagement(t *testing.T) {
	p := exampleProvisioner{}
	ref := sdk.VMRef{TenantID: "tenant-b", ServiceID: "service-12", ExternalRef: "vm-12", Config: scaffoldConfig(t)}
	reinstall := ref
	reinstall.SSHKeys = []sdk.SSHKey{{Name: "workstation", PublicKey: "ssh-ed25519 AAAA test"}}
	checkScaffoldCalls(t, func(ctx context.Context) map[string]scaffoldReply {
		return map[string]scaffoldReply{
			"VMState":         returned(p.VMState(ctx, ref)),
			"VMPower":         returned(p.VMPower(ctx, ref, sdk.VMActionShutdown)),
			"VMMetrics":       returned(p.VMMetrics(ctx, ref, sdk.VMTimeframeDay)),
			"VMConsole":       returned(p.VMConsole(ctx, ref)),
			"VMResetPassword": returned(p.VMResetPassword(ctx, ref)),
			"VMReinstall":     returned(p.VMReinstall(ctx, reinstall)),
			"VMSetHostname":   {err: p.VMSetHostname(ctx, ref, "guest.example.test")},
			"VMAddresses":     returned(p.VMAddresses(ctx, ref)),
			"VMSetReverseDNS": {err: p.VMSetReverseDNS(ctx, ref, "192.0.2.14", "guest.example.test")},
			"VMGroups":        returned(p.VMGroups(ctx, ref)),
			"VMSetGroup":      returned(p.VMSetGroup(ctx, ref, "pool-1", "")),

			"VMPrivateNetworks":      returned(p.VMPrivateNetworks(ctx, ref)),
			"VMPrivateNetworkAction": {err: p.VMPrivateNetworkAction(ctx, ref, sdk.VMPrivateNetworkChange{Action: sdk.PrivateNetworkAttach, NetworkID: "net-5"})},
			"VMBackups":              returned(p.VMBackups(ctx, ref)),
			"VMBackupAction":         {err: p.VMBackupAction(ctx, ref, sdk.VMBackupRestore, "backup-7")},
			"VMBootMode":             returned(p.VMBootMode(ctx, ref)),
			"VMSetBootMode":          {err: p.VMSetBootMode(ctx, ref, sdk.VMBootISO, "image-3")},
			"VMISOAction":            {err: p.VMISOAction(ctx, ref, sdk.VMISOChange{Action: sdk.VMISODelete, ISOID: "image-3"})},
		}
	})
}

func TestScaffoldGamePanelOperations(t *testing.T) {
	p := exampleProvisioner{}
	ref := sdk.GameRef{TenantID: "tenant-c", ServiceID: "service-8", ExternalRef: "game-8", Config: scaffoldConfig(t)}
	checkScaffoldCalls(t, func(ctx context.Context) map[string]scaffoldReply {
		return map[string]scaffoldReply{
			"GameServer":      returned(p.GameServer(ctx, ref)),
			"GameConsole":     returned(p.GameConsole(ctx, ref)),
			"GameCommand":     {err: p.GameCommand(ctx, ref, "save")},
			"GameStartup":     returned(p.GameStartup(ctx, ref)),
			"GameVariableSet": returned(p.GameVariableSet(ctx, ref, "MAX_PLAYERS", "12")),
			"GameSettings":    {err: p.GameSettings(ctx, ref, sdk.GameSettingsAction{Action: sdk.GameSettingsRename, Name: "Practice server"})},
			"GameActivity":    returned(p.GameActivity(ctx, ref, 2)),

			"GameFiles":          returned(p.GameFiles(ctx, ref, "/config")),
			"GameFileRead":       returned(p.GameFileRead(ctx, ref, "/config/game.cfg")),
			"GameFileWrite":      {err: p.GameFileWrite(ctx, ref, "/config/game.cfg", []byte("max_players=12"))},
			"GameFileAction":     returned(p.GameFileAction(ctx, ref, sdk.GameFileAction{Action: sdk.GameFileDownload, Files: []string{"/config/game.cfg"}})),
			"GameBackups":        returned(p.GameBackups(ctx, ref)),
			"GameBackupAction":   returned(p.GameBackupAction(ctx, ref, sdk.GameBackupAction{Action: sdk.GameBackupRestore, ID: "backup-1"})),
			"GameDatabases":      returned(p.GameDatabases(ctx, ref)),
			"GameDatabaseAction": returned(p.GameDatabaseAction(ctx, ref, sdk.GameDatabaseAction{Action: sdk.GameDatabaseRotate, ID: "database-5"})),

			"GameSchedules":        returned(p.GameSchedules(ctx, ref)),
			"GameScheduleAction":   returned(p.GameScheduleAction(ctx, ref, sdk.GameScheduleAction{Action: sdk.GameActionExecute, ID: "schedule-1"})),
			"GameTaskAction":       returned(p.GameTaskAction(ctx, ref, sdk.GameTaskAction{Action: sdk.GameActionDelete, ScheduleID: "schedule-1", ID: "task-2"})),
			"GameAllocations":      returned(p.GameAllocations(ctx, ref)),
			"GameAllocationAction": returned(p.GameAllocationAction(ctx, ref, sdk.GameAllocationAction{Action: sdk.GameAllocationPrimary, ID: "address-9"})),
			"GameUsers":            returned(p.GameUsers(ctx, ref)),
			"GameUserAction":       returned(p.GameUserAction(ctx, ref, sdk.GameUserAction{Action: sdk.GameActionDelete, ID: "user-4"})),
		}
	})
}
