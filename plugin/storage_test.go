package plugin

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"rackbill.com/sdk/plugin/proto"
)

type storageTestProvider struct {
	schema      StorageSchema
	describeErr error
	openErr     error
	opened      chan Storage
}

func (p *storageTestProvider) DescribeStorage(context.Context) (StorageSchema, error) {
	return p.schema, p.describeErr
}

func (p *storageTestProvider) OpenStorage(_ context.Context, store Storage) error {
	if p.openErr != nil {
		return p.openErr
	}
	p.opened <- store
	return nil
}

func dialStoragePlugin(t *testing.T, provider StorageProvider) StorageConnector {
	t.Helper()
	client, server := goplugin.TestPluginGRPCConn(t, false, map[string]goplugin.Plugin{
		StoragePluginName: &StoragePlugin{Impl: provider},
	})
	t.Cleanup(func() {
		server.Stop()
		_ = client.Close()
	})
	handle, err := client.Dispense(StoragePluginName)
	if err != nil {
		t.Fatal(err)
	}
	return handle.(StorageConnector)
}

type storageRequest struct {
	method, tenant, table, key, values string
	limit                              int
}

type recordingStorage struct {
	requests         chan storageRequest
	page             []StorageRecord
	unavailableTable string
	protectedKey     string
}

func (s *recordingStorage) find(key string) (int, bool) {
	return slices.BinarySearchFunc(s.page, key, func(row StorageRecord, key string) int { return strings.Compare(row.Key, key) })
}

func (s *recordingStorage) Put(_ context.Context, tenant, table, key string, values json.RawMessage) error {
	s.requests <- storageRequest{method: "put", tenant: tenant, table: table, key: key, values: string(values)}
	if !json.Valid(values) {
		return status.Error(codes.InvalidArgument, "invalid row JSON")
	}
	if i, found := s.find(key); found {
		s.page[i].Values = values
	} else {
		s.page = slices.Insert(s.page, i, StorageRecord{Key: key, Values: values})
	}
	return nil
}

func (s *recordingStorage) Get(_ context.Context, tenant, table, key string) (json.RawMessage, error) {
	s.requests <- storageRequest{method: "get", tenant: tenant, table: table, key: key}
	if i, found := s.find(key); found {
		return s.page[i].Values, nil
	}
	return nil, status.Error(codes.NotFound, "row missing")
}

func (s *recordingStorage) Delete(_ context.Context, tenant, table, key string) error {
	s.requests <- storageRequest{method: "delete", tenant: tenant, table: table, key: key}
	if key == s.protectedKey {
		return status.Error(codes.PermissionDenied, "checkpoint is protected")
	}
	if i, found := s.find(key); found {
		s.page = slices.Delete(s.page, i, i+1)
	}
	return nil
}

func (s *recordingStorage) List(_ context.Context, tenant, table, after string, limit int) ([]StorageRecord, error) {
	s.requests <- storageRequest{method: "list", tenant: tenant, table: table, key: after, limit: limit}
	if table == s.unavailableTable {
		return nil, status.Error(codes.Unavailable, "table unavailable")
	}
	if len(s.page) == 0 || after == s.page[len(s.page)-1].Key {
		return nil, nil
	}
	return s.page, nil
}

func TestPluginStorageRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	schema := StorageSchema{Version: 3, Tables: []StorageTable{
		{Name: "checkpoints", Columns: []StorageColumn{{Name: "position", Type: "integer", Required: true}, {Name: "metadata", Type: "json"}}},
		{Name: "notes", Columns: []StorageColumn{{Name: "text", Type: "text", Required: true}}},
	}}
	provider := &storageTestProvider{schema: schema, opened: make(chan Storage, 1)}
	host := dialStoragePlugin(t, provider)
	if got, err := host.DescribeStorage(ctx); err != nil || !reflect.DeepEqual(got, schema) {
		t.Fatalf("DescribeStorage returned %+v, %v", got, err)
	}
	const tenant = "9a4b7572-f706-4d64-9b0d-ac2cacc1ddc8"
	const table = "checkpoints"
	page := []StorageRecord{
		{Key: "batch-02", Values: json.RawMessage(`{"position":9223372036854775807,"metadata":{"region":"eu"}}`)},
		{Key: "batch-03", Values: json.RawMessage(`{"position":0,"metadata":null}`)},
	}
	last := page[len(page)-1]
	backend := &recordingStorage{requests: make(chan storageRequest, 16), page: []StorageRecord{last}, unavailableTable: "notes", protectedKey: last.Key}
	initCtx, endInit := context.WithCancel(ctx)
	err := host.ConnectStorage(initCtx, backend)
	endInit() // Plugins keep using the handle after initialization returns.
	if err != nil {
		t.Fatal(err)
	}
	var store Storage
	select {
	case store = <-provider.opened:
	default:
		t.Fatal("ConnectStorage returned without opening the plugin's storage handle")
	}

	first := page[0]
	if err := store.Put(ctx, tenant, table, first.Key, first.Values); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(ctx, tenant, table, first.Key); err != nil || !slices.Equal(got, first.Values) {
		t.Fatalf("Get returned %s, %v", got, err)
	}
	if got, err := store.Get(ctx, tenant, table, "missing"); status.Code(err) != codes.NotFound || got != nil {
		t.Fatalf("Get missing row returned %s, %v", got, err)
	}
	for _, limit := range []int{0, 25} {
		if got, err := store.List(ctx, tenant, table, "batch-01", limit); err != nil || !reflect.DeepEqual(got, page) {
			t.Fatalf("List with limit %d returned %+v, %v", limit, got, err)
		}
	}
	if got, err := store.List(ctx, tenant, table, last.Key, 25); err != nil || len(got) != 0 {
		t.Fatalf("List after the last key returned %+v, %v", got, err)
	}
	if got, err := store.List(ctx, tenant, "notes", "", 0); status.Code(err) != codes.Unavailable || got != nil {
		t.Fatalf("List on unavailable table returned %+v, %v", got, err)
	}
	for _, limit := range []int{-1, 26, math.MaxInt} {
		if _, err := store.List(ctx, tenant, table, "", limit); status.Code(err) != codes.InvalidArgument {
			t.Fatalf("List with limit %d returned %v", limit, err)
		}
	}
	const invalidRow = `{"position":`
	if err := store.Put(ctx, tenant, table, last.Key, json.RawMessage(invalidRow)); status.Code(err) != codes.InvalidArgument || status.Convert(err).Message() != "invalid row JSON" {
		t.Fatalf("invalid replacement returned %v", err)
	}
	if err := store.Delete(ctx, tenant, table, last.Key); status.Code(err) != codes.PermissionDenied || status.Convert(err).Message() != "checkpoint is protected" {
		t.Fatalf("protected delete returned %v", err)
	}
	if got, err := store.Get(ctx, tenant, table, last.Key); err != nil || !slices.Equal(got, last.Values) {
		t.Fatalf("checkpoint after refused changes = %s, %v", got, err)
	}
	if err := store.Delete(ctx, tenant, table, first.Key); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(ctx, tenant, table, first.Key); status.Code(err) != codes.NotFound || got != nil {
		t.Fatalf("deleted checkpoint = %s, %v", got, err)
	}

	want := []storageRequest{
		{method: "put", tenant: tenant, table: table, key: first.Key, values: string(first.Values)},
		{method: "get", tenant: tenant, table: table, key: first.Key},
		{method: "get", tenant: tenant, table: table, key: "missing"},
		{method: "list", tenant: tenant, table: table, key: "batch-01", limit: 0},
		{method: "list", tenant: tenant, table: table, key: "batch-01", limit: 25},
		{method: "list", tenant: tenant, table: table, key: last.Key, limit: 25},
		{method: "list", tenant: tenant, table: "notes"},
		{method: "put", tenant: tenant, table: table, key: last.Key, values: invalidRow},
		{method: "delete", tenant: tenant, table: table, key: last.Key},
		{method: "get", tenant: tenant, table: table, key: last.Key},
		{method: "delete", tenant: tenant, table: table, key: first.Key},
		{method: "get", tenant: tenant, table: table, key: first.Key},
	}
	if len(backend.requests) != len(want) {
		t.Fatalf("host received %d storage calls, want %d", len(backend.requests), len(want))
	}
	for _, expected := range want {
		if got := <-backend.requests; got != expected {
			t.Errorf("host received %+v, want %+v", got, expected)
		}
	}
}

func TestPluginStorageReportsInitializationErrors(t *testing.T) {
	t.Run("manifest unavailable", func(t *testing.T) {
		host := dialStoragePlugin(t, &storageTestProvider{describeErr: status.Error(codes.Unavailable, "manifest unavailable")})
		if _, err := host.DescribeStorage(t.Context()); status.Code(err) != codes.Unavailable {
			t.Fatalf("DescribeStorage returned %v", err)
		}
	})
	t.Run("provider refuses storage", func(t *testing.T) {
		host := dialStoragePlugin(t, &storageTestProvider{openErr: status.Error(codes.FailedPrecondition, "checkpoint version unavailable")})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if err := host.ConnectStorage(ctx, &recordingStorage{}); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("ConnectStorage returned %v", err)
		}
	})
	t.Run("reverse endpoint missing", func(t *testing.T) {
		provider := &storageTestProvider{opened: make(chan Storage, 1)}
		broker := dialStoragePlugin(t, provider).(*storageConnector).broker
		// An unadvertised ID must time out before the provider sees a handle.
		// The test clock advances the broker's discovery timeout immediately.
		synctest.Test(t, func(t *testing.T) {
			manifest := &storageManifestServer{broker: broker, impl: provider}
			reply, err := manifest.ConnectStorage(t.Context(), &proto.StorageConnectRequest{BrokerId: broker.NextId()})
			if err == nil || reply != nil || len(provider.opened) != 0 {
				t.Fatalf("missing storage endpoint returned %+v, err %v, handles opened %d", reply, err, len(provider.opened))
			}
		})
	})
}
