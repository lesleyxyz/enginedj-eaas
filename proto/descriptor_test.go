package proto_test

import (
	"os"
	"testing"

	enginelibraryv1 "enginedj-eaas/gen/enginelibrary/v1"
	networktrustv1 "enginedj-eaas/gen/networktrust/v1"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/google/go-cmp/cmp"
)

// TestDescriptorsMatchEngineDJ proves the generated schema is the one Engine DJ
// was compiled with: testdata holds the FileDescriptorProtos extracted from
// Engine DJ.exe 5.1.0 and EngineDJ-5.4.0.exe (re/tools/descdump). protoc
// embeds descriptors in C++ without json_name or source info, so those are
// cleared before comparing.
func TestDescriptorsMatchEngineDJ(t *testing.T) {
	for _, v := range []string{"5.1.0", "5.4.0"} {
		t.Run(v, func(t *testing.T) { checkDescriptors(t, "testdata/enginedj-"+v+"-descriptors.binpb") })
	}
}

// TestDescriptorsMatchEngineOS does the same for the player side: the sets
// extracted from /usr/Engine/Engine of the Denon SC LIVE 4 firmware
// (Engine OS 5.0.4 and 5.4.0, SCLIVE4-<version>-Update.img), byte-identical
// to Engine DJ's.
func TestDescriptorsMatchEngineOS(t *testing.T) {
	for _, v := range []string{"5.0.4", "5.4.0"} {
		t.Run(v, func(t *testing.T) { checkDescriptors(t, "testdata/engineos-"+v+"-descriptors.binpb") })
	}
}

func checkDescriptors(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := &descriptorpb.FileDescriptorSet{}
	if err := proto.Unmarshal(raw, want); err != nil {
		t.Fatal(err)
	}

	generated := map[string]protoreflect.FileDescriptor{
		"library.proto":               enginelibraryv1.File_library_proto,
		"events.proto":                enginelibraryv1.File_events_proto,
		"service.proto":               enginelibraryv1.File_service_proto,
		"network_trust_service.proto": networktrustv1.File_network_trust_service_proto,
	}
	if len(want.File) != len(generated) {
		t.Fatalf("ground truth has %d files, generated %d", len(want.File), len(generated))
	}
	for _, expected := range want.File {
		fd, ok := generated[expected.GetName()]
		if !ok {
			t.Errorf("no generated file for %s", expected.GetName())
			continue
		}
		got := protodesc.ToFileDescriptorProto(fd)
		normalize(got)
		normalize(expected)
		if diff := cmp.Diff(expected, got, protocmp.Transform()); diff != "" {
			t.Errorf("%s differs from Engine DJ (-engine dj +generated):\n%s", expected.GetName(), diff)
		}
	}
}

func normalize(fd *descriptorpb.FileDescriptorProto) {
	fd.SourceCodeInfo = nil
	var messages func([]*descriptorpb.DescriptorProto)
	messages = func(list []*descriptorpb.DescriptorProto) {
		for _, m := range list {
			for _, f := range m.Field {
				f.JsonName = nil
			}
			messages(m.NestedType)
		}
	}
	messages(fd.MessageType)
}
