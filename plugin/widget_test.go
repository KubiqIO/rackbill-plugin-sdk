package plugin

import (
	"context"
	"net"
	"reflect"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"rackbill.com/sdk/plugin/proto"
)

func pluginTestConn(t *testing.T, register func(*grpc.Server) error) *grpc.ClientConn {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	if err := register(server); err != nil {
		t.Fatal(err)
	}
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///plugin", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

type dashboardWidgetProvider struct {
	catalog []WidgetDescriptor
	input   WidgetDataInput
	reply   WidgetDataResult
	err     error
}

func (p *dashboardWidgetProvider) DescribeWidgets(context.Context) ([]WidgetDescriptor, error) {
	return p.catalog, p.err
}

func (p *dashboardWidgetProvider) GetWidgetData(_ context.Context, in WidgetDataInput) (WidgetDataResult, error) {
	p.input = in
	return p.reply, p.err
}

func dialWidgetProvider(t *testing.T, impl WidgetProvider) WidgetProvider {
	t.Helper()
	plugin := &WidgetPlugin{Impl: impl}
	conn := pluginTestConn(t, func(s *grpc.Server) error { return plugin.GRPCServer(nil, s) })
	client, err := plugin.GRPCClient(t.Context(), nil, conn)
	if err != nil {
		t.Fatal(err)
	}
	return client.(WidgetProvider)
}

func TestWidgetCatalogAndDataRoundTrip(t *testing.T) {
	const dayStart = 2_220_000_000
	widgets := []struct {
		desc WidgetDescriptor
		data WidgetData
	}{
		{
			WidgetDescriptor{ID: "balance", Title: "Processor balance", Description: "Settled funds and pending payouts", Shape: WidgetShapeStat, Scope: WidgetScopeTenant, Size: "md", RefreshSeconds: 300},
			WidgetData{Stat: &WidgetStat{
				Values: []WidgetStatValue{
					{Label: "Settled", AmountCents: 4_500_000_137, Currency: "CAD", DeltaPct: -2.75, Href: "/admin/payments"},
					{Label: "Pending", Value: 5, Unit: "count"},
				},
				Spark: []WidgetSeriesPoint{{TS: dayStart, Value: 102.5}, {TS: dayStart + 3600, Value: 98.75}},
			}},
		},
		{
			WidgetDescriptor{ID: "traffic", Title: "Traffic", Shape: WidgetShapeSeries, Size: "lg"},
			WidgetData{Series: &WidgetSeries{Unit: "GB", Kind: "area", Lines: []WidgetSeriesLine{
				{Label: "Inbound", Points: []WidgetSeriesPoint{{TS: dayStart, Value: 0}, {TS: dayStart + 3600, Value: 6.25}}},
				{Label: "Outbound", Points: []WidgetSeriesPoint{{TS: dayStart, Value: 17.5}}},
				{Label: "Private network"},
			}}},
		},
		{
			WidgetDescriptor{ID: "storage", Title: "Storage", Shape: WidgetShapeGauge, Scope: WidgetScopeNode},
			WidgetData{Gauges: []WidgetGauge{
				{Label: "SSD", Used: 7 << 30, Limit: 9 << 30, Unit: "bytes", Detail: "Local pool"},
				{Label: "Archive", Used: 12 << 30, Unit: "bytes"},
			}},
		},
		{
			WidgetDescriptor{ID: "jobs", Title: "Recent jobs", Shape: WidgetShapeList, Scope: WidgetScopeNode},
			WidgetData{Items: []WidgetListItem{{Title: "Backup completed", Subtitle: "Datastore B", Status: "ok", TS: dayStart + 120}}},
		},
		{
			WidgetDescriptor{ID: "health", Title: "Node health", Shape: WidgetShapeStatus, Scope: WidgetScopeNode},
			WidgetData{Statuses: []WidgetStatusItem{
				{Status: WidgetStatusOK, Detail: "Connected"},
				{Label: "Storage", Status: WidgetStatusWarn, Detail: "One drive rebuilding"},
			}},
		},
		{
			WidgetDescriptor{ID: "accounts", Title: "Accounts", Shape: WidgetShapeTable, Scope: WidgetScopeTenant},
			WidgetData{Table: &WidgetTable{Columns: []string{"Account", "Plan", "Renewal"}, Rows: [][]string{
				{"Montréal", "Monthly", "May"}, {"東京", "Trial", ""},
			}}},
		},
	}
	provider := &dashboardWidgetProvider{}
	for _, widget := range widgets {
		provider.catalog = append(provider.catalog, widget.desc)
	}
	client := dialWidgetProvider(t, provider)
	catalog, err := client.DescribeWidgets(t.Context())
	if err != nil || !reflect.DeepEqual(catalog, provider.catalog) {
		t.Fatalf("widget catalog = %+v, err %v", catalog, err)
	}
	for i, descriptor := range catalog {
		t.Run(descriptor.ID, func(t *testing.T) {
			config := map[string]string{"account": "merchant-27", "region": "east"}
			if descriptor.Scope == WidgetScopeNode {
				config = map[string]string{"node": "compute-8", "pool": "local"}
			}
			input := WidgetDataInput{TenantID: "company-3", WidgetID: descriptor.ID, Config: config}
			provider.reply = WidgetDataResult{Status: WidgetOK, Data: widgets[i].data}
			got, err := client.GetWidgetData(t.Context(), input)
			if err != nil || !reflect.DeepEqual(provider.input, input) || !reflect.DeepEqual(got, provider.reply) {
				t.Fatalf("widget provider received %+v and returned %+v, err %v", provider.input, got, err)
			}
		})
	}
}

func TestWidgetDeclaredFailureAndRPCError(t *testing.T) {
	provider := &dashboardWidgetProvider{reply: WidgetDataResult{Status: WidgetFailed, FailureReason: "No settlement account selected."}}
	client := dialWidgetProvider(t, provider)
	input := WidgetDataInput{TenantID: "company-2", WidgetID: "balance"}
	got, err := client.GetWidgetData(t.Context(), input)
	if err != nil || !reflect.DeepEqual(got, provider.reply) || !reflect.DeepEqual(provider.input, input) {
		t.Fatalf("declared failure = %+v, received %+v, err %v", got, provider.input, err)
	}
	provider.err = status.Error(codes.Unavailable, "provider unavailable")
	got, err = client.GetWidgetData(t.Context(), input)
	if status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, WidgetDataResult{}) {
		t.Fatalf("unavailable data returned %+v, err %v", got, err)
	}
	if catalog, err := client.DescribeWidgets(t.Context()); status.Code(err) != codes.Unavailable || len(catalog) != 0 {
		t.Fatalf("unavailable catalog returned %+v, err %v", catalog, err)
	}
}

// Other implementations can omit the data message when the provider declares a failure.
type failedWidgetRPC struct {
	proto.UnimplementedWidgetProviderServer
}

func (failedWidgetRPC) GetWidgetData(_ context.Context, req *proto.WidgetDataRequest) (*proto.WidgetDataResponse, error) {
	if req.TenantId != "company-2" || req.WidgetId != "balance" || req.Config["merchant"] != "store-a" {
		return nil, status.Error(codes.InvalidArgument, "unexpected merchant widget request")
	}
	return &proto.WidgetDataResponse{Status: WidgetFailed, FailureReason: "Merchant has no balance."}, nil
}

func TestWidgetFailureWithOmittedWireData(t *testing.T) {
	conn := pluginTestConn(t, func(s *grpc.Server) error {
		proto.RegisterWidgetProviderServer(s, failedWidgetRPC{})
		return nil
	})
	raw, err := (&WidgetPlugin{}).GRPCClient(t.Context(), nil, conn)
	if err != nil {
		t.Fatal(err)
	}
	got, err := raw.(WidgetProvider).GetWidgetData(t.Context(), WidgetDataInput{
		TenantID: "company-2", WidgetID: "balance", Config: map[string]string{"merchant": "store-a"},
	})
	want := WidgetDataResult{Status: WidgetFailed, FailureReason: "Merchant has no balance."}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("declared failure without wire data = %+v, err %v", got, err)
	}
}
