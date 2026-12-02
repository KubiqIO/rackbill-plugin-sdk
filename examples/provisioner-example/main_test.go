package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	sdk "rackbill.com/sdk/plugin"
)

func TestMain(m *testing.M) {
	// When launched by a plugin host, run the example's actual entry point.
	if len(os.Args) == 1 && os.Getenv(sdk.Handshake.MagicCookieKey) == sdk.Handshake.MagicCookieValue {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestProvisionerServedByMain(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe)
	cmd.Dir = t.TempDir()
	host := goplugin.NewClient(&goplugin.ClientConfig{
		Cmd: cmd, HandshakeConfig: sdk.Handshake, AutoMTLS: true,
		Plugins:          goplugin.PluginSet{sdk.ProvisionerPluginName: &sdk.ProvisionerPlugin{}},
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
	})
	defer host.Kill()
	rpc, err := host.Client()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := rpc.Dispense(sdk.ProvisionerPluginName)
	if err != nil {
		t.Fatal(err)
	}
	got, err := provider.(sdk.Provisioner).Provision(ctx, sdk.ProvisionInput{
		TenantID: "storefront", ServiceID: "service-14", Config: map[string]string{"plan": "small"},
	})
	if status.Code(err) != codes.Unimplemented || !strings.Contains(err.Error(), "this example") ||
		!reflect.DeepEqual(got, sdk.ProvisionResult{}) {
		t.Fatalf("provision returned %+v, err %v", got, err)
	}
}

func TestScaffoldAdvertisesOnlyImplementedCapabilities(t *testing.T) {
	info, err := (exampleProvisioner{}).Describe(t.Context())
	if err != nil || info.Name != "example" || info.Maturity != sdk.MaturityDev {
		t.Fatalf("example provisioner = %+v, err %v", info, err)
	}
	// The scaffold implements the optional Go interfaces as teaching stubs.
	value := reflect.ValueOf(info)
	for i := range value.NumField() {
		name := value.Type().Field(i).Name
		if strings.HasPrefix(name, "Supports") && !value.Field(i).IsZero() {
			t.Errorf("scaffold advertises %s", name)
		}
	}
	fields := make(map[string]sdk.ConfigField)
	for _, field := range info.ConfigFields {
		fields[field.Key] = field
		if field.DynamicOptions {
			t.Errorf("field %q offers option enumeration", field.Key)
		}
	}
	endpoint, token := fields["api_url"], fields["api_token"]
	if endpoint.Scope != sdk.ScopeNode || !endpoint.Destination || token.Scope != sdk.ScopeNode || token.Type != "secret" {
		t.Errorf("node endpoint = %+v, credential = %+v", endpoint, token)
	}
	if fields["project"].Scope != sdk.ScopeTenant || fields["plan"].Scope != sdk.ScopeProduct {
		t.Errorf("project and plan scopes = %q, %q", fields["project"].Scope, fields["plan"].Scope)
	}
}

func TestScaffoldOperationsReturnNoResourceOrConsole(t *testing.T) {
	provisioner := exampleProvisioner{}
	ctx := t.Context()
	order := sdk.ProvisionInput{TenantID: "tenant-2", ServiceID: "service-19", Config: map[string]string{"plan": "small"}}
	if got, err := provisioner.Provision(ctx, order); status.Code(err) != codes.Unimplemented || !reflect.DeepEqual(got, sdk.ProvisionResult{}) {
		t.Fatalf("provision returned %+v, err %v", got, err)
	}
	vm := sdk.VMRef{TenantID: order.TenantID, ServiceID: order.ServiceID, ExternalRef: "vm-8"}
	if ticket, err := provisioner.VMConsole(ctx, vm); status.Code(err) != codes.Unimplemented || !reflect.DeepEqual(ticket, sdk.VMConsole{}) {
		t.Fatalf("console returned %+v, err %v", ticket, err)
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	service := sdk.ServiceActionInput{TenantID: vm.TenantID, ServiceID: vm.ServiceID, ExternalRef: vm.ExternalRef}
	if got, err := provisioner.Terminate(canceled, service); !errors.Is(err, context.Canceled) || got != (sdk.ServiceActionResult{}) {
		t.Fatalf("canceled termination returned %+v, err %v", got, err)
	}
	if err := provisioner.GameCommand(canceled, sdk.GameRef{TenantID: order.TenantID, ServiceID: order.ServiceID}, "save"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled game command returned %v", err)
	}
}
