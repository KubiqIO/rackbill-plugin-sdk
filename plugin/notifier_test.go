package plugin

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func dialNotifier(t *testing.T, provider Notifier) Notifier {
	t.Helper()
	plugin := &NotifierPlugin{Impl: provider}
	conn := pluginTestConn(t, func(server *grpc.Server) error { return plugin.GRPCServer(nil, server) })
	client, err := plugin.GRPCClient(t.Context(), nil, conn)
	if err != nil {
		t.Fatal(err)
	}
	return client.(Notifier)
}

type deliveryRelay struct {
	info     NotifierInfo
	messages []SendInput
	result   SendResult
	err      error
}

func (r *deliveryRelay) Describe(context.Context) (NotifierInfo, error) { return r.info, r.err }

func (r *deliveryRelay) Send(_ context.Context, in SendInput) (SendResult, error) {
	r.messages = append(r.messages, in)
	return r.result, r.err
}

func TestNotifierRenderedDeliveryRoundTrip(t *testing.T) {
	relay := &deliveryRelay{info: NotifierInfo{
		Name: "relay", DisplayName: "Delivery relay", Version: "2.3", Maturity: MaturityStable,
		Channels: []string{ChannelEmail, ChannelSMS},
		ConfigFields: []ConfigField{{Key: "route", Label: "Delivery route", Type: "select", Scope: ScopeTenant,
			Options: []ConfigOption{{Value: "billing", Label: "Billing", Description: "Customer invoices and receipts"}}}},
	}}
	client := dialNotifier(t, relay)
	ctx := t.Context()
	if info, err := client.Describe(ctx); err != nil || !reflect.DeepEqual(info, relay.info) {
		t.Fatalf("relay discovery = %+v, err=%v", info, err)
	}
	mail := SendInput{
		TenantID: "company-8", Channel: ChannelEmail, To: "zoe@example.test", Subject: "Receipt for invoice #042",
		Body: "Thank you, Zoë.\r\nInvoice #042 is paid in full.\r\n", HTMLBody: "<p>Thank you, Zoë.</p><p>Invoice <b>#042</b> is paid in full.</p>",
		Config: map[string]string{"route": "billing", "sender": "billing@example.test"},
	}
	relay.result = SendResult{Status: SendSent, ProviderID: "receipt-8107@example.test"}
	relay.err = status.Error(codes.Unavailable, "relay disconnected")
	if result, err := client.Send(ctx, mail); status.Code(err) != codes.Unavailable || result != (SendResult{}) {
		t.Fatalf("disconnected send returned %+v, err=%v", result, err)
	}
	relay.err = nil
	if result, err := client.Send(ctx, mail); err != nil || result != relay.result {
		t.Fatalf("retried email = %+v, err=%v", result, err)
	}
	sms := SendInput{
		TenantID: "company-12", Channel: ChannelSMS, To: "+12025550148", Body: "Your ticket #73 has a reply.",
		Config: map[string]string{"route": "support"},
	}
	relay.result = SendResult{Status: SendFailed, FailureReason: "recipient opted out"}
	if result, err := client.Send(ctx, sms); err != nil || result != relay.result {
		t.Fatalf("declined SMS = %+v, err=%v", result, err)
	}
	if !reflect.DeepEqual(relay.messages, []SendInput{mail, mail, sms}) {
		t.Fatalf("provider received %+v", relay.messages)
	}
}

type guildNotifier struct {
	deliveryRelay
	tenant        string
	config        map[string]string
	members       map[string]ChatMember
	options       map[string][]ConfigOption
	change        RoleChangeResult
	changedMember string
	added         []string
	removed       []string
}

func (g *guildNotifier) checkGuild(tenant string, config map[string]string) error {
	if tenant != g.tenant || !maps.Equal(config, g.config) {
		return status.Error(codes.NotFound, "guild not found")
	}
	return g.err
}

func (g *guildNotifier) ListConfigOptions(_ context.Context, tenant, key string, config map[string]string) ([]ConfigOption, error) {
	return g.options[key], g.checkGuild(tenant, config)
}

func (g *guildNotifier) GetChatMember(_ context.Context, tenant, user string, config map[string]string) (ChatMember, error) {
	return g.members[user], g.checkGuild(tenant, config)
}

func (g *guildNotifier) ModifyChatMemberRoles(_ context.Context, tenant, user string, add, remove []string, config map[string]string) (RoleChangeResult, error) {
	g.changedMember, g.added, g.removed = user, add, remove
	return g.change, g.checkGuild(tenant, config)
}

func TestNotifierMemberRolesRoundTrip(t *testing.T) {
	const userID = "1152921504606846977"
	guild := &guildNotifier{
		deliveryRelay: deliveryRelay{info: NotifierInfo{Name: "community", Channels: []string{ChannelChat}, SupportsMemberRoles: true, IdentityProvider: "discord"}},
		tenant:        "company-4", config: map[string]string{"guild_id": "938560241906175162", "region": "east"},
		members: map[string]ChatMember{userID: {Found: true, RoleIDs: []string{"community", "starter"}, DisplayName: "Zoë Martin"}},
	}
	client := dialNotifier(t, guild)
	ctx := t.Context()
	info, err := client.Describe(ctx)
	if err != nil || !info.SupportsMemberRoles || info.IdentityProvider != "discord" || !slices.Equal(info.Channels, []string{ChannelChat}) {
		t.Fatalf("chat provider discovery = %+v, err=%v", info, err)
	}
	roles := client.(ChatMemberRoler)
	member, err := roles.GetChatMember(ctx, guild.tenant, userID, guild.config)
	if err != nil || !reflect.DeepEqual(member, guild.members[userID]) {
		t.Fatalf("current member = %+v, err=%v", member, err)
	}
	if absent, err := roles.GetChatMember(ctx, guild.tenant, "910000000000000005", guild.config); err != nil || absent.Found {
		t.Fatalf("absent member = %+v, err=%v", absent, err)
	}
	guild.err = status.Error(codes.Unavailable, "membership service is offline")
	if result, err := roles.GetChatMember(ctx, guild.tenant, userID, guild.config); status.Code(err) != codes.Unavailable || result.Found {
		t.Fatalf("interrupted lookup = %+v, err=%v", result, err)
	}
	guild.err = nil
	add, remove := []string{"subscriber", "priority-support"}, []string{"starter"}
	guild.change = RoleChangeResult{Status: RolesFailed, FailureReason: "role changes are paused"}
	if result, err := roles.ModifyChatMemberRoles(ctx, guild.tenant, userID, add, remove, guild.config); err != nil || result != guild.change {
		t.Fatalf("declined role change = %+v, err=%v", result, err)
	}
	guild.change = RoleChangeResult{Status: RolesSucceeded}
	if result, err := roles.ModifyChatMemberRoles(ctx, guild.tenant, userID, add, remove, guild.config); err != nil || result != guild.change {
		t.Fatalf("applied role change = %+v, err=%v", result, err)
	}
	if guild.changedMember != userID || !slices.Equal(guild.added, add) || !slices.Equal(guild.removed, remove) {
		t.Fatalf("role change for %q added %v, removed %v", guild.changedMember, guild.added, guild.removed)
	}
	guild.err = status.Error(codes.Unavailable, "membership service disconnected")
	if result, err := roles.ModifyChatMemberRoles(ctx, guild.tenant, userID, add, remove, guild.config); status.Code(err) != codes.Unavailable || result != (RoleChangeResult{}) {
		t.Fatalf("unconfirmed role change returned %+v, %v", result, err)
	}
	if info, err := client.Describe(ctx); status.Code(err) != codes.Unavailable || !reflect.DeepEqual(info, NotifierInfo{}) {
		t.Fatalf("failed notifier discovery returned %+v, %v", info, err)
	}
}

func TestNotifierChannelEnumerationRoundTrip(t *testing.T) {
	guild := &guildNotifier{
		tenant: "company-32", config: map[string]string{"guild_id": "1041"},
		options: map[string][]ConfigOption{"channels": {
			{Value: "521", Label: "#tickets", Description: "Customer support tickets"},
			{Value: "653", Label: "#announcements"},
		}},
	}
	ctx := t.Context()
	lister := dialNotifier(t, guild).(ConfigOptionLister)
	got, err := lister.ListConfigOptions(ctx, guild.tenant, "channels", guild.config)
	if err != nil || !slices.Equal(got, guild.options["channels"]) {
		t.Fatalf("channel choices = %+v, err=%v", got, err)
	}
	if empty, err := lister.ListConfigOptions(ctx, guild.tenant, "roles", guild.config); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty role choices = %+v, err=%v", empty, err)
	}
	guild.err = status.Error(codes.Unavailable, "guild directory is offline")
	if opts, err := lister.ListConfigOptions(ctx, guild.tenant, "channels", guild.config); status.Code(err) != codes.Unavailable || opts != nil {
		t.Fatalf("interrupted listing returned %+v, err=%v", opts, err)
	}
}

func TestNotifierWithoutChatCapabilities(t *testing.T) {
	relay := &deliveryRelay{info: NotifierInfo{Channels: []string{ChannelEmail}}}
	client := dialNotifier(t, relay)
	ctx := t.Context()
	if info, err := client.Describe(ctx); err != nil || info.SupportsMemberRoles || info.IdentityProvider != "" {
		t.Fatalf("mail provider discovery = %+v, err=%v", info, err)
	}
	if _, err := client.(ConfigOptionLister).ListConfigOptions(ctx, "company-4", "channels", nil); status.Code(err) != codes.Unimplemented {
		t.Fatalf("channel enumeration returned %v", err)
	}
	roles := client.(ChatMemberRoler)
	if _, err := roles.GetChatMember(ctx, "company-4", "user-7", nil); status.Code(err) != codes.Unimplemented {
		t.Fatalf("member lookup returned %v", err)
	}
	if _, err := roles.ModifyChatMemberRoles(ctx, "company-4", "user-7", []string{"subscriber"}, nil, nil); status.Code(err) != codes.Unimplemented {
		t.Fatalf("role change returned %v", err)
	}
}
