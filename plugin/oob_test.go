package plugin

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

type testBMC struct {
	device  OOBDevice
	info    OOBProviderInfo
	probe   OOBProbe
	state   OOBPowerState
	action  OOBActionResult
	ticket  OOBConsole
	sensors []OOBSensor
	events  []OOBEvent
	err     error

	requestedAction string
	consoleKind     string
	clientIP        string
	eventLimit      int
}

func (b *testBMC) checkDevice(dev OOBDevice) error {
	if !reflect.DeepEqual(dev, b.device) {
		return fmt.Errorf("received device %+v, want %+v", dev, b.device)
	}
	return b.err
}

func (b *testBMC) Describe(context.Context) (OOBProviderInfo, error) { return b.info, b.err }

func (b *testBMC) Probe(_ context.Context, dev OOBDevice) (OOBProbe, error) {
	return b.probe, b.checkDevice(dev)
}

func (b *testBMC) PowerState(_ context.Context, dev OOBDevice) (OOBPowerState, error) {
	return b.state, b.checkDevice(dev)
}

func (b *testBMC) PowerAction(_ context.Context, dev OOBDevice, action string) (OOBActionResult, error) {
	b.requestedAction = action
	return b.action, b.checkDevice(dev)
}

func (b *testBMC) MintConsole(_ context.Context, dev OOBDevice, kind, clientIP string) (OOBConsole, error) {
	b.consoleKind, b.clientIP = kind, clientIP
	return b.ticket, b.checkDevice(dev)
}

func (b *testBMC) Sensors(_ context.Context, dev OOBDevice) ([]OOBSensor, error) {
	return b.sensors, b.checkDevice(dev)
}

func (b *testBMC) EventLog(_ context.Context, dev OOBDevice, limit int) ([]OOBEvent, error) {
	b.eventLimit = limit
	return b.events, b.checkDevice(dev)
}

type declaringBMC struct {
	*testBMC
	declaration OOBDeviceDeclaration
}

func (b declaringBMC) DescribeDevice(_ context.Context, dev OOBDevice) (OOBDeviceDeclaration, error) {
	return b.declaration, b.checkDevice(dev)
}

func TestOOBProviderDiscoveryAndTelemetry(t *testing.T) {
	b := &testBMC{
		device: OOBDevice{TenantID: "tenant-4", DeviceID: "rack-11", Address: "bmc.example.test:9443", Config: map[string]string{"protocol": "redfish"}},
		info: OOBProviderInfo{
			Name: "controller", DisplayName: "Rack controller", Version: "1.8", Maturity: MaturityStable,
			ConfigFields: []ConfigField{{Key: "protocol", Label: "Protocol", Type: "text", Required: true}},
			Protocols:    []string{"redfish", "ipmi"}, SupportsPower: true, SupportsSOL: true, SupportsKVM: true, SupportsSensors: true,
		},
		probe: OOBProbe{
			Status: OOBProbeOK, Detail: "Connected", Vendor: "Rack Systems", Model: "R4", Firmware: "2.9",
			SupportsPower: true, SupportsSOL: true, SupportsSensors: true, Details: map[string]string{"serial": "unit-1703"},
		},
		sensors: []OOBSensor{
			{ID: "thermal-1", Label: "Air inlet", Kind: OOBSensorTemperature, Value: 27.75, Unit: "degrees C", Status: OOBSensorWarning},
			{ID: "fan-5", Label: "Rear fan", Kind: OOBSensorFan, Value: 6300, Unit: "RPM", Status: OOBSensorOK},
		},
		events: []OOBEvent{
			{TimeUnix: 2_220_000_042, Severity: OOBEventCritical, Message: "PSU 2 lost input"},
			{TimeUnix: 0, Severity: OOBEventInfo, Message: "RTC unset"},
		},
	}
	driver := declaringBMC{b, OOBDeviceDeclaration{SOL: OOBDeclaredYes, KVM: OOBDeclaredNo}}
	client := pluginTestClient[OOBProvider](t, &OOBPlugin{Impl: driver}, &OOBPlugin{})
	ctx := t.Context()
	if got, err := client.Describe(ctx); err != nil || !reflect.DeepEqual(got, b.info) {
		t.Fatalf("driver description = %+v, err %v", got, err)
	}
	if got, err := DescribeOOBDevice(ctx, client, b.device); err != nil || got != driver.declaration {
		t.Fatalf("device declaration = %+v, err %v", got, err)
	}
	if got, err := client.Probe(ctx, b.device); err != nil || !reflect.DeepEqual(got, b.probe) {
		t.Fatalf("controller probe = %+v, err %v", got, err)
	}
	if got, err := client.Sensors(ctx, b.device); err != nil || !slices.Equal(got, b.sensors) {
		t.Fatalf("sensor readings = %+v, err %v", got, err)
	}
	if got, err := client.EventLog(ctx, b.device, 12); err != nil || !slices.Equal(got, b.events) || b.eventLimit != 12 {
		t.Fatalf("event log (limit %d) = %+v, err %v", b.eventLimit, got, err)
	}
	// Authentication failure is a probe result that the host can show to the operator.
	b.probe = OOBProbe{Status: OOBProbeAuthFailed, Detail: "Account locked."}
	if got, err := client.Probe(ctx, b.device); err != nil || !reflect.DeepEqual(got, b.probe) {
		t.Fatalf("failed controller login returned %+v, err %v", got, err)
	}
	b.err = status.Error(codes.Unavailable, "driver unavailable")
	if info, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(info, OOBProviderInfo{}) {
		t.Fatalf("unavailable controller advertised %+v, err %v", info, err)
	}
	if got, err := DescribeOOBDevice(ctx, client, b.device); status.Code(err) != codes.Unavailable || got != (OOBDeviceDeclaration{}) {
		t.Fatalf("interrupted device declaration returned %+v, err %v", got, err)
	}
	if got, err := client.Probe(ctx, b.device); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, OOBProbe{}) {
		t.Fatalf("interrupted probe returned %+v, err %v", got, err)
	}
	const reason = "This account cannot read controller telemetry."
	b.err = Refused(reason)
	sensors, err := client.Sensors(ctx, b.device)
	if message, refused := IsRefused(err); !refused || message != reason || len(sensors) != 0 {
		t.Fatalf("denied sensor read returned %+v, err %v", sensors, err)
	}
	events, err := client.EventLog(ctx, b.device, 12)
	if message, refused := IsRefused(err); !refused || message != reason || len(events) != 0 {
		t.Fatalf("denied event log returned %+v, err %v", events, err)
	}
}

func TestOOBConsoleWithoutWireDevice(t *testing.T) {
	const reason = "No controller selected."
	driver := &testBMC{err: Refused(reason)}
	ticket, err := OOBProviderServer(driver).MintOOBConsole(t.Context(), &proto.MintOOBConsoleRequest{Kind: OOBConsoleKVM})
	if st := status.Convert(err); st.Code() != codes.FailedPrecondition || st.Message() != reason || ticket != nil {
		t.Fatalf("console without a device returned %+v, err %v", ticket, err)
	}
}

func TestOOBProviderPowerAndConsole(t *testing.T) {
	b := &testBMC{
		device: OOBDevice{TenantID: "tenant-8", DeviceID: "rack-22", Address: "bmc.example.test", Config: map[string]string{"profile": "operator"}},
		state:  OOBPowerState{State: OOBPowerOn, Details: map[string]string{"source": "chassis"}},
		action: OOBActionResult{Status: OOBFailed, FailureReason: "Chassis did not acknowledge reset."},
		ticket: OOBConsole{
			Type: OOBConsoleVNC, WebsocketURL: "wss://bmc.example.test/console/session-93",
			Headers: map[string]string{"X-Session-Ticket": "single-use"}, Password: "session-only",
			CAPEM: "controller CA", ExpiresUnix: 2_220_000_045,
		},
	}
	client := pluginTestClient[OOBProvider](t, &OOBPlugin{Impl: b}, &OOBPlugin{})
	ctx := t.Context()
	if got, err := client.PowerState(ctx, b.device); err != nil || !reflect.DeepEqual(got, b.state) {
		t.Fatalf("power state = %+v, err %v", got, err)
	}
	if got, err := client.PowerAction(ctx, b.device, OOBActionReset); err != nil || got != b.action || b.requestedAction != OOBActionReset {
		t.Fatalf("power action %q = %+v, err %v", b.requestedAction, got, err)
	}
	const ip = "2001:db8::52"
	if got, err := client.MintConsole(ctx, b.device, OOBConsoleKVM, ip); err != nil || !reflect.DeepEqual(got, b.ticket) || b.consoleKind != OOBConsoleKVM || b.clientIP != ip {
		t.Fatalf("mint console for %s/%s returned %+v, err %v", b.consoleKind, b.clientIP, got, err)
	}
	const reason = "Serial console already in use."
	b.err = Refused(reason)
	ticket, err := client.MintConsole(ctx, b.device, OOBConsoleSOL, ip)
	if got, ok := IsRefused(err); !ok || got != reason || !reflect.DeepEqual(ticket, OOBConsole{}) {
		t.Fatalf("busy console returned %+v, err %v", ticket, err)
	}
	b.err = status.Error(codes.Unavailable, "controller connection lost")
	if got, err := client.PowerState(ctx, b.device); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(got, OOBPowerState{}) {
		t.Fatalf("unconfirmed power state returned %+v, err %v", got, err)
	}
	if got, err := client.PowerAction(ctx, b.device, OOBActionReset); status.Code(err) != codes.Unavailable || got != (OOBActionResult{}) {
		t.Fatalf("interrupted power action returned %+v, err %v", got, err)
	}
}

func TestOOBDeviceDeclarationCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name     string
		server   proto.OOBProviderServer
		wireCode codes.Code
	}{
		{"driver without device declarations", OOBProviderServer(&testBMC{}), codes.OK},
		{"driver predating the declaration RPC", proto.UnimplementedOOBProviderServer{}, codes.Unimplemented},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := pluginTestConn(t, func(s *grpc.Server) error {
				proto.RegisterOOBProviderServer(s, tc.server)
				return nil
			})
			wire := proto.NewOOBProviderClient(conn)
			ctx := t.Context()
			raw, err := wire.DescribeOOBDevice(ctx, &proto.OOBDeviceRequest{DeviceId: "rack-7"})
			if status.Code(err) != tc.wireCode || raw.GetSol() != OOBUndeclared || raw.GetKvm() != OOBUndeclared {
				t.Fatalf("wire declaration = %+v, err %v", raw, err)
			}
			got, err := DescribeOOBDevice(ctx, OOBProviderClient(wire), OOBDevice{DeviceID: "rack-7"})
			if err != nil || got != (OOBDeviceDeclaration{}) {
				t.Fatalf("SDK declaration = %+v, err %v", got, err)
			}
		})
	}
}
