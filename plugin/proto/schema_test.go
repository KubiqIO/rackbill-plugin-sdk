package proto_test

import (
	"cmp"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bufbuild/protocompile"
	"github.com/bufbuild/protocompile/linker"
	legacy "github.com/golang/protobuf/descriptor"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	_ "rackbill.com/sdk/plugin/proto"
)

const pluginProtoPackage = "rackbill.plugin.v1"

func transferMessage(t *testing.T, from, to proto.Message) {
	t.Helper()
	wire, err := proto.Marshal(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := proto.Unmarshal(wire, to); err != nil {
		t.Fatal(err)
	}
}

func pluginMessageTypes(t *testing.T) []protoreflect.MessageType {
	t.Helper()
	var messages []protoreflect.MessageType
	protoregistry.GlobalTypes.RangeMessages(func(mt protoreflect.MessageType) bool {
		d := mt.Descriptor()
		if d.ParentFile().Package() == pluginProtoPackage && !d.IsMapEntry() {
			messages = append(messages, mt)
		}
		return true
	})
	if len(messages) == 0 {
		t.Fatal("the Go registry has no plugin messages")
	}
	slices.SortFunc(messages, func(a, b protoreflect.MessageType) int {
		return cmp.Compare(a.Descriptor().FullName(), b.Descriptor().FullName())
	})
	return messages
}

func compilePublishedProtos(t *testing.T) linker.Files {
	t.Helper()
	root := filepath.Join("..", "..")
	paths, err := fs.Glob(os.DirFS(root), "plugin/proto/*.proto")
	if err != nil || len(paths) == 0 {
		t.Fatalf("find SDK protobuf sources: %v, files %v", err, paths)
	}
	compiler := protocompile.Compiler{Resolver: &protocompile.SourceResolver{ImportPaths: []string{root}}}
	sources, err := compiler.Compile(t.Context(), paths...)
	if err != nil {
		t.Fatal(err)
	}
	return sources
}

func TestPublishedProtoSourcesMatchGoBindings(t *testing.T) {
	// A non-Go plugin compiles the published sources. Go consumers get the
	// descriptors embedded in the checked-in bindings. Compare both views.
	sources := compilePublishedProtos(t)
	if n := protoregistry.GlobalFiles.NumFilesByPackage(pluginProtoPackage); n != len(sources) {
		t.Errorf("the Go registry has %d plugin files for %d published sources", n, len(sources))
	}
	for _, source := range sources {
		t.Run(source.Path(), func(t *testing.T) {
			registered, err := protoregistry.GlobalFiles.FindFileByPath(source.Path())
			if err != nil {
				t.Fatal(err)
			}
			if source.Package() != pluginProtoPackage || !proto.Equal(protodesc.ToFileDescriptorProto(source), protodesc.ToFileDescriptorProto(registered)) {
				t.Fatalf("%s and its generated Go binding describe different contracts", source.Path())
			}
		})
	}
}

func TestLegacyGoMessageDescriptors(t *testing.T) {
	// Older Go plugins obtain a compressed file descriptor and a message
	// index through the v1 API. Type discovery must work with no instance.
	for _, mt := range pluginMessageTypes(t) {
		message := mt.Zero().Interface()
		modern := message.ProtoReflect().Descriptor()
		file, descriptor := legacy.MessageDescriptorProto(protoadapt.MessageV1Of(message))
		if file.GetName() != modern.ParentFile().Path() || !proto.Equal(descriptor, protodesc.ToDescriptorProto(modern)) {
			t.Errorf("legacy discovery for %s returned %s in %s", modern.FullName(), descriptor.GetName(), file.GetName())
		}
	}
}
