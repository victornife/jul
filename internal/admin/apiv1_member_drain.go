// Copyright 2027 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"jul/internal/adminapi"
	"jul/internal/rbac"
	"jul/internal/upstream"
)

func (s *Server) handleV1MemberDrain(w http.ResponseWriter, r *http.Request) {
	if s.deps.MemberDrain == nil || s.deps.StartMemberDrain == nil || s.deps.CancelMemberDrain == nil {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeNotImplemented, "Member drain operations are unavailable."))
		return
	}
	name := r.PathValue("name")
	pin := func() func() {
		if s.deps.TryPinServingPublication != nil {
			return s.deps.TryPinServingPublication()
		}
		return func() {}
	}

	if r.Method == http.MethodGet {
		q, qerr := url.ParseQuery(r.URL.RawQuery)
		addresses := q["address"]
		if qerr != nil || len(q) != 1 || len(addresses) != 1 || addresses[0] == "" {
			writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest, "Exactly one member address is required."))
			return
		}
		release := pin()
		if release == nil {
			writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence, "A serving publication is in progress."))
			return
		}
		status, err := s.deps.MemberDrain(name, addresses[0])
		release()
		writeMemberDrainResult(w, r, status, err)
		return
	}
	if !requireExternalMethod(w, r, http.MethodPost) {
		return
	}
	var input adminapi.MemberDrainRequest
	body, apiErr := readV1JSON(w, r, &input)
	if apiErr != nil {
		writeAPIError(w, r, apiErr)
		return
	}
	if !uniqueMemberDrainJSON(body) || input.Address == "" || input.Generation == "" {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest, "Member address and generation are required."))
		return
	}
	// Pin the actual serving publication, not editable/persisted configuration.
	// This intentionally works in file-owned mode without altering the file.
	// Parse potentially slow request input and authorize before pinning. An
	// immutable auth snapshot must still be current once the pin is held.
	auth := s.currentAuth()
	if !s.verifyLiveCachePermission(w, r, rbac.ConfigApply) {
		return
	}
	if input.Mode == upstream.MemberDrainForce {
		if auth.mode == authModeOpen {
			s.writeUnauthenticated(w, r, "Forced drain requires authenticated access.")
			return
		}
		if !s.verifyLiveCachePermission(w, r, rbac.UpstreamForceDrain) {
			return
		}
	}
	release := pin()
	if release == nil {
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence, "A serving publication is in progress."))
		return
	}
	if s.currentAuth() != auth {
		release()
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence, "Serving authorization changed; refresh status."))
		return
	}
	var status upstream.MemberDrainStatus
	var err error
	switch input.Mode {
	case "cancel":
		if input.Operation == "" || input.DrainTimeout != "" || input.ConfirmForce {
			err = upstream.ErrDrainRequest
			break
		}
		status, err = s.deps.CancelMemberDrain(name, input.Address, input.Generation, input.Operation)
	case upstream.MemberDrainObserve, upstream.MemberDrainForce:
		if (input.Mode == upstream.MemberDrainObserve && input.Operation != "") || input.ConfirmForce != (input.Mode == upstream.MemberDrainForce) {
			err = upstream.ErrDrainRequest
			break
		}
		wait, parseErr := time.ParseDuration(input.DrainTimeout)
		if parseErr != nil || wait <= 0 || wait > upstream.MemberDrainMaximumWait {
			err = upstream.ErrDrainRequest
			break
		}
		status, err = s.deps.StartMemberDrain(name, input.Address, input.Generation, input.Mode, wait, input.Operation)
	default:
		err = upstream.ErrDrainRequest
	}
	release()
	// Never block configuration publication during audit or network output.
	// Never record raw body/address or user-controlled mode in the audit detail.
	if err != nil {
		s.recordAudit(r, "upstream.member_drain", "upstream_member", "rejected", "invalid_or_stale_operation")
	} else {
		network, address := upstream.ParseSocketAddress(input.Address)
		target := s.deps.EffectiveVersions.Digest("member-drain-target-v1", []byte(name+"\x00"+network+"\x00"+address))
		action := input.Mode
		if input.Mode == upstream.MemberDrainForce && input.Operation != "" {
			action = "escalate"
		}
		s.recordAuditResource(r, "upstream.member_drain", "upstream_member", status.Operation, "ok", action+":"+status.State+" target="+target+" generation="+status.Generation)
	}
	writeMemberDrainResult(w, r, status, err)
}

// The shared JSON binder rejects unknown fields, but encoding/json accepts
// duplicate (including case-variant) keys. A destructive operation must have
// exactly one interpretation of every field, including force confirmation.
func uniqueMemberDrainJSON(body []byte) bool {
	d := json.NewDecoder(bytes.NewReader(body))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return false
		}
		canonical := strings.ToLower(name)
		if seen[canonical] || name != canonical {
			return false
		}
		seen[canonical] = true
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return false
		}
	}
	last, err := d.Token()
	return err == nil && last == json.Delim('}')
}

func writeMemberDrainResult(w http.ResponseWriter, r *http.Request, status upstream.MemberDrainStatus, err error) {
	if err == nil {
		writeAPIJSON(w, http.StatusOK, adminapi.MemberDrainStatus(status))
		return
	}
	switch {
	case errors.Is(err, upstream.ErrDrainMember):
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeNotFound, "No unambiguous supported serving member in maintenance."))
	case errors.Is(err, upstream.ErrDrainGeneration), errors.Is(err, upstream.ErrDrainConflict):
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeStaleEvidence, "Member generation or operation changed; refresh status."))
	case errors.Is(err, upstream.ErrDrainRequest):
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInvalidRequest, "Invalid bounded drain operation."))
	default:
		writeAPIError(w, r, adminapi.Errorf(adminapi.CodeInternalError, "Member drain operation failed."))
	}
}
