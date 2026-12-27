package plugin

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ProviderAPIVersionKey is the connection setting for the upstream API
// generation. It is independent of the plugin release and SDK contract.
const ProviderAPIVersionKey = "provider_api_version"

// ProviderAPIDescriber is optional for provisioners. Include the result of
// ProviderAPI().ConfigField() in Describe. The SDK checks both declarations
// together when building the marketplace manifest, including in bundles.
type ProviderAPIDescriber interface {
	ProviderAPI() ProviderAPI
}

// ProviderAPI lists stable, case-sensitive API identifiers. Default is the
// version already used by connections without a setting. Keep that behavior
// until those connections have been migrated. Auto offers an explicit "auto"
// option, for plugins that can safely detect support with read-only requests.
// When enabled, ListConfigOptions for ProviderAPIVersionKey must return
// exactly one option with the detected version, or an error.
type ProviderAPI struct {
	Scope   string `json:"scope"`
	Default string `json:"default"`
	// LegacyDefault identifies the API used before this plugin adopted
	// declarations. Keep it even when retiring that API, for operators
	// who update directly from an older, unversioned plugin.
	LegacyDefault string   `json:"legacy_default,omitempty"`
	Versions      []string `json:"versions"`
	Deprecated    []string `json:"deprecated,omitempty"`
	Auto          bool     `json:"auto,omitempty"`
	// Filled by the SDK from Describe to identify older product-carried
	// connections. Only key names are published, never config values.
	DestinationKeys []string `json:"destination_keys,omitempty"`
	// Node credentials identify direct connections even when the provider
	// supplies a default endpoint and no destination is saved.
	CredentialKeys []string `json:"credential_keys,omitempty"`
}

var apiIdentifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// Validate checks an API declaration before publication or installation.
func (a ProviderAPI) Validate() error {
	switch a.Scope {
	case ScopeNode, ScopeProduct, ScopeTenant:
	default:
		return fmt.Errorf("invalid provider API scope")
	}
	if !slices.Contains(a.Versions, a.Default) {
		return fmt.Errorf("provider API default must be a supported version")
	}
	if a.LegacyDefault != "" && (!apiIdentifier.MatchString(a.LegacyDefault) || a.LegacyDefault == "auto") {
		return fmt.Errorf("invalid legacy provider API default")
	}
	for i, v := range a.Versions {
		if !apiIdentifier.MatchString(v) || v == "auto" || slices.Contains(a.Versions[:i], v) {
			return fmt.Errorf("invalid or duplicate provider API version")
		}
	}
	for i, v := range a.Deprecated {
		if !slices.Contains(a.Versions, v) || slices.Contains(a.Deprecated[:i], v) {
			return fmt.Errorf("invalid or duplicate deprecated provider API version")
		}
	}
	return nil
}

// ConfigField builds a normal select so older saved settings remain readable.
// The separate blank option allows an operator to pin even the default
// explicitly before a future release changes it.
func (a ProviderAPI) ConfigField() ConfigField {
	option := func(v string) ConfigOption {
		o := ConfigOption{Value: v, Label: v}
		if slices.Contains(a.Deprecated, v) {
			o.Label += " (deprecated)"
			o.Description = "This API is deprecated. Upgrade the provider before selecting a newer version."
		}
		return o
	}
	def := option(a.Default)
	def.Value, def.Label = "", "Default · "+def.Label
	options := []ConfigOption{def}
	if a.Auto {
		options = append(options, ConfigOption{Value: "auto", Label: "Detect automatically",
			Description: "Uses read-only requests to identify the API. Pin a version before installing an update that removes API support."})
	}
	for _, v := range a.Versions {
		options = append(options, option(v))
	}
	var choices []string
	for _, o := range options[1:] {
		choices = append(choices, regexp.QuoteMeta(o.Value))
	}
	return ConfigField{Key: ProviderAPIVersionKey, Scope: a.Scope, Type: "select", Label: "Provider API version",
		Options: options, Pattern: strings.Join(choices, "|")}
}

func describeProviderAPI(impl Provisioner, fields []ConfigField) (*ProviderAPI, error) {
	provider, ok := impl.(ProviderAPIDescriber)
	if !ok {
		return nil, nil
	}
	api := provider.ProviderAPI()
	if _, ok := impl.(ConfigOptionLister); api.Auto && !ok {
		return nil, fmt.Errorf("automatic provider API detection requires ListConfigOptions")
	}
	if err := api.Validate(); err != nil {
		return nil, err
	}
	api.DestinationKeys = nil
	api.CredentialKeys = nil
	want := api.ConfigField()
	found := false
	for _, f := range fields {
		if f.Key == ProviderAPIVersionKey {
			if found || f.EffectiveScope() != api.Scope || f.Type != want.Type || f.Required ||
				f.Sensitive || f.Destination || f.DynamicOptions || len(f.OptionsDependOn) != 0 ||
				f.Pattern != want.Pattern || !slices.Equal(f.Options, want.Options) {
				return nil, fmt.Errorf("provider API field must match ProviderAPI().ConfigField()")
			}
			for _, choice := range want.Options {
				if err := f.CheckValue(choice.Value); err != nil {
					return nil, fmt.Errorf("provider API selector rejects advertised choice %q: %w", choice.Value, err)
				}
			}
			found = true
		}
		if f.EffectiveScope() == api.Scope && f.Destination && !f.Sensitive && f.Type != "secret" {
			api.DestinationKeys = append(api.DestinationKeys, f.Key)
		}
		if api.Scope == ScopeNode && f.EffectiveScope() == ScopeNode && (f.Type == "secret" || f.Sensitive) {
			api.CredentialKeys = append(api.CredentialKeys, f.Key)
		}
	}
	if !found {
		return nil, fmt.Errorf("missing provider API version field")
	}
	return &api, nil
}
