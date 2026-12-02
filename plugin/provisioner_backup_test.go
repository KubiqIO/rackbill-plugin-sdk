package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type guestBackupProvisioner struct {
	Provisioner
	created  ServiceBackupInput
	restored ServiceRestoreInput
	err      error
}

func (p *guestBackupProvisioner) BackupService(_ context.Context, in ServiceBackupInput) (BackupOperation, error) {
	p.created = in
	return BackupOperation{Status: BackupPending, JobRef: "west/job/25", ProgressPct: 4}, p.err
}

func (*guestBackupProvisioner) BackupJob(_ context.Context, tenantID string, config map[string]string, jobRef string) (BackupOperation, error) {
	if tenantID != "company-a" || config["cluster"] != "west" || jobRef != "west/job/25" {
		return BackupOperation{}, status.Error(codes.NotFound, "no matching backup job")
	}
	return BackupOperation{Status: BackupSucceeded, SnapshotID: "vm/108/2211000000", SizeBytes: 15 << 30, ProgressPct: 100}, nil
}

func (p *guestBackupProvisioner) RestoreService(_ context.Context, in ServiceRestoreInput) (BackupOperation, error) {
	p.restored = in
	return BackupOperation{Status: BackupFailed, FailureReason: "guest is running"}, p.err
}

func TestProvisionerGuestBackupAndRestore(t *testing.T) {
	provider := &guestBackupProvisioner{}
	client := pluginTestClient[BackupCapable](t, &ProvisionerPlugin{Impl: provider}, &ProvisionerPlugin{})
	ctx := t.Context()
	create := ServiceBackupInput{
		TenantID: "company-a", ServiceID: "service-44", ExternalRef: "west/guest/108",
		Config: map[string]string{"cluster": "west"}, Options: map[string]string{"compression": "fast"},
		Target: BackupTarget{TargetRef: "cold-store", Namespace: "customers/44", Options: map[string]string{"pool": "archive"}},
		Label:  SnapshotManual,
	}
	job, err := client.BackupService(ctx, create)
	if err != nil || !reflect.DeepEqual(provider.created, create) || job != (BackupOperation{Status: BackupPending, JobRef: "west/job/25", ProgressPct: 4}) {
		t.Fatalf("BackupService received %+v, returned %+v, err %v", provider.created, job, err)
	}
	snapshot, err := client.BackupJob(ctx, create.TenantID, create.Config, job.JobRef)
	want := BackupOperation{Status: BackupSucceeded, SnapshotID: "vm/108/2211000000", SizeBytes: 15 << 30, ProgressPct: 100}
	if err != nil || snapshot != want {
		t.Fatalf("BackupJob returned %+v, want %+v, err %v", snapshot, want, err)
	}
	if _, err := client.BackupJob(ctx, "company-b", create.Config, job.JobRef); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown tenant's job returned %v", err)
	}
	restore := ServiceRestoreInput{
		TenantID: create.TenantID, ServiceID: create.ServiceID, ExternalRef: create.ExternalRef, Config: create.Config,
		Target: create.Target, SnapshotID: snapshot.SnapshotID, Options: map[string]string{"restore": "in-place"},
	}
	result, err := client.RestoreService(ctx, restore)
	if err != nil || !reflect.DeepEqual(provider.restored, restore) || result != (BackupOperation{Status: BackupFailed, FailureReason: "guest is running"}) {
		t.Fatalf("RestoreService received %+v, returned %+v, err %v", provider.restored, result, err)
	}
	provider.err = status.Error(codes.DeadlineExceeded, "hypervisor timed out")
	if job, err := client.BackupService(ctx, create); status.Code(err) != codes.DeadlineExceeded || job != (BackupOperation{}) {
		t.Fatalf("timed out backup returned %+v, err %v", job, err)
	}
	if result, err := client.RestoreService(ctx, restore); status.Code(err) != codes.DeadlineExceeded || result != (BackupOperation{}) {
		t.Fatalf("timed out restore returned %+v, err %v", result, err)
	}
}
