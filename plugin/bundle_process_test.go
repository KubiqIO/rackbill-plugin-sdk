package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const pluginTestModeEnv = "RACKBILL_SDK_TEST_PLUGIN"

type meteredBundleUsage struct {
	testUsage
	*storageTestProvider
}

// Reuse the test executable as a plugin so ServeBundle sees the real command
// line and can exit or perform the go-plugin handshake as it would in main.
func TestMain(m *testing.M) {
	mode := os.Getenv(pluginTestModeEnv)
	switch mode {
	case "":
		os.Exit(m.Run())
	case "startup-log":
		Log.Info("loading plugin")
		Log.Error("provider unavailable")
		return
	}
	if entry, ok := standalonePlugins[mode]; ok {
		entry.serve()
		return
	}
	content := &testContent{info: ContentInfo{
		Name: "meter-copy", DisplayName: "Meter wording", Version: "2.1.0", Maturity: MaturityStable,
		Packs: []ContentPack{{ID: "meters", DisplayName: "Meters", Locale: "en", Values: map[string]string{"nav.services": "Meters"}}},
	}}
	schema := StorageSchema{Version: 1, Tables: []StorageTable{{
		Name: "checkpoints", Columns: []StorageColumn{{Name: "position", Type: "integer"}},
	}}}
	bundle := Bundle{
		UsageSource:     meteredBundleUsage{testUsage{"meter"}, &storageTestProvider{schema: schema}},
		ContentProvider: content,
	}
	switch mode {
	case "default":
	case "explicit-storage":
		schema.Version = 2
		bundle.Storage = &storageTestProvider{schema: schema}
	case "invalid-content":
		content.err = errors.New("catalog unavailable")
	case "usage-widget", "both-widgets":
		bundle.UsageSource = struct {
			UsageSource
			WidgetProvider
		}{bundle.UsageSource, bundleStatusWidget("collection", "Meter readings received")}
		if mode == "both-widgets" {
			bundle.ContentProvider = struct {
				ContentProvider
				WidgetProvider
			}{content, bundleStatusWidget("translations", "German pack loaded")}
		}
	case "empty":
		bundle = Bundle{}
	default:
		panic("unknown bundle test mode: " + mode)
	}
	ServeBundle(bundle)
}

func testPluginCommand(t *testing.T, name, mode string, args ...string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Args[0] = name
	cmd.Env = append(cmd.Environ(), pluginTestModeEnv+"="+mode, Handshake.MagicCookieKey+"=")
	return cmd
}

func startTestBundle(t *testing.T, binary, mode string) (goplugin.ClientProtocol, func()) {
	t.Helper()
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig: Handshake, Cmd: testPluginCommand(t, binary, mode), SkipHostEnv: true,
		Plugins: goplugin.PluginSet{
			BundlePluginName: &BundlePlugin{}, StoragePluginName: &StoragePlugin{}, WidgetsPluginName: &WidgetPlugin{},
		},
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC}, StartTimeout: 10 * time.Second,
	})
	rpc, err := client.Client()
	if err != nil {
		client.Kill()
		t.Fatal(err)
	}
	return rpc, client.Kill
}

func TestServeBundleInfoFlag(t *testing.T) {
	out, err := testPluginCommand(t, "content-meter", "default", InfoFlag).Output()
	if err != nil {
		t.Fatal(err)
	}
	var got BinaryInfo
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("decode plugin info %q: %v", out, err)
	}
	want := BinaryInfo{
		Schema: 1, Kind: "content", Name: "meter-copy", DisplayName: "Meter wording",
		Version: "2.1.0", Maturity: MaturityStable, Contract: ContractVersion,
		Serves: []ServedKind{
			{Kind: "content", Name: "meter-copy", DisplayName: "Meter wording", Version: "2.1.0", Maturity: MaturityStable},
			{Kind: "usage", Name: "meter", DisplayName: "Usage meter", Maturity: MaturityBeta},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plugin info = %+v, want %+v", got, want)
	}
}

func TestServeBundleRejectsIncompleteInfo(t *testing.T) {
	for _, tc := range []struct{ mode, message string }{
		{"empty", "no implementations"},
		{"invalid-content", "describe content: catalog unavailable"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			out, err := testPluginCommand(t, "usage-meter", tc.mode, InfoFlag).Output()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("expected exit 1, got %v", err)
			}
			if len(out) != 0 || !strings.Contains(string(exit.Stderr), tc.message) {
				t.Fatalf("stdout = %q, stderr = %q", out, exit.Stderr)
			}
		})
	}
}

func TestServeBundleInfoRequiresWritableOutput(t *testing.T) {
	// A catalog builder must see a failed command if the metadata never reached stdout.
	output, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	cmd := testPluginCommand(t, "usage-meter", "default", InfoFlag)
	cmd.Stdout = output
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(stderr.String(), "encode:") {
		t.Fatalf("writing metadata to a read-only stream returned %v, stderr %q", err, &stderr)
	}
}

func TestServeBundleManifestAndStorage(t *testing.T) {
	for _, tc := range []struct {
		name, binary, mode string
		wantVersion        int64
	}{
		{"primary supplies storage", "usage-meter", "default", 1},
		{"explicit storage overrides primary", "usage-meter", "explicit-storage", 2},
		{"only secondary supplies storage", "content-meter", "default", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rpc, stop := startTestBundle(t, tc.binary, tc.mode)
			defer stop()
			manifest, err := rpc.Dispense(BundlePluginName)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			kinds, err := manifest.(BundleDescriber).DescribeBundle(ctx)
			if err != nil || !slices.Equal(kinds, []string{"usage", "content"}) {
				t.Fatalf("DescribeBundle = %v, %v", kinds, err)
			}

			storage, err := rpc.Dispense(StoragePluginName)
			if err != nil {
				t.Fatal(err)
			}
			schema, err := storage.(StorageConnector).DescribeStorage(ctx)
			if tc.wantVersion == 0 {
				if status.Code(err) != codes.Unimplemented {
					t.Fatalf("storage on secondary kind only: expected Unimplemented, got %+v, %v", schema, err)
				}
			} else if err != nil || schema.Version != tc.wantVersion {
				t.Fatalf("expected storage schema v%d, got %+v, %v", tc.wantVersion, schema, err)
			}
		})
	}
}

func bundleStatusWidget(id, detail string) WidgetProvider {
	return &dashboardWidgetProvider{
		catalog: []WidgetDescriptor{{ID: id, Title: id, Shape: WidgetShapeStatus, Scope: WidgetScopeTenant}},
		reply: WidgetDataResult{Status: WidgetOK, Data: WidgetData{
			Statuses: []WidgetStatusItem{{Status: WidgetStatusOK, Detail: detail}},
		}},
	}
}

func TestServeBundleRegistersWidgets(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		widgets []string
	}{
		{"default", nil},
		{"usage-widget", []string{"collection"}},
		{"both-widgets", []string{"collection", "translations"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			rpc, stop := startTestBundle(t, "usage-meter", tc.mode)
			defer stop()
			raw, err := rpc.Dispense(WidgetsPluginName)
			if err != nil {
				t.Fatal(err)
			}
			widgets := raw.(WidgetProvider)
			catalog, err := widgets.DescribeWidgets(t.Context())
			if len(tc.widgets) == 0 {
				if status.Code(err) != codes.Unimplemented {
					t.Fatalf("widget probe = %+v, %v, want Unimplemented", catalog, err)
				}
				return
			}
			if err != nil || len(catalog) != len(tc.widgets) {
				t.Fatalf("widget catalog = %+v, %v", catalog, err)
			}
			details := map[string]string{"collection": "Meter readings received", "translations": "German pack loaded"}
			for i, id := range tc.widgets {
				if catalog[i].ID != id {
					t.Fatalf("widget %d = %q, want %q", i, catalog[i].ID, id)
				}
				data, err := widgets.GetWidgetData(t.Context(), WidgetDataInput{TenantID: "tenant-8", WidgetID: id})
				if err != nil || data.Status != WidgetOK || len(data.Data.Statuses) != 1 || data.Data.Statuses[0].Detail != details[id] {
					t.Fatalf("widget %q returned %+v, %v", id, data, err)
				}
			}
		})
	}
}
