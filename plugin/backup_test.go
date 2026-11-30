package plugin

import (
	"context"
	"maps"
	"net"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func dialBackup(t *testing.T, provider BackupProvider) BackupProvider {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	if err := (&BackupPlugin{Impl: provider}).GRPCServer(nil, server); err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///buf", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	raw, err := (&BackupPlugin{}).GRPCClient(t.Context(), nil, conn)
	if err != nil {
		t.Fatal(err)
	}
	return raw.(BackupProvider)
}

type snapshotRepository struct {
	BackupProvider
	target   BackupTarget
	prepared PrepareTargetInput
	created  CreateSnapshotInput
	restored RestoreSnapshotInput
	released ReleaseTargetInput
}

func (*snapshotRepository) Describe(context.Context) (BackupProviderInfo, error) {
	return BackupProviderInfo{SupportsDirectBackup: true, SupportsRestore: true}, nil
}

func (r *snapshotRepository) PrepareTarget(_ context.Context, in PrepareTargetInput) (PrepareTargetResult, error) {
	r.prepared = in
	return PrepareTargetResult{Status: BackupSucceeded, Target: r.target}, nil
}

func (r *snapshotRepository) CreateSnapshot(_ context.Context, in CreateSnapshotInput) (BackupOperation, error) {
	r.created = in
	return BackupOperation{Status: BackupPending, JobRef: "jobs/47", ProgressPct: 12}, nil
}

func (r *snapshotRepository) GetJob(_ context.Context, tenantID string, config map[string]string, jobRef string) (BackupOperation, error) {
	if tenantID != r.prepared.TenantID || !maps.Equal(config, r.prepared.Config) || jobRef != "jobs/47" {
		return BackupOperation{}, status.Error(codes.NotFound, "backup job unavailable")
	}
	return BackupOperation{Status: BackupSucceeded, SnapshotID: "snap/81", SizeBytes: 7 << 30, ProgressPct: 100}, nil
}

func (r *snapshotRepository) RestoreSnapshot(_ context.Context, in RestoreSnapshotInput) (BackupOperation, error) {
	r.restored = in
	return BackupOperation{Status: BackupFailed, FailureReason: "guest is running"}, nil
}

func (r *snapshotRepository) ReleaseTarget(_ context.Context, in ReleaseTargetInput) (BackupResult, error) {
	r.released = in
	return BackupResult{Status: BackupSucceeded}, nil
}

func TestBackupTargetAndSnapshotJobRoundTrip(t *testing.T) {
	repo := &snapshotRepository{target: BackupTarget{
		TargetRef: "datastore-3", Namespace: "guests/vm-102", Options: map[string]string{"pool": "cold"},
	}}
	client := dialBackup(t, repo)
	ctx := t.Context()
	if info, err := client.Describe(ctx); err != nil || !info.SupportsDirectBackup || !info.SupportsRestore {
		t.Fatalf("direct backup and restore capabilities = %+v, err %v", info, err)
	}
	prep := PrepareTargetInput{
		TenantID: "company-a", ServiceID: "service-9", ExternalRef: "vm-102",
		Config: map[string]string{"repository": "east"}, QuotaBytes: 64 << 30, QuotaSnapshots: 7,
	}
	prepared, err := client.PrepareTarget(ctx, prep)
	wantTarget := PrepareTargetResult{Status: BackupSucceeded, Target: repo.target}
	if err != nil || !reflect.DeepEqual(repo.prepared, prep) || !reflect.DeepEqual(prepared, wantTarget) {
		t.Fatalf("prepare received %+v, returned %+v, err %v", repo.prepared, prepared, err)
	}
	create := CreateSnapshotInput{
		TenantID: prep.TenantID, ServiceID: prep.ServiceID, ExternalRef: prep.ExternalRef, Config: prep.Config,
		Target: prepared.Target, Label: SnapshotScheduled, Options: map[string]string{"compression": "fast"},
	}
	started, err := client.CreateSnapshot(ctx, create)
	wantStarted := BackupOperation{Status: BackupPending, JobRef: "jobs/47", ProgressPct: 12}
	if err != nil || !reflect.DeepEqual(repo.created, create) || started != wantStarted {
		t.Fatalf("create received %+v, returned %+v, err %v", repo.created, started, err)
	}
	complete, err := client.GetJob(ctx, prep.TenantID, prep.Config, started.JobRef)
	wantComplete := BackupOperation{Status: BackupSucceeded, SnapshotID: "snap/81", SizeBytes: 7 << 30, ProgressPct: 100}
	if err != nil || complete != wantComplete {
		t.Fatalf("completed backup = %+v, err %v", complete, err)
	}
	if _, err := client.GetJob(ctx, prep.TenantID, prep.Config, "jobs/missing"); status.Code(err) != codes.NotFound {
		t.Fatalf("missing job returned %v", err)
	}

	restore := RestoreSnapshotInput{
		TenantID: prep.TenantID, ServiceID: prep.ServiceID, ExternalRef: prep.ExternalRef, Config: prep.Config,
		Target: prepared.Target, SnapshotID: complete.SnapshotID, Options: map[string]string{"mode": "overwrite"},
	}
	restored, err := client.RestoreSnapshot(ctx, restore)
	wantFailure := BackupOperation{Status: BackupFailed, FailureReason: "guest is running"}
	if err != nil || !reflect.DeepEqual(repo.restored, restore) || restored != wantFailure {
		t.Fatalf("restore received %+v, returned %+v, err %v", repo.restored, restored, err)
	}
	for _, purge := range []bool{false, true} {
		release := ReleaseTargetInput{TenantID: prep.TenantID, ServiceID: prep.ServiceID, Config: prep.Config, Target: prepared.Target, Purge: purge}
		result, err := client.ReleaseTarget(ctx, release)
		if err != nil || !reflect.DeepEqual(repo.released, release) || result.Status != BackupSucceeded {
			t.Fatalf("release received %+v, returned %+v, err %v", repo.released, result, err)
		}
	}
}

type inventoryRepository struct {
	BackupProvider
	info      BackupProviderInfo
	config    map[string]string
	target    BackupTarget
	snapshots []Snapshot
}

func (r *inventoryRepository) Describe(context.Context) (BackupProviderInfo, error) {
	return r.info, nil
}

func (r *inventoryRepository) matchesTarget(tenantID string, config map[string]string, target BackupTarget) bool {
	return tenantID == "company-b" && maps.Equal(config, r.config) && reflect.DeepEqual(target, r.target)
}

func (r *inventoryRepository) ListSnapshots(_ context.Context, tenantID string, config map[string]string, target BackupTarget) ([]Snapshot, error) {
	if !r.matchesTarget(tenantID, config, target) {
		return nil, status.Error(codes.NotFound, "unknown location")
	}
	return r.snapshots, nil
}

func (r *inventoryRepository) DeleteSnapshot(_ context.Context, tenantID string, config map[string]string, target BackupTarget, snapshotID string) (BackupResult, error) {
	if !r.matchesTarget(tenantID, config, target) || snapshotID != r.snapshots[0].SnapshotID {
		return BackupResult{}, status.Error(codes.NotFound, "unknown snapshot")
	}
	return BackupResult{Status: BackupFailed, FailureReason: "snapshot is protected"}, nil
}

func (r *inventoryRepository) Usage(_ context.Context, tenantID string, config map[string]string, target BackupTarget) (BackupUsage, error) {
	if tenantID != "company-b" || !maps.Equal(config, r.config) {
		return BackupUsage{}, status.Error(codes.NotFound, "unknown repository")
	}
	if reflect.DeepEqual(target, BackupTarget{}) {
		return BackupUsage{UsedBytes: 51 << 30, SnapshotCount: 19, CapacityBytes: 100 << 30, LogicalBytes: 80 << 30}, nil
	}
	if !reflect.DeepEqual(target, r.target) {
		return BackupUsage{}, status.Error(codes.NotFound, "unknown target")
	}
	return BackupUsage{UsedBytes: 5 << 30, SnapshotCount: 2, CapacityBytes: 12 << 30, LogicalBytes: 9 << 30}, nil
}

func (r *inventoryRepository) SetQuota(_ context.Context, tenantID string, config map[string]string, target BackupTarget, bytes int64, snapshots int) (BackupResult, error) {
	if !r.matchesTarget(tenantID, config, target) || bytes != 32<<30 || snapshots != 11 {
		return BackupResult{}, status.Error(codes.InvalidArgument, "unexpected quota request")
	}
	return BackupResult{Status: BackupSucceeded}, nil
}

func (*inventoryRepository) RestoreSnapshot(context.Context, RestoreSnapshotInput) (BackupOperation, error) {
	return BackupOperation{}, status.Error(codes.Unimplemented, "restore through the provisioner")
}

func TestBackupRepositoryInventoryAndUsageRoundTrip(t *testing.T) {
	repo := &inventoryRepository{
		info: BackupProviderInfo{
			Name: "cold-store", DisplayName: "Archive", Version: "1.2", Maturity: MaturityBeta,
			SupportsQuota: true, Deduplicates: true,
			ConfigFields: []ConfigField{{Key: "repository", Type: "text", Required: true}},
		},
		config: map[string]string{"repository": "archive"},
		target: BackupTarget{
			TargetRef: "datastore-2", Namespace: "group-b", Options: map[string]string{"pool": "archive"},
		},
		snapshots: []Snapshot{
			{SnapshotID: "snapshot/10", CreatedUnix: 2_250_000_000, SizeBytes: 5 << 30, Label: SnapshotManual, Protected: true, Details: map[string]string{"node": "node-5"}},
			{SnapshotID: "snapshot/11", CreatedUnix: 2_250_086_400, SizeBytes: 4 << 30, Label: SnapshotScheduled, Verified: true},
		},
	}
	client := dialBackup(t, repo)
	ctx := t.Context()
	info, err := client.Describe(ctx)
	if err != nil || !reflect.DeepEqual(info, repo.info) {
		t.Fatalf("repository capabilities = %+v, err %v", info, err)
	}
	if _, err := client.RestoreSnapshot(ctx, RestoreSnapshotInput{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("destination-only restore returned %v", err)
	}
	listed, err := client.ListSnapshots(ctx, "company-b", repo.config, repo.target)
	if err != nil || !reflect.DeepEqual(listed, repo.snapshots) {
		t.Fatalf("snapshots = %+v, err %v", listed, err)
	}
	missing := repo.target
	missing.Namespace = "retired-group"
	if _, err := client.ListSnapshots(ctx, "company-b", repo.config, missing); status.Code(err) != codes.NotFound {
		t.Fatalf("missing inventory returned %v", err)
	}
	result, err := client.DeleteSnapshot(ctx, "company-b", repo.config, repo.target, listed[0].SnapshotID)
	if err != nil || result != (BackupResult{Status: BackupFailed, FailureReason: "snapshot is protected"}) {
		t.Fatalf("protected snapshot deletion = %+v, err %v", result, err)
	}
	scoped, err := client.Usage(ctx, "company-b", repo.config, repo.target)
	if err != nil || scoped != (BackupUsage{UsedBytes: 5 << 30, SnapshotCount: 2, CapacityBytes: 12 << 30, LogicalBytes: 9 << 30}) {
		t.Fatalf("target usage = %+v, err %v", scoped, err)
	}
	overall, err := client.Usage(ctx, "company-b", repo.config, BackupTarget{})
	if err != nil || overall != (BackupUsage{UsedBytes: 51 << 30, SnapshotCount: 19, CapacityBytes: 100 << 30, LogicalBytes: 80 << 30}) {
		t.Fatalf("repository usage = %+v, err %v", overall, err)
	}
	if result, err := client.SetQuota(ctx, "company-b", repo.config, repo.target, 32<<30, 11); err != nil || result.Status != BackupSucceeded {
		t.Fatalf("quota = %+v, err %v", result, err)
	}
}
