// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build grpc

package transcode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	refv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestDescriptorSetRejectsOversizedFileBeforeDecode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oversized.pb")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxDescriptorSetBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadRoutesFromFile(path); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("oversized descriptor result = %v", err)
	}
}

func TestDescriptorIdentityTracksLoadedMethods(t *testing.T) {
	firstFile := echoFileDescriptorProto(t)
	secondFile := proto.Clone(firstFile).(*descriptorpb.FileDescriptorProto)
	secondFile.Name = proto.String("other/echo.proto")
	secondFile.Package = proto.String("other")
	secondFile.Service[0].Method[0].InputType = proto.String(".other.EchoRequest")
	secondFile.Service[0].Method[0].OutputType = proto.String(".other.EchoReply")
	set := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{
		firstFile, secondFile,
	}}
	path := filepath.Join(t.TempDir(), "descriptors.pb")
	load := func() string {
		t.Helper()
		raw, err := proto.Marshal(set)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		_, identity, err := loadRoutesFromFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return identity
	}
	first := load()
	set.File[0], set.File[1] = set.File[1], set.File[0]
	if got := load(); got != first {
		t.Fatal("descriptor file ordering changed the serving identity")
	}
	for range 50 {
		if got := load(); got != first {
			t.Fatal("descriptor registry iteration changed the input identity")
		}
	}
	set.File[1].Service[0].Method[0].Name = proto.String("Changed")
	if got := load(); got == first {
		t.Fatal("changed loaded descriptor retained its old identity")
	}
}

func TestDescriptorIdentityTracksDuplicateFileWinner(t *testing.T) {
	first := echoFileDescriptorProto(t)
	first.Name = proto.String("duplicate")
	first.Service[0].Method[0].Name = proto.String("EchoA")
	second := proto.Clone(first).(*descriptorpb.FileDescriptorProto)
	second.Service[0].Method[0].Name = proto.String("EchoB")
	makeSet := func(order string) *descriptorpb.FileDescriptorSet {
		t.Helper()
		set := &descriptorpb.FileDescriptorSet{}
		for _, name := range strings.Fields(order) {
			switch name {
			case "A":
				set.File = append(set.File, first)
			case "B":
				set.File = append(set.File, second)
			default:
				set.File = append(set.File, &descriptorpb.FileDescriptorProto{Name: proto.String(name)})
			}
		}
		return set
	}
	orders := []string{
		"20 12 21 07 24 06 13 26 00 18 11 27 15 09 A 10 02 25 23 22 16 04 01 19 14 03 29 08 B 17 05 28",
		"00 25 B 01 07 02 A 22 13 16 12 17 11 24 27 19 06 15 04 28 14 29 08 05 10 09 03 23 20 26 18 21",
	}
	var identities []string
	for i, order := range orders {
		routes, identity, err := routesAndIdentity(makeSet(order))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"EchoB", "EchoA"}[i]
		if len(routes) == 0 || string(routes[0].method.Name()) != want {
			t.Fatalf("duplicate file winner = %v, want %s", routes, want)
		}
		identities = append(identities, identity)
	}
	if identities[0] == identities[1] {
		t.Fatal("different last-wins descriptors have the same serving identity")
	}
}

func TestReflectionDescriptorBudgetIsCumulative(t *testing.T) {
	raw, err := proto.Marshal(&descriptorpb.FileDescriptorProto{Name: proto.String("test.proto")})
	if err != nil {
		t.Fatal(err)
	}
	resp := &refv1.FileDescriptorResponse{FileDescriptorProto: [][]byte{raw}}
	f := &reflectionFiles{collected: make(map[string]*descriptorpb.FileDescriptorProto), seen: make(map[string]bool), bytes: maxDescriptorSetBytes - len(raw)}
	if err := f.add(resp); err != nil {
		t.Fatalf("descriptor at limit rejected: %v", err)
	}
	if err := f.add(resp); err == nil || !strings.Contains(err.Error(), "exceed") {
		t.Fatalf("second reflection reply bypassed aggregate limit: %v", err)
	}
}
