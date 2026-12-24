// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"net/http"
	"testing"
	"time"

	"jul/internal/adminapi"
	"jul/internal/config"
	"jul/internal/inspection"
	"jul/internal/observability"
	"jul/internal/rbac"
	"jul/internal/server"
)

func TestDiagnosePressureScopeAndPublication(t *testing.T) {
	f := newDiagnoseFixture()
	deps := f.deps()
	live := deps.LiveSnapshot()
	live.ActivationID = 4
	listen := f.cfg.Servers[0].Listen
	live.Listeners = map[string]server.BoundListenerInfo{listen: {}}
	deps.LiveSnapshot = func() server.LiveSnapshot { return live }
	var reads int
	var publishing bool
	deps.TryPinServingPublication = func() func() {
		if publishing {
			return nil
		}
		return func() {}
	}
	var sample observability.ProcessCapacity
	var inspectionSample inspection.Snapshot
	deps.ProcessCapacity = func() observability.ProcessCapacity {
		reads++
		return sample
	}
	deps.InspectionSnapshot = func() inspection.Snapshot { return inspectionSample }
	s := newTestServer(t, config.AdminConfig{}, deps)
	for _, body := range []string{
		`{"question":"pressure","listen":"127.0.0.1:80"}`,
		`{"question":"pressure","request_id":"irrelevant"}`,
		`{"question":"admission","listen":"https://localhost:80"}`,
		`{"question":"admission","listen":"127.0.0.1:80","route_id":"no-route"}`,
	} {
		if code, _, raw := diagnoseRequest(t, s, body, t.Context()); code != http.StatusBadRequest {
			t.Fatalf("invalid scope returned %d: %s", code, raw)
		}
	}
	statusOnly := rbac.WithIdentity(t.Context(), rbac.Identity{
		Principal: "status", Permissions: []rbac.Permission{rbac.StatusRead},
	})
	for _, body := range []string{
		`{"question":"pressure","target":{"boot_id":"mismatch"}}`,
		`{"question":"admission","listen":"127.0.0.1:80"}`,
	} {
		_, d, _ := diagnoseRequest(t, s, body, statusOnly)
		if d.Code != adminapi.DiagnosisPermissionDenied || d.Pressure != nil || d.Admission != nil || reads != 0 {
			t.Fatalf("denied read resolved evidence: %+v", d)
		}
	}
	for _, tt := range []struct {
		address, transportState string
	}{
		{listen, "capability_unavailable"},
		{"127.0.0.1:59111", ""},
	} {
		status, d, _ := diagnoseRequest(t, s, `{"question":"admission","listen":"`+tt.address+`"}`, t.Context())
		if status != http.StatusOK || d.Code != adminapi.DiagnosisObservationUnavailable || d.Scope.RouteID != "" {
			t.Fatalf("unexpected listener response: %d %+v", status, d)
		}
		if tt.transportState == "" {
			if d.Admission != nil {
				t.Fatalf("unbound address with evidence: %+v", d.Admission)
			}
		} else if d.Admission == nil || d.Admission.Transports[1].State != tt.transportState ||
			d.Admission.Transports[0].Queue != nil {
			t.Fatalf("unavailable owner became a zero: %+v", d.Admission)
		}
	}
	const pressure = `{"question":"pressure"}`
	sample = observability.ProcessCapacity{SampledAt: time.Now(), DescriptorKind: "handles", Descriptors: new(uint64(0))}
	_, d, _ := diagnoseRequest(t, s, pressure, t.Context())
	if d.Code != adminapi.DiagnosisPressureSampled || d.Pressure == nil || d.Pressure.Inspection != nil ||
		d.Pressure.Process.DescriptorState != "limit_unavailable" || d.Pressure.Process.DescriptorHeadroom != nil ||
		d.Pressure.Process.OpenDescriptors == nil || *d.Pressure.Process.OpenDescriptors != 0 {
		t.Fatalf("measured zero or unavailable denominator lost: %+v", d.Pressure)
	}
	sample = observability.ProcessCapacity{SampledAt: time.Now(), DescriptorKind: "file_descriptors", Limit: new(uint64(100))}
	_, d, _ = diagnoseRequest(t, s, pressure, t.Context())
	if p := d.Pressure.Process; p.DescriptorState != "measurement_unavailable" || p.DescriptorLimit == nil || p.DescriptorHeadroom != nil {
		t.Fatalf("limit mistaken for actual usage: %+v", p)
	}
	sample.Descriptors = new(uint64(80))
	inspectionSample = inspection.Snapshot{LimitsVersion: 6, Limits: inspection.Limits{Mode: inspection.Enforce}}
	inspectionSample.Usage[0] = 42
	inspectionSample.Rejections[inspection.RejectEvaluation] = [2]uint64{2, 1}
	_, d, _ = diagnoseRequest(t, s, pressure, t.Context())
	if p, i := d.Pressure.Process, d.Pressure.Inspection; p.DescriptorState != "near_limit" || *p.DescriptorHeadroom != 20 ||
		i == nil || i.LimitsVersion != 6 || i.UsedBytes != 42 || i.Decisions[2] != (adminapi.DiagnosisInspectionDecision{
		Reason: string(inspection.EvaluationSaturated), Refused: 2, WouldRefuse: 1,
	}) {
		t.Fatalf("capacity and decisions did not project independently: %+v %+v", p, i)
	}
	publishing = true
	_, d, _ = diagnoseRequest(t, s, pressure, t.Context())
	if d.Code != adminapi.DiagnosisStaleGeneration || d.Pressure != nil || d.Provenance.EvidenceReads != 0 {
		t.Fatalf("pressure result escaped publication fence: %+v", d)
	}
}
