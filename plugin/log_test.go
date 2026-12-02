package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

// captureLog swaps the log output for a buffer for one test and restores
// the level afterwards.
func captureLog(t *testing.T, level string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := logOutput
	prevLevel := LogLevel()
	logMu.Lock()
	logOutput = &buf
	logMu.Unlock()
	if err := SetLogLevel(level); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		logMu.Lock()
		logOutput = prev
		logMu.Unlock()
		_ = SetLogLevel(prevLevel)
	})
	return &buf
}

// parseHclogLine mirrors what go-plugin's stderr reader does with a line:
// it must be a JSON object whose @level and @message are strings and whose
// @timestamp parses with hclog's exact layout — otherwise the whole line is
// filed at debug verbatim.
func parseHclogLine(t *testing.T, line string) (level, msg string, kv map[string]any) {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(line), &raw); err != nil {
		t.Fatalf("line is not JSON: %v: %s", err, line)
	}
	level, _ = raw["@level"].(string)
	msg, _ = raw["@message"].(string)
	ts, _ := raw["@timestamp"].(string)
	if _, err := time.Parse("2006-01-02T15:04:05.000000Z07:00", ts); err != nil {
		t.Fatalf("@timestamp %q does not parse with go-plugin's layout: %v", ts, err)
	}
	delete(raw, "@level")
	delete(raw, "@message")
	delete(raw, "@timestamp")
	return level, msg, raw
}

func TestLogWritesHclogJSON(t *testing.T) {
	buf := captureLog(t, LogInfo)
	Log.Debug("hidden")
	Log.With("plugin", "x").WithGroup("http").Info("hello", "status", 200, "ok", true, "err", errString("boom"))
	Log.Warn("careful")

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	level, msg, kv := parseHclogLine(t, lines[0])
	if level != "info" || msg != "hello" {
		t.Fatalf("level/msg = %q/%q", level, msg)
	}
	if kv["plugin"] != "x" || kv["http.status"] != float64(200) || kv["http.ok"] != true || kv["http.err"] != "boom" {
		t.Fatalf("kv = %v", kv)
	}
	if level, _, _ := parseHclogLine(t, lines[1]); level != "warn" {
		t.Fatalf("second level = %q", level)
	}
}

func TestLogStructuredProviderDiagnostics(t *testing.T) {
	buf := captureLog(t, "err")
	if LogLevel() != LogError {
		t.Fatalf("log level = %q, want error", LogLevel())
	}
	logger := Log.With("@level", "debug", "@message", "caller message", "@timestamp", "caller timestamp").
		WithGroup("provider").With("attempt", uint64(1<<34)).WithGroup("transfer")
	logger.Warn("retrying")
	start := time.Date(2040, 5, 1, 10, 0, 0, 125000000, time.FixedZone("provider", 7200))
	logger.LogAttrs(t.Context(), slog.LevelError, "transfer interrupted",
		slog.Group("timing", slog.Time("start", start), slog.Duration("elapsed", 1500*time.Millisecond)),
		slog.Float64("percent", 62.5), slog.Any("peer", netip.MustParseAddr("2001:db8::7")), slog.Attr{},
	)
	level, message, fields := parseHclogLine(t, strings.TrimSpace(buf.String()))
	want := map[string]any{
		"provider.attempt":                 float64(1 << 34),
		"provider.transfer.timing.start":   "2040-05-01T08:00:00.125Z",
		"provider.transfer.timing.elapsed": "1.5s",
		"provider.transfer.percent":        62.5,
		"provider.transfer.peer":           "2001:db8::7",
	}
	if level != LogError || message != "transfer interrupted" || !reflect.DeepEqual(fields, want) {
		t.Fatalf("diagnostic record = %q, %q, %v", level, message, fields)
	}
}

func TestPluginLogLevelAtStartup(t *testing.T) {
	cmd := testPluginCommand(t, "notifier-mail", "startup-log")
	cmd.Env = append(cmd.Env, EnvLogLevel+"=error")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("run plugin: %v, stderr %q", err, &stderr)
	}
	level, message, _ := parseHclogLine(t, strings.TrimSpace(stderr.String()))
	if level != LogError || message != "provider unavailable" {
		t.Fatalf("startup record = %q, %q", level, message)
	}
}

func TestLogHandlerRecoversAfterUnencodableRecord(t *testing.T) {
	buf := captureLog(t, LogInfo)
	// A forwarding slog handler may have no optional groups or attributes.
	handler := Log.Handler().WithGroup("provider").WithAttrs(nil).WithGroup("")
	record := slog.NewRecord(time.Time{}, slog.LevelInfo, "provider sample", 0)
	record.AddAttrs(slog.Float64("load", math.NaN()))
	var badValue *json.UnsupportedValueError
	if err := handler.Handle(t.Context(), record); !errors.As(err, &badValue) || buf.Len() != 0 {
		t.Fatalf("invalid sample returned %v and wrote %q", err, buf.String())
	}

	before := time.Now().UTC().Truncate(time.Microsecond)
	record = slog.NewRecord(time.Time{}, slog.LevelInfo, "provider recovered", 0)
	record.AddAttrs(slog.Float64("load", 0.5))
	if err := handler.Handle(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSpace(buf.String())
	level, message, fields := parseHclogLine(t, line)
	if level != LogInfo || message != "provider recovered" || fields["provider.load"] != 0.5 {
		t.Fatalf("recovery record = %q, %q, %v", level, message, fields)
	}
	var header struct {
		Time time.Time `json:"@timestamp"`
	}
	if err := json.Unmarshal([]byte(line), &header); err != nil || header.Time.Before(before) || header.Time.After(time.Now()) {
		t.Fatalf("timestamp for an undated record = %s, err %v", header.Time, err)
	}
}

func TestSetLogLevel(t *testing.T) {
	captureLog(t, LogInfo)
	if DebugEnabled() {
		t.Fatal("debug enabled at info")
	}
	if err := SetLogLevel("DEBUG"); err != nil || LogLevel() != LogDebug || !DebugEnabled() {
		t.Fatalf("debug: err=%v level=%s", err, LogLevel())
	}
	if err := SetLogLevel("warning"); err != nil || LogLevel() != LogWarn {
		t.Fatalf("warning: err=%v level=%s", err, LogLevel())
	}
	if err := SetLogLevel("loud"); err == nil || LogLevel() != LogWarn {
		t.Fatalf("unknown level accepted: err=%v level=%s", err, LogLevel())
	}
	if !Log.Enabled(nil, slog.LevelError) || Log.Enabled(nil, slog.LevelInfo) {
		t.Fatal("handler Enabled disagrees with the level")
	}
}

func TestStdLogRedirect(t *testing.T) {
	buf := captureLog(t, LogInfo)
	redirectStdLog()
	stdLogWriter{}.Write([]byte("legacy line\n"))
	level, msg, _ := parseHclogLine(t, strings.TrimSpace(buf.String()))
	if level != "info" || msg != "legacy line" {
		t.Fatalf("std log line = %q/%q", level, msg)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
