package examples_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	sdk "rackbill.com/sdk/plugin"
)

func TestExampleBinariesReportPluginInfo(t *testing.T) {
	examples := []struct{ binary, kind, name, maturity string }{
		{"content-german", "content", "german-example", sdk.MaturityAlpha},
		{"notifier-example", "notifier", "example", sdk.MaturityDev},
		{"provisioner-example", "provisioner", "example", sdk.MaturityDev},
	}
	binDir := t.TempDir()
	args := []string{"build", "-o", binDir}
	for _, example := range examples {
		args = append(args, "./"+example.binary)
	}
	if out, err := exec.CommandContext(t.Context(), "go", args...).CombinedOutput(); err != nil {
		t.Fatalf("build example binaries: %v\n%s", err, out)
	}
	for _, example := range examples {
		t.Run(example.binary, func(t *testing.T) {
			binary := filepath.Join(binDir, example.binary)
			if runtime.GOOS == "windows" {
				binary += ".exe"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, sdk.InfoFlag)
			cmd.Dir = t.TempDir() // The installed binary has no source files beside it.
			cmd.Env = append(cmd.Environ(), sdk.Handshake.MagicCookieKey+"=")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("inspect %s: %v, stderr %q", example.binary, err, &stderr)
			}
			var info sdk.BinaryInfo
			if err := json.Unmarshal(out, &info); err != nil {
				t.Fatalf("decode example metadata %q: %v", out, err)
			}
			if info.Schema != 1 || info.Contract != sdk.ContractVersion || info.DisplayName == "" || info.Version == "" ||
				info.Kind != example.kind || info.Name != example.name || info.Maturity != example.maturity {
				t.Fatalf("unexpected metadata for %s: %+v", example.binary, info)
			}
			primary := sdk.ServedKind{
				Kind: info.Kind, Name: info.Name, DisplayName: info.DisplayName, Version: info.Version, Maturity: info.Maturity,
			}
			if !slices.Equal(info.Serves, []sdk.ServedKind{primary}) {
				t.Fatalf("example manifest = %+v, want only %+v", info.Serves, primary)
			}
		})
	}
}
