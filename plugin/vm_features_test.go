package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type vmFeatureProvider struct {
	Provisioner
	t    *testing.T
	info ProvisionerInfo
	err  error
}

func (p *vmFeatureProvider) Describe(context.Context) (ProvisionerInfo, error) {
	return p.info, nil
}

func vmFeatureRef() VMRef {
	return VMRef{TenantID: "hosting-co", ServiceID: "service-37", ExternalRef: "guest-84",
		Config: map[string]string{"location": "west", "plan": "managed"}}
}

func (p *vmFeatureProvider) checkRef(ref VMRef) {
	p.t.Helper()
	if want := vmFeatureRef(); !reflect.DeepEqual(ref, want) {
		p.t.Errorf("provider received VM reference %+v, want %+v", ref, want)
	}
}

type vmBackupProvider struct {
	vmFeatureProvider
	inventory      VMBackups
	action, target string
}

func (p *vmBackupProvider) VMBackups(_ context.Context, ref VMRef) (VMBackups, error) {
	p.checkRef(ref)
	return p.inventory, p.err
}

func (p *vmBackupProvider) VMBackupAction(_ context.Context, ref VMRef, action, backupID string) error {
	p.checkRef(ref)
	p.action, p.target = action, backupID
	return p.err
}

func TestVMProviderBackupScheduleAndRestoreRoundTrip(t *testing.T) {
	ready := VMBackup{ID: "snap-81", Status: VMBackupReady, Kind: VMBackupScheduled, Type: "incremental",
		SizeBytes: 17<<30 + 731, CreatedUnix: 2_200_000_017, Restorable: true, Note: "Nightly – Zürich"}
	pending := VMBackup{ID: "snap-92", Status: VMBackupPending, Kind: VMBackupManual, Type: "full",
		CreatedUnix: 2_200_001_500, Note: "Before upgrade"}
	p := &vmBackupProvider{
		vmFeatureProvider: vmFeatureProvider{t: t, info: ProvisionerInfo{SupportsVM: true, SupportsProviderBackups: true}},
		inventory: VMBackups{Offered: true, Limit: 6, ScheduleEnabled: true, CanSchedule: true,
			Schedule: "02:30 UTC daily", NextUnix: 2_200_086_417, Backups: []VMBackup{pending, ready}},
	}
	provisioner := ProvisionerClient(dialProvisionerRPC(t, p))
	ctx, ref := t.Context(), vmFeatureRef()
	if info, err := provisioner.Describe(ctx); err != nil || !info.SupportsProviderBackups || info.SupportsBackup {
		t.Fatalf("provider and repository backup capabilities = %+v, err %v", info, err)
	}
	client := provisioner.(VMBackupper)
	got, err := client.VMBackups(ctx, ref)
	if err != nil || !reflect.DeepEqual(got, p.inventory) {
		t.Fatalf("backup inventory = %+v, want %+v, err %v", got, p.inventory, err)
	}
	if err := client.VMBackupAction(ctx, ref, VMBackupRestore, ready.ID); err != nil || p.action != VMBackupRestore || p.target != ready.ID {
		t.Fatalf("restore requested %q %q, err %v", p.action, p.target, err)
	}
	if err := client.VMBackupAction(ctx, ref, VMBackupScheduleOn, ""); err != nil || p.action != VMBackupScheduleOn || p.target != "" {
		t.Fatalf("schedule requested %q %q, err %v", p.action, p.target, err)
	}

	p.err = Refused("This backup is still running.")
	err = client.VMBackupAction(ctx, ref, VMBackupRestore, pending.ID)
	if reason, ok := IsRefused(err); !ok || reason != "This backup is still running." || p.target != pending.ID {
		t.Fatalf("pending restore requested %q, err %v", p.target, err)
	}
	p.err = status.Error(codes.Unavailable, "backup inventory is offline")
	got, err = client.VMBackups(ctx, ref)
	if _, refused := IsRefused(err); refused || status.Code(err) != codes.Unavailable || len(got.Backups) != 0 {
		t.Fatalf("unavailable backup inventory returned %+v, err %v", got, err)
	}
}

type vmNetworkProvider struct {
	vmFeatureProvider
	inventory VMPrivateNetworks
	change    VMPrivateNetworkChange
}

func (p *vmNetworkProvider) VMPrivateNetworks(_ context.Context, ref VMRef) (VMPrivateNetworks, error) {
	p.checkRef(ref)
	return p.inventory, p.err
}

func (p *vmNetworkProvider) VMPrivateNetworkAction(_ context.Context, ref VMRef, change VMPrivateNetworkChange) error {
	p.checkRef(ref)
	p.change = change
	return p.err
}

func TestVMPrivateNetworkMembershipRoundTrip(t *testing.T) {
	p := &vmNetworkProvider{
		vmFeatureProvider: vmFeatureProvider{t: t, info: ProvisionerInfo{SupportsVM: true, SupportsPrivateNetworks: true}},
		inventory: VMPrivateNetworks{Offered: true, CanCreate: true, Networks: []VMPrivateNetwork{
			{ID: "net-9", Name: "Reporting", CIDR: "10.28.0.0/24", ServerCount: 3},
			{ID: "net-73", Name: "Atelier", CIDR: "192.168.9.0/26", ServerCount: 1, Attached: true, Address: "192.168.9.14"},
		}},
	}
	provisioner := ProvisionerClient(dialProvisionerRPC(t, p))
	ctx, ref := t.Context(), vmFeatureRef()
	if info, err := provisioner.Describe(ctx); err != nil || !info.SupportsPrivateNetworks || info.SupportsProviderBackups {
		t.Fatalf("network capabilities = %+v, err %v", info, err)
	}
	client := provisioner.(VMPrivateNetworker)
	got, err := client.VMPrivateNetworks(ctx, ref)
	if err != nil || !reflect.DeepEqual(got, p.inventory) {
		t.Fatalf("network inventory = %+v, want %+v, err %v", got, p.inventory, err)
	}
	for _, change := range []VMPrivateNetworkChange{
		{Action: PrivateNetworkAttach, NetworkID: got.Networks[0].ID},
		{Action: PrivateNetworkCreate, Name: "Équipe de nuit", CIDR: "172.20.64.0/23"},
	} {
		if err := client.VMPrivateNetworkAction(ctx, ref, change); err != nil || p.change != change {
			t.Fatalf("network change = %+v, want %+v, err %v", p.change, change, err)
		}
	}

	// The provider implements networking, but can close it for this product.
	p.inventory.CanCreate = false
	got, err = client.VMPrivateNetworks(ctx, ref)
	if err != nil || !reflect.DeepEqual(got, p.inventory) {
		t.Fatalf("existing networks after creation is disabled = %+v, err %v", got, err)
	}
	p.inventory = VMPrivateNetworks{}
	got, err = client.VMPrivateNetworks(ctx, ref)
	if err != nil || got.Offered || got.CanCreate || len(got.Networks) != 0 {
		t.Fatalf("closed product returned networks %+v, err %v", got, err)
	}
	p.err = Refused("Private networking is unavailable on this plan.")
	err = client.VMPrivateNetworkAction(ctx, ref, VMPrivateNetworkChange{Action: PrivateNetworkAttach, NetworkID: "net-9"})
	if reason, ok := IsRefused(err); !ok || reason != "Private networking is unavailable on this plan." {
		t.Fatalf("changing a network on the closed plan returned %v", err)
	}
	got, err = client.VMPrivateNetworks(ctx, ref)
	if reason, ok := IsRefused(err); !ok || reason != "Private networking is unavailable on this plan." || !reflect.DeepEqual(got, VMPrivateNetworks{}) {
		t.Fatalf("refused network inventory = %+v, err %v", got, err)
	}
}

type vmBootProvider struct {
	vmFeatureProvider
	state VMBootState
}

func (p *vmBootProvider) VMBootMode(_ context.Context, ref VMRef) (VMBootState, error) {
	p.checkRef(ref)
	return p.state, p.err
}

func (p *vmBootProvider) VMSetBootMode(_ context.Context, ref VMRef, mode, isoID string) error {
	p.checkRef(ref)
	if p.err == nil {
		p.state.Mode, p.state.ISOID = mode, isoID
	}
	return p.err
}

type vmISOProvider struct {
	vmBootProvider
	change VMISOChange
}

func (p *vmISOProvider) VMISOAction(_ context.Context, ref VMRef, change VMISOChange) error {
	p.checkRef(ref)
	p.change = change
	return p.err
}

func TestVMBootMediaSelectionAndOwnershipRoundTrip(t *testing.T) {
	shared := VMISOImage{ID: "catalog-12", Name: "Installer", SizeBytes: 5<<30 + 129}
	own := VMISOImage{ID: "image-92", Name: "Installation été", SizeBytes: 9<<30 + 777, Own: true}
	initial := VMBootState{Offered: true, Mode: VMBootDisk, ISOs: []VMISOImage{shared, own}, CanAddISO: true, ISOLimit: 4}
	p := &vmISOProvider{vmBootProvider: vmBootProvider{
		vmFeatureProvider: vmFeatureProvider{t: t, info: ProvisionerInfo{SupportsVM: true, SupportsBootModes: true, SupportsISOImages: true}},
		state:             initial,
	}}
	provisioner := ProvisionerClient(dialProvisionerRPC(t, p))
	boot, images := provisioner.(VMBootModer), provisioner.(VMISOManager)
	ctx, ref := t.Context(), vmFeatureRef()
	if info, err := provisioner.Describe(ctx); err != nil || !info.SupportsBootModes || !info.SupportsISOImages {
		t.Fatalf("boot and ISO capabilities = %+v, err %v", info, err)
	}
	if err := boot.VMSetBootMode(ctx, ref, VMBootISO, own.ID); err != nil {
		t.Fatal(err)
	}
	want := initial
	want.Mode, want.ISOID = VMBootISO, own.ID
	got, err := boot.VMBootMode(ctx, ref)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("selected boot media = %+v, want %+v, err %v", got, want, err)
	}
	add := VMISOChange{Action: VMISOAdd, Name: "Diagnostics (2026.3)", URL: "https://images.example.test/guest/diagnostics-2026.3.iso"}
	if err := images.VMISOAction(ctx, ref, add); err != nil || p.change != add {
		t.Fatalf("add image = %+v, want %+v, err %v", p.change, add, err)
	}
	p.err = Refused("Eject the mounted image first.")
	remove := VMISOChange{Action: VMISODelete, ISOID: own.ID}
	err = images.VMISOAction(ctx, ref, remove)
	if reason, ok := IsRefused(err); !ok || reason != "Eject the mounted image first." || p.change != remove {
		t.Fatalf("delete mounted image = %+v, err %v", p.change, err)
	}
	p.err = nil
	if err := boot.VMSetBootMode(ctx, ref, VMBootDisk, ""); err != nil {
		t.Fatal(err)
	}
	got, err = boot.VMBootMode(ctx, ref)
	if err != nil || got.Mode != VMBootDisk || got.ISOID != "" {
		t.Fatalf("ejecting the image returned boot state %+v, err %v", got, err)
	}
	p.err = Refused("The guest must be stopped.")
	err = boot.VMSetBootMode(ctx, ref, VMBootRescue, "")
	if reason, ok := IsRefused(err); !ok || reason != "The guest must be stopped." || p.state.Mode != VMBootDisk {
		t.Fatalf("refused rescue boot left mode %q, err %v", p.state.Mode, err)
	}
	p.err = status.Error(codes.Unavailable, "boot settings are offline")
	got, err = boot.VMBootMode(ctx, ref)
	if _, refused := IsRefused(err); refused || status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, VMBootState{}) {
		t.Fatalf("unavailable boot settings = %+v, err %v", got, err)
	}
}

func TestVMBootOnlyProviderRoundTrip(t *testing.T) {
	shared := VMISOImage{ID: "catalog-12", Name: "Installer", SizeBytes: 5<<30 + 129}
	readonly := &vmBootProvider{
		vmFeatureProvider: vmFeatureProvider{t: t, info: ProvisionerInfo{SupportsVM: true, SupportsBootModes: true}},
		state:             VMBootState{Offered: true, Mode: VMBootDisk, ISOs: []VMISOImage{shared}},
	}
	provisioner := ProvisionerClient(dialProvisionerRPC(t, readonly))
	ctx, ref := t.Context(), vmFeatureRef()
	info, err := provisioner.Describe(ctx)
	if err != nil || !info.SupportsBootModes || info.SupportsISOImages || info.SupportsProviderBackups || info.SupportsPrivateNetworks {
		t.Fatalf("shared-media capabilities = %+v, err %v", info, err)
	}
	got, err := provisioner.(VMBootModer).VMBootMode(ctx, ref)
	if err != nil || !reflect.DeepEqual(got, readonly.state) {
		t.Fatalf("shared boot media = %+v, err %v", got, err)
	}
	checkUnimplemented := func(operation string, err error) {
		t.Helper()
		if _, refused := IsRefused(err); refused || status.Code(err) != codes.Unimplemented {
			t.Errorf("%s on a boot-only provider returned %v", operation, err)
		}
	}
	err = provisioner.(VMISOManager).VMISOAction(ctx, ref, VMISOChange{Action: VMISOAdd, Name: "Installer", URL: "https://images.example.test/install.iso"})
	checkUnimplemented("ISO upload", err)
	_, err = provisioner.(VMBackupper).VMBackups(ctx, ref)
	checkUnimplemented("backup inventory", err)
	_, err = provisioner.(VMPrivateNetworker).VMPrivateNetworks(ctx, ref)
	checkUnimplemented("network inventory", err)
	checkUnimplemented("network attachment", provisioner.(VMPrivateNetworker).VMPrivateNetworkAction(ctx, ref, VMPrivateNetworkChange{
		Action: PrivateNetworkAttach, NetworkID: "net-9",
	}))
	checkUnimplemented("backup restore", provisioner.(VMBackupper).VMBackupAction(ctx, ref, VMBackupRestore, "snap-81"))
}
