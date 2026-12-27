package plugin

import (
	"context"
	"slices"
	"strings"
	"testing"
)

type versionedProvisioner struct {
	Provisioner
	ConfigOptionLister
	api ProviderAPI
}

func (p versionedProvisioner) ProviderAPI() ProviderAPI { return p.api }

func (p versionedProvisioner) Describe(context.Context) (ProvisionerInfo, error) {
	return ProvisionerInfo{Name: "panels", ConfigFields: []ConfigField{
		{Key: "url", Scope: ScopeNode, Type: "text", Destination: true},
		{Key: "password", Scope: ScopeNode, Type: "secret", Destination: true},
		p.api.ConfigField(),
	}}, nil
}

func TestProviderAPIDeclaration(t *testing.T) {
	api := ProviderAPI{Scope: ScopeNode, Versions: []string{"1.x", "2.x"}, Default: "1.x", Auto: true, Deprecated: []string{"1.x"}}
	p := versionedProvisioner{api: api}
	kinds := (Bundle{Provisioner: p, UsageSource: testUsage{"meter"}}).served()
	s, err := kinds[0].describe(t.Context())
	if err != nil || s.ProviderAPI == nil || !slices.Equal(s.ProviderAPI.DestinationKeys, []string{"url"}) ||
		!slices.Equal(s.ProviderAPI.CredentialKeys, []string{"password"}) {
		t.Fatalf("published metadata: %+v, %v", s.ProviderAPI, err)
	}
	field := api.ConfigField()
	if field.Required || field.Scope != ScopeNode || field.Key != ProviderAPIVersionKey ||
		field.Options[0].Value != "" || !strings.Contains(field.Options[0].Label, "deprecated") {
		t.Fatalf("selector: %+v", field)
	}
	for _, v := range []string{"", "1.x", "2.x", "auto"} {
		if err := field.CheckValue(v); err != nil {
			t.Errorf("refused %q: %v", v, err)
		}
	}
	if field.CheckValue("1ax") == nil || field.CheckValue("3.x") == nil {
		t.Fatal("version values must match literally")
	}
	api.Auto = false
	if api.ConfigField().CheckValue("auto") == nil {
		t.Fatal("auto must be opt-in")
	}
	for _, fields := range [][]ConfigField{nil, {field, field}, {api.ConfigField()}} {
		if _, err := describeProviderAPI(p, fields); err == nil {
			t.Fatalf("accepted missing, duplicate or mismatched selector: %+v", fields)
		}
	}
	for _, mutate := range []func(*ProviderAPI){
		func(a *ProviderAPI) { a.Default = "missing" },
		func(a *ProviderAPI) { a.Scope = "service" },
		func(a *ProviderAPI) { a.Deprecated = []string{"3.x"} },
		func(a *ProviderAPI) { a.Versions = []string{"1.x", "auto"} },
		func(a *ProviderAPI) { a.Versions = []string{"1.x", "1.x"} },
	} {
		invalid := api
		mutate(&invalid)
		if invalid.Validate() == nil {
			t.Errorf("accepted %+v", invalid)
		}
	}
}

func TestProviderAPIRejectsContradictorySelector(t *testing.T) {
	p := versionedProvisioner{api: ProviderAPI{Scope: ScopeNode, Versions: []string{"1.x", "2.x"}, Default: "1.x", Auto: true}}
	for _, edit := range []func(*ConfigField){
		func(f *ConfigField) { f.MaxLength = 2 },
		func(f *ConfigField) { f.MaxLength = 3 }, // "auto" must also work.
		func(f *ConfigField) { f.MinLength = 4 },
		func(f *ConfigField) { f.Min = new(int64) },
		func(f *ConfigField) { f.DynamicOptions = true },
		func(f *ConfigField) { f.OptionsDependOn = []string{"endpoint"} },
	} {
		f := p.api.ConfigField()
		edit(&f)
		if _, err := describeProviderAPI(p, []ConfigField{f}); err == nil {
			t.Errorf("accepted contradictory API selector: %+v", f)
		}
	}
}
