package plugin

import (
	"context"
	"reflect"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type nodeProvisioner struct {
	Provisioner
	info      ProvisionerInfo
	nodes     map[string]NodeCapacity
	templates []ConfigOption
}

func (p *nodeProvisioner) Describe(context.Context) (ProvisionerInfo, error) { return p.info, nil }

func (p *nodeProvisioner) NodeCapacity(_ context.Context, tenantID string, config map[string]string) (NodeCapacity, error) {
	node, ok := p.nodes[config["node"]]
	if tenantID != "company-a" || !ok {
		return NodeCapacity{}, status.Error(codes.NotFound, "unknown node")
	}
	return node, nil
}

func (p *nodeProvisioner) ListConfigOptions(_ context.Context, tenantID, key string, config map[string]string) ([]ConfigOption, error) {
	if tenantID != "company-a" || key != "template" || config["node"] != "west" {
		return nil, status.Error(codes.InvalidArgument, "unknown template catalog")
	}
	return p.templates, nil
}

func TestProvisionerNodeInventory(t *testing.T) {
	provider := &nodeProvisioner{
		info: ProvisionerInfo{
			Name: "hypervisor", SupportsCapacity: true, NodeDescription: "One hypervisor node",
			ConfigFields: []ConfigField{
				{Key: "node", Type: "text", Required: true, Scope: ScopeNode, Destination: true},
				{Key: "template", Type: "select", DynamicOptions: true, OptionsDependOn: []string{"node"}},
			},
		},
		nodes: map[string]NodeCapacity{
			"west": {
				CPUCores: 32, MemTotalBytes: 128 << 30, DiskTotalBytes: 2 << 40,
				ForeignCPUCores: 6, ForeignMemBytes: 17 << 30, ForeignDiskBytes: 141 << 30,
				GuestCount: 8, Details: map[string]string{"storage": "local"}, Advisory: true,
				Usage: &NodeUsage{CPUPercent: 14.5, MemUsedBytes: 25 << 30, DiskUsedBytes: 205 << 30},
			},
			// A node without telemetry differs from one reporting zero load.
			"unmetered": {CPUCores: 8},
			"idle":      {CPUCores: 8, Usage: &NodeUsage{}},
		},
		templates: []ConfigOption{
			{Value: "102", Label: "Debian", Description: "Standard image"},
			{Value: "87", Label: "Legacy" + HiddenChoiceSuffix},
		},
	}
	client := pluginTestClient[Provisioner](t, &ProvisionerPlugin{Impl: provider}, &ProvisionerPlugin{})
	ctx := t.Context()
	info, err := client.Describe(ctx)
	if err != nil || !reflect.DeepEqual(info, provider.info) || !info.PlacesOnNodes() || info.HasTenantSettings() {
		t.Fatalf("node provisioner description = %+v, err %v", info, err)
	}
	capacity := client.(CapacityReporter)
	for node, want := range provider.nodes {
		got, err := capacity.NodeCapacity(ctx, "company-a", map[string]string{"node": node})
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("capacity for %s = %+v, want %+v, err %v", node, got, want, err)
		}
	}
	if _, err := capacity.NodeCapacity(ctx, "company-b", map[string]string{"node": "west"}); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown tenant's capacity returned %v", err)
	}

	lister := client.(ConfigOptionLister)
	got, err := lister.ListConfigOptions(ctx, "company-a", "template", map[string]string{"node": "west"})
	if err != nil || !reflect.DeepEqual(got, provider.templates) {
		t.Fatalf("template options = %+v, err %v", got, err)
	}
	if _, err := lister.ListConfigOptions(ctx, "company-a", "template", nil); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("missing node returned %v", err)
	}
}

func TestProvisionerWithoutOptionalCapabilities(t *testing.T) {
	client := pluginTestClient[Provisioner](t, &ProvisionerPlugin{Impl: testProvisioner{}}, &ProvisionerPlugin{})
	ctx := t.Context()
	if _, err := client.(ServiceRenewer).RenewService(ctx, ServiceRenewInput{}); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported renewal returned %v", err)
	}
	if _, err := client.(CapacityReporter).NodeCapacity(ctx, "company-a", nil); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported capacity returned %v", err)
	}
	if _, err := client.(ConfigOptionLister).ListConfigOptions(ctx, "company-a", "template", nil); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported option enumeration returned %v", err)
	}
	backup := client.(BackupCapable)
	if _, err := backup.BackupService(ctx, ServiceBackupInput{}); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported guest backup returned %v", err)
	}
	if _, err := backup.RestoreService(ctx, ServiceRestoreInput{}); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported guest restore returned %v", err)
	}
	if _, err := backup.BackupJob(ctx, "company-a", nil, "job/25"); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported backup poll returned %v", err)
	}
	panel := client.(PanelAccess)
	if _, err := panel.PanelLoginURL(ctx, PanelRef{}, "192.0.2.1"); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported panel login returned %v", err)
	}
	if _, err := panel.PanelUsage(ctx, PanelRef{}); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported panel usage returned %v", err)
	}
	boot := client.(VMBootModer)
	if _, err := boot.VMBootMode(ctx, vmFeatureRef()); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported boot settings returned %v", err)
	}
	if err := boot.VMSetBootMode(ctx, vmFeatureRef(), VMBootRescue, ""); status.Code(err) != codes.Unimplemented {
		t.Errorf("unsupported rescue boot returned %v", err)
	}
}
