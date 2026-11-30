package plugin

import (
	"context"
	"reflect"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

type windowUsageSource struct {
	info    UsageSourceInfo
	records []UsageRecord
	calls   []CollectInput
	err     error
}

func (s *windowUsageSource) Describe(context.Context) (UsageSourceInfo, error) {
	return s.info, s.err
}

func (s *windowUsageSource) Collect(_ context.Context, in CollectInput) ([]UsageRecord, error) {
	s.calls = append(s.calls, in)
	return s.records, s.err
}

func TestUsageSourceMeterCatalogAndCollectionRoundTrip(t *testing.T) {
	source := &windowUsageSource{
		info: UsageSourceInfo{
			Name: "cloud-usage", DisplayName: "Cloud metering", Version: "2.1.0", Maturity: MaturityBeta,
			ConfigFields: []ConfigField{
				{Key: "region", Label: "Metering region", Type: "select", Scope: ScopeTenant, Required: true,
					Options: []ConfigOption{{Value: "east", Label: "Eastern region"}}},
				{Key: "pool", Label: "Storage pool", Type: "text", Scope: ScopeProduct},
			},
			Metrics: []MetricDescriptor{
				{Metric: "egress", Unit: "GiB", Description: "Outbound traffic"},
				{Metric: "memory", Unit: "GiB-hours", Description: "Memory consumption"},
				{Metric: "seats", Unit: "seats", Description: "Peak assigned seats"},
			},
		},
		records: []UsageRecord{
			{Metric: "egress", Quantity: 7.125, Unit: "GiB"},
			{Metric: "memory", Quantity: 128.5, Unit: "GiB-hours"},
			{Metric: "seats", Quantity: 0, Unit: "seats"},
		},
	}
	plugin := &UsageSourcePlugin{Impl: source}
	conn := pluginTestConn(t, func(s *grpc.Server) error { return plugin.GRPCServer(nil, s) })
	relayConn := pluginTestConn(t, func(s *grpc.Server) error {
		proto.RegisterUsageSourceServer(s, UsageSourceServer(source))
		return nil
	})
	relay := proto.NewUsageSourceClient(relayConn)
	ctx := t.Context()
	local, err := plugin.GRPCClient(ctx, nil, conn)
	if err != nil {
		t.Fatal(err)
	}
	client := local.(UsageSource)
	info, err := client.Describe(ctx)
	if err != nil || !reflect.DeepEqual(info, source.info) {
		t.Fatalf("meter catalog = %+v, err %v", info, err)
	}

	boundary := time.Date(2040, time.March, 1, 0, 0, 0, 0, time.FixedZone("UTC+9", 9*60*60))
	window := CollectInput{
		TenantID: "tenant-46", ServiceID: "service-21", ExternalRef: "guest-304",
		Config:      map[string]string{"region": "east", "pool": "archive"},
		WindowStart: boundary.AddDate(0, 0, -1), WindowEnd: boundary,
	}
	source.err = status.Error(codes.Unavailable, "upstream meter is offline")
	if records, err := client.Collect(ctx, window); status.Code(err) != codes.Unavailable || len(records) != 0 {
		t.Fatalf("failed collection returned %+v, err %v", records, err)
	}
	if _, err := UsageSourceClient(relay).Describe(ctx); status.Code(err) != codes.Unavailable {
		t.Fatalf("failed satellite meter discovery returned %v", err)
	}

	source.err = nil
	records, err := client.Collect(ctx, window)
	if err != nil || !reflect.DeepEqual(records, source.records) {
		t.Fatalf("retried collection = %+v, err %v", records, err)
	}
	// The public wire contract starts the next window at the previous end, in Unix seconds.
	nextEnd := boundary.AddDate(0, 0, 1)
	source.records = nil
	next, err := relay.Collect(ctx, &proto.CollectRequest{
		TenantId: window.TenantID, ServiceId: window.ServiceID, ExternalRef: window.ExternalRef,
		Config: window.Config, WindowStartUnix: boundary.Unix(), WindowEndUnix: nextEnd.Unix(),
	})
	if err != nil || len(next.GetRecords()) != 0 {
		t.Fatalf("empty window returned %+v, err %v", next, err)
	}
	firstWindow := window
	firstWindow.WindowStart, firstWindow.WindowEnd = window.WindowStart.UTC(), boundary.UTC()
	nextWindow := firstWindow
	nextWindow.WindowStart, nextWindow.WindowEnd = boundary.UTC(), nextEnd.UTC()
	if want := []CollectInput{firstWindow, firstWindow, nextWindow}; !reflect.DeepEqual(source.calls, want) {
		t.Fatalf("collect requests = %+v, want %+v", source.calls, want)
	}
}
