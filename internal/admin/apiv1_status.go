// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"

	"jul/internal/adminapi"
	"jul/internal/buildcaps"
	"jul/internal/configcontract"
	"jul/internal/inspection"
	"jul/internal/rbac"
	"jul/internal/server"
)

// externalEndpointList is derived from Catalog after the v1 write closure has
// finished augmenting it. It is immutable after package initialization.
var externalEndpointList []adminapi.EndpointAvailability

func (s *Server) handleV1Status(w http.ResponseWriter, r *http.Request) {
	if !requireExternalMethod(w, r, http.MethodGet) {
		return
	}
	live := s.liveSnapshot()
	out := s.readV1Status(live)
	var err error
	out.Inspection, err = s.currentInspectionStatus(r, live)
	if err != nil {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInternalError,
			"could not report plugin guest capacity: %v", err))
		return
	}
	if permission := s.askJulHandoffPermission(r); permission != "" && !live.ActivatedAt.IsZero() {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set(adminapi.DiagnosisAskJulHandoffHeader, permission)
		w.Header().Set(adminapi.DiagnosisHandoffGenerationHeader, strconv.FormatUint(live.Generation, 10))
		w.Header().Set(adminapi.DiagnosisHandoffActivatedHeader, live.ActivatedAt.UTC().Format(time.RFC3339Nano))
	}
	writeAPIJSON(w, http.StatusOK, out)
}

func (s *Server) readV1Status(live server.LiveSnapshot) adminapi.StatusResponse {
	authority := s.currentAuthority()
	out := adminapi.StatusResponse{
		APIVersion:      adminapi.APIVersion,
		Ready:           s.dataPlaneReady(),
		ServingVersion:  s.servingVersionOf(live),
		AuthorityState:  authorityState(authority),
		Drift:           driftState(authority),
		PendingRestart:  s.pendingRestartState(),
		LastApply:       s.lastApplySummary(),
		BootID:          s.bootID(),
		LedgerRetention: s.ledgerRetention(),
	}
	out.PersistedVersion = authority.DiskVersion
	return out
}

func (s *Server) currentInspectionStatus(r *http.Request, live server.LiveSnapshot) (*adminapi.InspectionStatus, error) {
	if s.deps.InspectionSnapshot == nil {
		return nil, nil
	}
	snapshot := s.deps.InspectionSnapshot()
	guestCapacity := adminapi.InspectionPluginGuestCapacity{}
	guestCapacityAvailable := false
	if s.deps.InspectionPluginGuestCapacity != nil {
		var err error
		guestCapacity, err = s.deps.InspectionPluginGuestCapacity()
		if err != nil {
			return nil, err
		}
		guestCapacityAvailable = true
	}
	result := inspectionStatus(snapshot, guestCapacity, guestCapacityAvailable)
	if snapshot.Limits.MinimumKnown && live.EffectiveConfig != nil &&
		snapshot.Limits.MinimumGeneration == live.Generation {
		result.MinimumRequestBytes = &snapshot.Limits.MinimumBytes
		if id, ok := rbac.IdentityFromContext(r.Context()); !ok || id.Has(rbac.ConfigRead) {
			var serverIndex, locationIndex uint64
			if n, _ := fmt.Sscanf(snapshot.Limits.MinimumRoute, "servers[%d].locations[%d]", &serverIndex, &locationIndex); n == 2 {
				result.MinimumRequestRoute = fmt.Sprintf("servers[%d].locations[%d]", serverIndex, locationIndex)
			}
		}
	}
	return result, nil
}

func inspectionStatus(snapshot inspection.Snapshot, guestCapacity adminapi.InspectionPluginGuestCapacity, guestCapacityAvailable bool) *adminapi.InspectionStatus {
	limits := snapshot.Limits
	var guestMaxBytes, guestLiveInstances, guestMaxInstances *uint64
	if guestCapacityAvailable {
		guestMaxBytes = &guestCapacity.MaxPermittedBytes
		guestLiveInstances = &guestCapacity.LiveInstances
		guestMaxInstances = &guestCapacity.MaxInstances
	}
	return &adminapi.InspectionStatus{
		Configured: adminapi.InspectionConfiguredLimits{
			Mode:                     string(limits.Mode),
			MaxBufferedBytes:         limits.MaxBytes,
			MaxResponseHeaderBytes:   limits.MaxResponseHeaderBytes,
			MaxConcurrentEvaluations: limits.ConfiguredEvaluationSlots,
			EvaluationQueueTimeout:   limits.EvaluationQueueTimeout.String(),
			BodyTimeout:              limits.BodyTimeout.String(),
		},
		Effective: adminapi.InspectionEffectiveLimits{
			Mode:                     string(limits.Mode),
			MaxBufferedBytes:         limits.MaxBytes,
			MaxResponseHeaderBytes:   limits.MaxResponseHeaderBytes,
			MaxConcurrentEvaluations: limits.EvaluationSlots,
			EvaluationQueueTimeout:   limits.EvaluationQueueTimeout.String(),
			BodyTimeout:              limits.BodyTimeout.String(),
		},
		Usage: adminapi.InspectionUsage{
			BaseBytes:     snapshot.Usage[inspection.BaseBytes],
			BufferBytes:   snapshot.Usage[inspection.BufferBytes],
			WAFStateBytes: snapshot.Usage[inspection.WAFStateBytes],
			AuditBytes:    snapshot.Usage[inspection.AuditBytes],
		},
		AuditOutput: adminapi.InspectionAuditOutput{
			InFlightCalls:  snapshot.AuditOutput.InFlight,
			AbandonedCalls: snapshot.AuditOutput.Abandoned,
			AbandonedBytes: snapshot.AuditOutput.AbandonedBytes,
			MaxCalls:       snapshot.AuditOutput.MaxEntries,
			MaxBytes:       snapshot.AuditOutput.MaxBytes,
			Drops:          snapshot.AuditOutput.Drops,
		},
		ActiveLeases:                      snapshot.ActiveLeases,
		ActiveEvaluations:                 snapshot.ActiveEvaluations,
		WaitingEvaluations:                snapshot.WaitingEvaluations,
		Draining:                          snapshot.Draining,
		RequestPathIntegration:            "partial",
		BaseChargeBytes:                   limits.BaseChargeBytes,
		BaseChargeScope:                   "governor lease/context scaffolding only; excludes request buffers, plugin/WAF state, protocol and process memory",
		PluginGuestMaxBytes:               guestMaxBytes,
		PluginGuestReservedBytes:          snapshot.GuestCapacity.ReservedBytes,
		PluginGuestCapacityLimitBytes:     limits.MaxGuestCapacityBytes,
		PluginGuestFailedTeardowns:        snapshot.GuestCapacity.FailedTeardowns,
		PluginGuestAdmissionBlockedReason: snapshot.GuestCapacity.AdmissionBlockedReason,
		PluginGuestLiveInstances:          guestLiveInstances,
		PluginGuestMaxInstances:           guestMaxInstances,
		PluginGuestActualBytes:            nil,
		PluginGuestActualBytesState:       "unavailable_engine_measurement",
		PluginGuestReservationScope:       "logical managed-instance capacity; excludes engine-internal retained references and is not RSS/heap",
		EvaluationHeadroomEstimateBytes:   nil,
		EvaluationHeadroomEstimateState:   "not_calibrated",
	}
}

func (s *Server) handleV1Capabilities(w http.ResponseWriter, r *http.Request) {
	if !requireExternalMethod(w, r, http.MethodGet) {
		return
	}
	writeAPIJSON(w, http.StatusOK, s.readV1Capabilities())
}

func (s *Server) readV1Capabilities() adminapi.CapabilitiesResponse {
	authority := s.currentAuthority()
	return adminapi.CapabilitiesResponse{
		APIVersion:          adminapi.APIVersion,
		ConfigSchemaVersion: configcontract.ContractVersion,
		Build:               s.buildCapabilities(),
		Endpoints:           externalEndpointList,
		ExitCodes:           adminapi.ExitCodes(),
		AuthorityState:      authorityState(authority),
		BootID:              s.bootID(),
		LedgerRetention:     s.ledgerRetention(),
	}
}

// refreshExternalEndpointList derives capability discovery from the final
// external route catalog. It is called by the catalog-closing init function,
// after all v1 write routes and the client-address PATCH have been installed.
func refreshExternalEndpointList() {
	byPattern := map[string]*adminapi.EndpointAvailability{}
	var order []string
	for _, route := range ExternalRoutes() {
		e, ok := byPattern[route.Pattern]
		if !ok {
			e = &adminapi.EndpointAvailability{
				Path:              route.Pattern,
				Available:         true,
				Stability:         route.Stability.String(),
				Permissions:       append([]string(nil), route.Permissions...),
				RequiresConfigRaw: route.RequiresConfigRaw,
				SunsetOn:          route.Sunset,
			}
			byPattern[route.Pattern] = e
			order = append(order, route.Pattern)
		}
		e.Methods = append(e.Methods, route.Method)
	}
	out := make([]adminapi.EndpointAvailability, 0, len(order))
	for _, pattern := range order {
		out = append(out, *byPattern[pattern])
	}
	externalEndpointList = out
}

func authorityState(a ConfigAuthorityStatus) adminapi.AuthorityState {
	return adminapi.AuthorityState{
		ConfigAuthority:          a.Mode,
		ConfigAuthoritySource:    a.Source,
		ConfigState:              a.ConfigState,
		ConfigInconsistentReason: a.InconsistentReason,
	}
}

func driftState(a ConfigAuthorityStatus) adminapi.DriftState {
	return adminapi.DriftState{
		Detected:        a.Drift,
		DetectedAt:      adminapi.Timestamp(a.DriftDetectedAt),
		BaselineVersion: a.BaselineVersion,
		DiskVersion:     a.DiskVersion,
		DiskRawDigest:   a.DiskRawDigest,
		DiskParseError:  a.DiskParseError,
	}
}

func (s *Server) dataPlaneReady() bool {
	if s.deps.Ready == nil {
		return true
	}
	return s.deps.Ready()
}

func (s *Server) liveSnapshot() server.LiveSnapshot {
	if s.deps.LiveSnapshot == nil {
		return server.LiveSnapshot{}
	}
	return s.deps.LiveSnapshot()
}

func (s *Server) servingVersion() string {
	return s.servingVersionOf(s.liveSnapshot())
}

func (s *Server) servingVersionOf(snap server.LiveSnapshot) string {
	if snap.EffectiveConfig == nil {
		return ""
	}
	if snap.EffectiveVersion != "" {
		return snap.EffectiveVersion
	}
	return s.deps.EffectiveVersions.Config(snap.EffectiveConfig)
}

func (s *Server) pendingRestartState() adminapi.PendingRestartState {
	if s.deps.PendingRestart == nil {
		return adminapi.PendingRestartState{}
	}
	st := s.deps.PendingRestart()
	if st == nil {
		return adminapi.PendingRestartState{}
	}
	return adminapi.PendingRestartState{
		Pending:           true,
		State:             st.State,
		StagedAt:          st.StagedAt,
		VersionComparison: st.VersionComparison,
		StagedVersion:     st.StagedVersion,
		PersistedVersion:  st.PersistedVersion,
		ServingVersion:    st.ServingVersion,
		Subsystems:        st.Subsystems,
		DiscardAvailable:  st.DiscardAvailable,
	}
}

func (s *Server) lastApplySummary() *adminapi.ApplySummary {
	if s.deps.LastManagedApply == nil {
		return nil
	}
	last := s.deps.LastManagedApply()
	if last == nil {
		return nil
	}
	return &adminapi.ApplySummary{
		ApplyID:     last.ID,
		State:       string(ManagedApplyTerminal),
		Outcome:     adminapi.ReloadOutcome(last.Outcome),
		Mode:        last.Mode,
		CompletedAt: adminapi.Timestamp(last.CompletedAt),
		Degraded:    degradationsOf(last),
	}
}

func degradationsOf(o *ManagedApplyOutcome) []adminapi.Degradation {
	out := []adminapi.Degradation{}
	if o == nil {
		return out
	}
	if o.HistoryError != "" {
		out = append(out, adminapi.Degradation{Kind: "history_error", Message: o.HistoryError})
	}
	if o.FinalizationError != "" {
		out = append(out, adminapi.Degradation{Kind: "finalization_error", Message: o.FinalizationError})
	}
	return out
}

func (s *Server) bootID() string {
	if s.deps.BootID == nil {
		return s.fallbackBootID
	}
	return s.deps.BootID()
}

func (s *Server) ledgerRetention() adminapi.LedgerRetention {
	minRecords, minAge := defaultManagedApplyMaxTerminal, defaultManagedApplyTTL
	if s.deps.ManagedApplies != nil {
		minRecords, minAge = s.deps.ManagedApplies.RetentionBounds()
	}
	return adminapi.LedgerRetention{
		MinTerminalRecords: minRecords,
		MinAgeSeconds:      int(minAge.Seconds()),
		Policy:             "evict_after_both",
	}
}

func (s *Server) buildCapabilities() buildcaps.Flags {
	if s.deps.BuildCapabilities == nil {
		return buildcaps.Compiled()
	}
	return s.deps.BuildCapabilities()
}

func newBootID() string {
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err == nil {
		return hex.EncodeToString(raw[:])
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%d-%d", os.Getpid(), time.Now().UTC().UnixNano()))
	return hex.EncodeToString(sum[:6])
}
