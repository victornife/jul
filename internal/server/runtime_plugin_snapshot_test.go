// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package server

import (
	"testing"

	"jul/internal/config"
	"jul/internal/upstream"
)

func TestLiveSnapshotPluginIdentityBelongsToGeneration(t *testing.T) {
	s := &Server{}
	a, b := &config.Config{}, &config.Config{}
	s.runtimeState.Store(&runtimeState{EffectiveConfig: a, Generation: 1, PluginModules: map[string]string{"page": "digest-A"}})
	first := s.LiveSnapshot()
	first.PluginModules["page"] = "tampered"
	if got := s.LiveSnapshot(); got.PluginModules["page"] != "digest-A" || got.EffectiveConfig != a || got.Generation != 1 {
		t.Fatalf("snapshot copy changed live identity: %+v", got)
	}
	s.runtimeState.Store(&runtimeState{EffectiveConfig: b, Generation: 2, PluginModules: map[string]string{"page": "digest-B"}})
	if got := s.LiveSnapshot(); got.PluginModules["page"] != "digest-B" || got.EffectiveConfig != b || got.Generation != 2 {
		t.Fatalf("new snapshot mixed generations: %+v", got)
	}
	if first.EffectiveConfig != a || first.Generation != 1 {
		t.Fatal("later publication mutated captured baseline")
	}
}

func TestReadPoolHealthFencesServingPublication(t *testing.T) {
	s := &Server{}
	key := upstream.PoolSnapshotKey{Name: "origin", Scheme: "http"}
	if _, found, current := s.ReadPoolHealth(1, key, 1); found || current() {
		t.Fatal("an unpublished generation exposed pool evidence")
	}
	pool, err := upstream.NewPool(config.UpstreamConfig{Name: key.Name, Strategy: "round_robin",
		Servers: []config.UpstreamServer{{Address: "127.0.0.1:18081"}}}, key.Scheme)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s.handlers.Store(&handlerGen{genID: 1, snapshots: upstream.SnapshotMap{key: pool.Snapshot()}})
	view, found, current := s.ReadPoolHealth(1, key, 1)
	if !found || !current() || view.Total != 1 || len(view.Members) != 1 {
		t.Fatalf("wrong serving pool view: %+v", view)
	}
	s.handlers.Store(&handlerGen{genID: 2})
	if current() {
		t.Fatal("retired pool can still establish eligibility")
	}
	if _, found, current := s.ReadPoolHealth(1, key, 1); found || current() {
		t.Fatal("a stale generation exposed pool evidence")
	}
	if _, found, current := s.ReadPoolHealth(2, key, 1); found || !current() {
		t.Fatal("a missing pool was not bound to the current generation")
	}
}
