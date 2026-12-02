package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"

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

func TestNotifierServedByMain(t *testing.T) {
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
		Plugins:          goplugin.PluginSet{sdk.NotifierPluginName: &sdk.NotifierPlugin{}},
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
	})
	defer host.Kill()
	rpc, err := host.Client()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := rpc.Dispense(sdk.NotifierPluginName)
	if err != nil {
		t.Fatal(err)
	}
	got, err := provider.(sdk.Notifier).Send(ctx, sdk.SendInput{
		TenantID: "storefront", Channel: sdk.ChannelEmail, To: "customer@example.test", Body: "Invoice ready",
	})
	if err != nil || got.Status != sdk.SendFailed || got.ProviderID != "" || !strings.Contains(got.FailureReason, "not implemented") {
		t.Fatalf("send returned %+v, err %v", got, err)
	}
}

func TestNotifierSimulationPerCall(t *testing.T) {
	notifier := &exampleNotifier{}
	ctx := t.Context()
	info, err := notifier.Describe(ctx)
	if err != nil || info.Name != "example" || info.Maturity != sdk.MaturityDev || !slices.Equal(info.Channels, []string{sdk.ChannelEmail}) {
		t.Fatalf("notifier description = %+v, err %v", info, err)
	}
	i := slices.IndexFunc(info.ConfigFields, func(f sdk.ConfigField) bool { return f.Key == "simulate" })
	if i < 0 || info.ConfigFields[i].Type != "select" {
		t.Fatalf("simulation setting = %+v", info.ConfigFields)
	}
	options := info.ConfigFields[i].Options
	if !slices.ContainsFunc(options, func(o sdk.ConfigOption) bool { return o.Value == "" }) ||
		!slices.ContainsFunc(options, func(o sdk.ConfigOption) bool { return o.Value == "error" }) {
		t.Fatalf("simulation options = %+v", options)
	}

	for _, tc := range []struct {
		tenant, channel string
		config          map[string]string
		rejection       string
	}{
		{"transport-tenant", sdk.ChannelEmail, map[string]string{"simulate": "error"}, ""},
		{"default-tenant", sdk.ChannelEmail, nil, "not implemented"},
		{"default-tenant", sdk.ChannelSMS, map[string]string{"simulate": "error"}, "email only"},
		{"transport-tenant", sdk.ChannelEmail, map[string]string{"simulate": "unknown"}, "Unknown simulated outcome"},
	} {
		input := sdk.SendInput{TenantID: tc.tenant, Channel: tc.channel, To: "customer@example.test", Config: tc.config}
		got, err := notifier.Send(ctx, input)
		if tc.rejection == "" {
			if err == nil || got != (sdk.SendResult{}) {
				t.Errorf("simulated outage returned %+v, err %v", got, err)
			}
		} else if err != nil || got.Status != sdk.SendFailed || got.ProviderID != "" || !strings.Contains(got.FailureReason, tc.rejection) {
			t.Errorf("%s/%s returned %+v, err %v", tc.tenant, tc.channel, got, err)
		}
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got, err := notifier.Send(canceled, sdk.SendInput{Channel: sdk.ChannelEmail}); !errors.Is(err, context.Canceled) || got != (sdk.SendResult{}) {
		t.Fatalf("canceled send returned %+v, err %v", got, err)
	}
}
