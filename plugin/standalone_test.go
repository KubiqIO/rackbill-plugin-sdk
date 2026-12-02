package plugin

import (
	"encoding/json"
	"slices"
	"testing"
)

// Each fixture calls the same entry point a single-kind plugin uses in main.
var standalonePlugins = map[string]struct {
	identity ServedKind
	serve    func()
}{
	"gateway":     {ServedKind{Name: "test"}, func() { ServeGateway(&refundGateway{}) }},
	"provisioner": {ServedKind{Name: "prov", DisplayName: "Prov", Version: "9.9.9"}, func() { ServeProvisioner(testProvisioner{}) }},
	"usage":       {ServedKind{Name: "traffic", DisplayName: "Usage traffic", Maturity: MaturityBeta}, func() { ServeUsageSource(testUsage{"traffic"}) }},
	"notifier":    {ServedKind{Name: "mail"}, func() { ServeNotifier(&deliveryRelay{info: NotifierInfo{Name: "mail"}}) }},
	"registrar":   {ServedKind{Name: "domains"}, func() { ServeRegistrar(&priceSheetRegistrar{info: RegistrarInfo{Name: "domains"}}) }},
	"fraud":       {ServedKind{Name: "risk"}, func() { ServeFraudScreen(&checkoutScreen{info: FraudScreenInfo{Name: "risk"}}) }},
	"dns":         {ServedKind{Name: "zones"}, func() { ServeDNSProvider(&reverseDNSProvider{info: DNSProviderInfo{Name: "zones"}}) }},
	"backup":      {ServedKind{Name: "archives"}, func() { ServeBackupProvider(&inventoryRepository{info: BackupProviderInfo{Name: "archives"}}) }},
	"accounting":  {ServedKind{Name: "books"}, func() { ServeAccounting(&exportLedger{info: AccountingInfo{Name: "books"}}) }},
	"login":       {ServedKind{Name: "identity"}, func() { ServeLoginProvider(&loginTestProvider{info: LoginProviderInfo{Name: "identity"}}) }},
	"oob":         {ServedKind{Name: "controller"}, func() { ServeOOBProvider(&testBMC{info: OOBProviderInfo{Name: "controller"}}) }},
	"ipam":        {ServedKind{Name: "addresses"}, func() { ServeIPAMProvider(&ipamDirectory{info: IPAMProviderInfo{Name: "addresses"}}) }},
	"content":     {ServedKind{Name: "wording"}, func() { ServeContentProvider(&testContent{info: ContentInfo{Name: "wording"}}) }},
}

func TestStandalonePluginInfo(t *testing.T) {
	for _, kind := range Kinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			fixture, ok := standalonePlugins[kind]
			if !ok {
				t.Fatalf("missing standalone plugin for kind %q", kind)
			}
			// Inspection must work before installation gives the binary its final name.
			out, err := testPluginCommand(t, "downloaded-plugin", kind, InfoFlag).Output()
			if err != nil {
				t.Fatalf("inspect %s: %v", kind, err)
			}
			var info BinaryInfo
			if err := json.Unmarshal(out, &info); err != nil {
				t.Fatalf("decode plugin info %q: %v", out, err)
			}
			primary := ServedKind{
				Kind: info.Kind, Name: info.Name, DisplayName: info.DisplayName,
				Version: info.Version, Maturity: info.Maturity,
			}
			want := fixture.identity
			want.Kind = kind
			if info.Schema != 1 || info.Contract != ContractVersion || primary != want || !slices.Equal(info.Serves, []ServedKind{want}) {
				t.Fatalf("%s entry point advertised %+v", kind, info)
			}
		})
	}
}
