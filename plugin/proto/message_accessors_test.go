package proto_test

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

func TestGeneratedMessageAccessors(t *testing.T) {
	for _, mt := range pluginMessageTypes(t) {
		if mt.Descriptor().Fields().Len() == 0 {
			continue
		}
		t.Run(string(mt.Descriptor().Name()), func(t *testing.T) {
			checkMessageAccessors(t, mt)
		})
	}
}

func TestResetClearsMessageBeforeReuse(t *testing.T) {
	// A plugin can recycle a request or response between calls for different
	// tenants. A newer peer may also have supplied fields this build cannot name.
	tag := protowire.AppendTag(nil, protowire.MaxValidNumber, protowire.BytesType)
	unknown := protowire.AppendString(tag, "prior call")
	for _, mt := range pluginMessageTypes(t) {
		desc := mt.Descriptor()
		incoming := dynamicpb.NewMessage(desc)
		for i := range desc.Fields().Len() {
			proto.Merge(incoming, accessorPayload(t, desc.Fields().Get(i)))
		}
		incoming.SetUnknown(unknown)
		reused := mt.New().Interface()
		transferMessage(t, incoming, reused)
		v1 := protoadapt.MessageV1Of(reused)
		before := v1.String()
		v1.Reset()

		fresh := mt.New().Interface()
		if !proto.Equal(reused, fresh) || proto.Size(reused) != 0 {
			t.Errorf("%s retained wire data after reset", desc.FullName())
		}
		// Compare the diagnostic with a fresh message without pinning its
		// formatting or treating debug text as a serialization format.
		after, want := v1.String(), protoadapt.MessageV1Of(fresh).String()
		if after != want {
			t.Errorf("%s diagnostic was %q before reset and %q after, want %q", desc.FullName(), before, after, want)
		}
	}
}

func checkMessageAccessors(t *testing.T, mt protoreflect.MessageType) {
	t.Helper()
	empty := reflect.ValueOf(mt.New().Interface())
	goType := empty.Type()
	goFields := make(map[protoreflect.Name]reflect.StructField)
	for _, f := range reflect.VisibleFields(goType.Elem()) {
		if f.Tag.Get("protobuf") != "" {
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			goFields[protoreflect.Name(name)] = f
		}
	}
	fields := mt.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		goField, ok := goFields[field.Name()]
		if !ok {
			t.Errorf("no exported Go field for %s", field.FullName())
			continue
		}
		getter, ok := goType.MethodByName("Get" + goField.Name)
		// Optional scalar fields store presence in a pointer. Their getters
		// return the scalar, just like the getters for implicit-presence fields.
		valueType := goField.Type
		optionalScalar := field.HasOptionalKeyword() && valueType.Kind() == reflect.Pointer && field.Kind() != protoreflect.MessageKind
		if optionalScalar {
			valueType = valueType.Elem()
		}
		if !ok || getter.Type.NumIn() != 1 || getter.Type.NumOut() != 1 || getter.Type.Out(0) != valueType {
			t.Errorf("missing or incompatible Get%s for %s", goField.Name, field.FullName())
			continue
		}
		get := func(receiver reflect.Value) reflect.Value { return getter.Func.Call([]reflect.Value{receiver})[0] }
		if !get(reflect.Zero(goType)).IsZero() || !get(empty).IsZero() {
			t.Errorf("%s must return its proto3 default for both a nil parent and an absent field", getter.Name)
		}

		// Isolating one field also catches crossed boolean capability flags.
		payloads := []*dynamicpb.Message{accessorPayload(t, field)}
		if optionalScalar {
			present := dynamicpb.NewMessage(mt.Descriptor())
			present.Set(field, field.Default())
			payloads = append(payloads, present)
		}
		if field.Kind() == protoreflect.MessageKind && !field.IsList() && !field.IsMap() {
			present := dynamicpb.NewMessage(mt.Descriptor())
			present.Mutable(field) // A present, empty child differs from an absent child.
			payloads = append(payloads, present)
		}
		for _, want := range payloads {
			wire, err := proto.Marshal(want)
			if err != nil {
				t.Fatalf("encode %s: %v", field.FullName(), err)
			}
			in := mt.New().Interface()
			if err := proto.Unmarshal(wire, in); err != nil {
				t.Fatalf("decode %s: %v", field.FullName(), err)
			}
			// Give the getter's actual Go value its field number on a fresh
			// message, so protobuf compares nested data, order and presence
			// directly against the independent descriptor-built payload.
			got := mt.New().Interface()
			target := reflect.ValueOf(got).Elem().FieldByIndex(goField.Index)
			if optionalScalar {
				if !in.ProtoReflect().Has(field) {
					t.Errorf("%s lost field presence", field.FullName())
				}
				target.Set(reflect.New(valueType))
				target = target.Elem()
			}
			target.Set(get(reflect.ValueOf(in)))
			if !proto.Equal(got, want) {
				t.Errorf("%s returned %v, want %v", getter.Name, got, want)
			}
		}
	}
}

func accessorPayload(t *testing.T, field protoreflect.FieldDescriptor) *dynamicpb.Message {
	t.Helper()
	msg := dynamicpb.NewMessage(field.ContainingMessage())
	seed := int64(field.Number()) * 4
	switch {
	case field.IsMap():
		entries := msg.Mutable(field).Map()
		for i := int64(0); i < 2; i++ {
			key := accessorSample(t, field.MapKey(), seed+i).MapKey()
			entries.Set(key, accessorSample(t, field.MapValue(), seed+i+2))
		}
	case field.IsList():
		list := msg.Mutable(field).List()
		list.Append(accessorSample(t, field, seed))
		list.Append(accessorSample(t, field, seed+1))
	default:
		msg.Set(field, accessorSample(t, field, seed))
	}
	return msg
}

func accessorSample(t *testing.T, field protoreflect.FieldDescriptor, seed int64) protoreflect.Value {
	t.Helper()
	switch field.Kind() {
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(true)
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(fmt.Sprintf("%s/%d", field.Name(), seed))
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes([]byte{0, 0xff, byte(seed), byte(seed >> 8)})
	case protoreflect.Int32Kind:
		return protoreflect.ValueOfInt32(-int32(seed))
	case protoreflect.Uint32Kind:
		return protoreflect.ValueOfUint32(1<<31 + uint32(seed))
	case protoreflect.Int64Kind:
		return protoreflect.ValueOfInt64(-(1 << 40) - seed)
	case protoreflect.DoubleKind:
		return protoreflect.ValueOfFloat64(float64(seed) + 0.375)
	case protoreflect.MessageKind:
		child := dynamicpb.NewMessage(field.Message())
		// An unknown child field models an additive change and distinguishes
		// repeated children without recursing through the message graph.
		tag := protowire.AppendTag(nil, protowire.MaxValidNumber, protowire.VarintType)
		child.SetUnknown(protowire.AppendVarint(tag, uint64(seed)))
		return protoreflect.ValueOfMessage(child)
	default:
		t.Fatalf("no accessor sample for %s (%s)", field.FullName(), field.Kind())
		return protoreflect.Value{}
	}
}
