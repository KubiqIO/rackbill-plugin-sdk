package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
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

func TestGermanPackServedByMain(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe)
	cmd.Dir = t.TempDir() // The installed plugin has only its embedded translations.
	host := goplugin.NewClient(&goplugin.ClientConfig{
		Cmd: cmd, HandshakeConfig: sdk.Handshake, AutoMTLS: true,
		Plugins:          goplugin.PluginSet{sdk.ContentPluginName: &sdk.ContentPlugin{}},
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
	})
	defer host.Kill()
	rpc, err := host.Client()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := rpc.Dispense(sdk.ContentPluginName)
	if err != nil {
		t.Fatal(err)
	}
	info, err := provider.(sdk.ContentProvider).Describe(ctx)
	if err != nil || len(info.Packs) != 1 {
		t.Fatalf("describe returned %+v, err %v", info, err)
	}
	pack := info.Packs[0]
	if pack.ID != "german" || pack.Locale != "de" || pack.Values["login.title"] != "Anmelden" {
		t.Fatalf("unexpected German pack: %+v", pack)
	}
}

func TestGermanPackPreservesPlaceholdersAndIsolatesEdits(t *testing.T) {
	provider := germanContent{}
	describe := func() map[string]string {
		t.Helper()
		info, err := provider.Describe(t.Context())
		if err != nil || info.Name != "german-example" {
			t.Fatalf("content provider = %+v, err %v", info, err)
		}
		for _, pack := range info.Packs {
			if pack.ID == "german" && pack.Locale == "de" {
				return pack.Values
			}
		}
		t.Fatalf("German pack missing from %+v", info.Packs)
		return nil
	}
	first, second := describe(), describe()
	const payment = "billing.pay.submit"
	const quotes = "billing.quote_list.count"
	amount, plural := first[payment], first[quotes]
	if !strings.Contains(amount, "{amount}") {
		t.Errorf("payment label lost its preformatted amount: %q", amount)
	}
	for _, placeholder := range []string{"{count, plural,", "one {#", "other {#"} {
		if !strings.Contains(plural, placeholder) {
			t.Errorf("quote count %q is missing %q", plural, placeholder)
		}
	}
	first[payment] = "Local edit"
	delete(first, quotes)
	if second[payment] != amount || second[quotes] != plural {
		t.Fatalf("editing one declaration changed the other: %v", second)
	}
}

func TestGermanPackRejectsInvalidTranslation(t *testing.T) {
	original := germanJSON
	t.Cleanup(func() { germanJSON = original })
	germanJSON = []byte(`{"login.title":"Anmelden","billing.pay.submit":12}`)

	info, err := (germanContent{}).Describe(t.Context())
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) || !strings.Contains(err.Error(), "decode German content") {
		t.Fatalf("unexpected translation error: %v", err)
	}
	if info.Name != "" || len(info.Packs) != 0 {
		t.Fatalf("invalid translation published a partial pack: %+v", info)
	}
}
