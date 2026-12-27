// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build waf

package waf

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/corazawaf/coraza/v3/types"
	"github.com/corazawaf/coraza/v3/types/variables"

	"jul/internal/clientaddr"
	"jul/internal/config"
	"jul/internal/inspection"
	"jul/internal/middleware"
	"jul/internal/reqdeadline"
	"jul/internal/versionid"
	"jul/internal/websocketx"
)

type detectionOnlyInterrupter interface {
	DetectionOnlyInterruption() *types.Interruption
}

type loggedMatchedRule interface {
	Log() bool
}

type unwrappedTx interface {
	Unwrap() types.Transaction
}

func (f *Firewall) newTransaction() types.Transaction {
	return f.waf.NewTransaction()
}

func requestBodyProcessingFailed(tx types.Transaction) (bool, error) {
	state, ok := txState(tx)
	if !ok || state.Variables() == nil || state.Variables().RequestBodyProcessorError() == nil {
		return false, fmt.Errorf("waf: Coraza request body error state unavailable (%T)", tx)
	}
	return state.Variables().RequestBodyProcessorError().Get() == "1", nil
}

func detectionOnlyInterruption(tx types.Transaction) *types.Interruption {
	cur := tx
	for cur != nil {
		if d, ok := cur.(detectionOnlyInterrupter); ok {
			return d.DetectionOnlyInterruption()
		}
		u, ok := cur.(unwrappedTx)
		if !ok {
			break
		}
		cur = u.Unwrap()
	}
	return nil
}

func interruptionStatus(it *types.Interruption, defaultBlockStatus int) int {
	if defaultBlockStatus < 100 || defaultBlockStatus > 599 {
		defaultBlockStatus = http.StatusForbidden
	}
	if it == nil {
		return defaultBlockStatus
	}
	if it.Status >= 100 && it.Status <= 599 && it.Status != http.StatusOK {
		return it.Status
	}
	return defaultBlockStatus
}

func isBodyLimitInterruption(it *types.Interruption) bool {
	if it == nil {
		return false
	}
	return it.RuleID == 0 && (it.Status == http.StatusRequestEntityTooLarge || it.Status == http.StatusInternalServerError)
}

func verificationRuleMode(tx types.Transaction) string {
	v, ok := innerTx(tx)
	if ok {
		if field := v.FieldByName("RuleEngine"); field.IsValid() && field.Type() == reflect.TypeOf(types.RuleEngineOn) {
			switch types.RuleEngineStatus(field.Int()) {
			case types.RuleEngineOn:
				return "enforced"
			case types.RuleEngineDetectionOnly:
				return "detect"
			case types.RuleEngineOff:
				return "off"
			}
		}
	}
	return "unavailable"
}

func requestVerificationDecision(tx types.Transaction, it *types.Interruption) string {
	switch {
	case it == nil:
		return ""
	case isBodyLimitInterruption(it) || it.RuleID == config.WAFArgumentLimitGuardRuleID:
		return "size_guard"
	case it.RuleID == 200002 || it.RuleID == 200003 || it.RuleID == config.WAFRequestBodyErrorRuleID:
		return "parse_guard"
	case it.RuleID <= 0:
		return "inspection_guard"
	}
	if failed, err := requestBodyProcessingFailed(tx); failed || err != nil {
		return "inspection_guard"
	}
	return "policy_interruption"
}

func verificationRuleBinding(versions *versionid.Context, policy string, crsEnabled bool, it *types.Interruption, phase types.RulePhase, matched []types.MatchedRule) string {
	// Require a unique direct rule denial or positive native evidence for one
	// of the two supported embedded inbound CRS finalizers.
	if versions == nil || policy == "" || it == nil || it.RuleID <= 0 || it.Action != "deny" || len(matched) > 64 {
		return ""
	}
	var match types.MatchedRule
	for _, candidate := range matched {
		if candidate == nil || candidate.Rule() == nil || candidate.Rule().ID() != it.RuleID {
			continue
		}
		if match != nil {
			return ""
		}
		match = candidate
	}
	if match == nil || !match.Disruptive() || match.Rule().Phase() != phase {
		return ""
	}
	if crsEnabled && match.Rule().File() == "@owasp_crs/REQUEST-949-BLOCKING-EVALUATION.conf" &&
		(it.RuleID == 949110 && phase == types.PhaseRequestBody || it.RuleID == 949111 && phase == types.PhaseRequestHeaders) {
		return verificationCRSBinding(versions, policy, match, matched)
	}
	data := match.MatchedDatas()
	if len(data) == 0 || len(data) > 64 {
		return ""
	}
	for _, md := range data {
		if md == nil || md.ChainLevel() != 0 {
			return ""
		}
		if !verificationRequestVariable(md.Variable()) {
			return ""
		}
	}
	// The already-keyed exact compiled policy binds the rule definition; no
	// raw rule text, file name, matched values or rule number is exposed here.
	return versions.Digest("waf-verification-interruption-v1", []byte(policy+":"+strconv.Itoa(it.RuleID)+":"+strconv.Itoa(int(phase))))
}

func verificationRequestVariable(v variables.RuleVariable) bool {
	switch v {
	case variables.RequestHeaders, variables.RequestHeadersNames, variables.RequestURI, variables.RequestURIRaw,
		variables.RequestFilename, variables.RequestMethod, variables.QueryString, variables.Args, variables.ArgsGet,
		variables.ArgsPost, variables.ArgsNames, variables.ArgsGetNames, variables.ArgsPostNames, variables.RequestBody:
		return true
	default:
		return false
	}
}

// The embedded CRS finalizer alone is shared by unrelated interruptions.
// Bind the bounded native path to it, including the score it actually matched
// and the ordered request-rule matches, including field keys but not values.
func verificationCRSBinding(versions *versionid.Context, policy string, finalizer types.MatchedRule, matched []types.MatchedRule) string {
	var score int
	seenScore, requestMatch := false, false
	for _, md := range finalizer.MatchedDatas() {
		if md == nil || md.Variable() != variables.TX || md.ChainLevel() > 1 {
			return ""
		}
		if md.ChainLevel() == 1 && strings.EqualFold(md.Key(), "early_blocking") {
			continue
		}
		if seenScore || md.ChainLevel() != 0 || !strings.EqualFold(md.Key(), "blocking_inbound_anomaly_score") {
			return ""
		}
		var err error
		score, err = strconv.Atoi(md.Value())
		if err != nil || score <= 0 {
			return ""
		}
		seenScore = true
	}
	if !seenScore {
		return ""
	}
	var path strings.Builder
	path.WriteString(policy)
	fmt.Fprintf(&path, ":%d", score)
	fieldKeyBudget := 16 << 10
	for i, m := range matched {
		if m == nil || m.Rule() == nil {
			return ""
		}
		rule := m.Rule()
		data := m.MatchedDatas()
		var fieldSlots [64]string
		if rule.ID() <= 0 || len(rule.File()) > 4096 || len(data) > len(fieldSlots) {
			return ""
		}
		fmt.Fprintf(&path, ":%d/%d/%d/%q", rule.ID(), rule.Phase(), rule.Line(), rule.File())
		fields := fieldSlots[:len(data)]
		for j, md := range data {
			if md == nil {
				return ""
			}
			key := md.Key()
			if len(key) > 4096 || len(key) > fieldKeyBudget {
				return ""
			}
			fieldKeyBudget -= len(key)
			fields[j] = fmt.Sprintf("/%d/%d/%q", md.Variable(), md.ChainLevel(), key)
			requestMatch = requestMatch || verificationRequestVariable(md.Variable())
		}
		// Coraza enumerates fields in input order, including Go's header map order.
		slices.Sort(fields)
		for _, field := range fields {
			path.WriteString(field)
		}
		if rule.ID() == finalizer.Rule().ID() {
			if i != len(matched)-1 || !requestMatch {
				return ""
			}
			return versions.Digest("waf-verification-crs-interruption-v2", []byte(path.String()))
		}
	}
	return ""
}

func classifyRuleSource(id int, file string) string {
	if id == 900000 || id == config.WAFArgumentLimitGuardRuleID ||
		id == config.WAFRequestBodyErrorRuleID || (id >= 890001 && id <= 899999) {
		return "generated"
	}
	switch {
	case file == "" || file == "_inline_":
		return "inline"
	case strings.HasPrefix(file, "@"):
		return "embedded"
	default:
		return "external"
	}
}

func extractMatchedRules(matched []types.MatchedRule, it, detIt *types.Interruption) ([]MatchedRuleSummary, int, bool) {
	interruptedID := 0
	if it != nil && it.RuleID > 0 {
		interruptedID = it.RuleID
	} else if detIt != nil && detIt.RuleID > 0 {
		interruptedID = detIt.RuleID
	}

	var out []MatchedRuleSummary
	totalRelevant := 0
	seenInterrupted := false

	for _, mr := range matched {
		if mr == nil || mr.Rule() == nil {
			continue
		}
		r := mr.Rule()
		id := r.ID()
		if id <= 0 {
			continue
		}
		logged := false
		if lr, ok := mr.(loggedMatchedRule); ok {
			logged = lr.Log()
		}
		isInterrupting := interruptedID > 0 && id == interruptedID
		if !logged && !isInterrupting {
			continue
		}
		if isInterrupting {
			seenInterrupted = true
		}
		totalRelevant++
		if len(out) >= MaxMatchedRulesPerEvent {
			continue
		}

		var targets []string
		for _, md := range mr.MatchedDatas() {
			if md == nil {
				continue
			}
			vName := md.Variable().Name()
			if vName == "" {
				continue
			}
			clean := SanitizeMatchedTarget(vName, md.Key())
			if clean != "" && !slices.Contains(targets, clean) && len(targets) < 8 {
				targets = append(targets, clean)
			}
		}

		var tags []string
		for _, tag := range r.Tags() {
			if len(tags) >= 8 {
				break
			}
			if t := strings.TrimSpace(tag); t != "" {
				tags = append(tags, t)
			}
		}

		sev := r.Severity().String()
		if sev == "unknown" || sev == "" {
			sev = ""
		}

		out = append(out, MatchedRuleSummary{
			RuleID:         id,
			Phase:          int(r.Phase()),
			Severity:       sev,
			SourceClass:    classifyRuleSource(id, r.File()),
			Disruptive:     isInterrupting,
			Logged:         logged,
			Tags:           tags,
			MatchedTargets: targets,
		})
	}

	// Ensure a nolog interrupting rule is always represented even if Coraza did
	// not append a MatchedRule entry for it.
	if interruptedID > 0 && !seenInterrupted {
		totalRelevant++
		if len(out) < MaxMatchedRulesPerEvent {
			out = append(out, MatchedRuleSummary{
				RuleID:      interruptedID,
				SourceClass: "unknown",
				Disruptive:  true,
				Logged:      false,
			})
		}
	}

	truncated := totalRelevant > len(out)
	return out, totalRelevant, truncated
}

type bodyReadCloser struct {
	io.Reader
	io.Closer
}

// txBodyReader reads the transaction's inspected body buffer and records
// when it is drained: until then the buffer is still the transaction's, so
// ownership cannot end at a hijack.
type txBodyReader struct {
	r       io.Reader
	drained atomic.Bool
}

func (t *txBodyReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if err == io.EOF {
		t.drained.Store(true)
	}
	return n, err
}

func (f *Firewall) serveHTTP(w http.ResponseWriter, r *http.Request, next http.Handler, route RouteAttribution, genFn func() uint64) {
	startTime := time.Now().UTC()
	// Strip any client- or outer-supplied WAF event header so only a genuine
	// WAF interruption on this transaction can emit HeaderWAFEvent.
	r.Header.Del(HeaderWAFEvent)
	w.Header().Del(HeaderWAFEvent)
	observe := r.Header.Get(HeaderWAFObservation) == "1"
	r.Header.Del(HeaderWAFObservation)
	w.Header().Del(HeaderWAFObservation)

	// Admission (lease reuse or creation, R5) precedes the transaction:
	// once it exists, phase 5 can no longer be refused (ADR 0032 R5).
	a, r, admitted, ok := f.admit(w, r)
	if !ok {
		return
	}
	endLease := sync.OnceFunc(admitted)
	defer endLease()

	var observationID, controlBinding, controlHead, requestHeadBinding string
	if observe && f.opts.Verification != nil && route.RouteID != "" {
		observationID = "wob_" + strings.TrimPrefix(f.opts.Investigation.NewEventID(), "wev_")
		controlBinding = verificationControl(r, f.opts.Versions)
		if r.ContentLength > 0 {
			controlHead = verificationControlHead(r, f.opts.Versions)
			if controlHead != "" {
				requestHeadBinding = verificationBodyRequestHead(controlHead, r.ContentLength, f.opts.Versions)
			}
		}
		w.Header().Set(HeaderWAFObservation, observationID)
		r = middleware.EnableUpstreamResponseObservation(r)
	}

	tx := f.newTransaction()
	var enforcement, decision, ruleBinding string
	captureMode := func() {
		if enforcement == "" || enforcement == "enforced" {
			enforcement = verificationRuleMode(tx)
		}
	}
	if observationID != "" {
		captureMode()
	}
	captureDenial := func(it *types.Interruption, phase types.RulePhase) {
		decision = requestVerificationDecision(tx, it)
		if decision == "policy_interruption" && enforcement == "enforced" &&
			(observationID != "" || f.opts.Investigation != nil && f.opts.Investigation.Enabled()) {
			ruleBinding = verificationRuleBinding(f.opts.Versions, f.info.PolicyDigest, f.info.CRSEnabled, it, phase, tx.MatchedRules())
		}
	}
	if a.governed() && f.audit.writer.hasOutput() {
		a.txID = tx.ID()
		a.audit = &auditTxCtx{gov: a.gov, lease: a.lease}
		auditCtxs.Store(a.txID, a.audit)
	}

	var (
		outcome                  string
		errorCategory            string
		eventID                  string
		supportHeaderEmitted     bool
		originReached            bool
		originStatus             int
		clientStatus             int
		partialResponseDelivered bool
		hijacked                 bool
		responseInterrupted      bool
		ic                       *wafResponseInterceptor
		phases                   = make([]string, 0, 5)
	)

	addPhase := func(p string) {
		if observationID != "" && (p == "response_headers" || p == "response_body") {
			captureMode()
		}
		if !slices.Contains(phases, p) {
			phases = append(phases, p)
		}
	}

	mintSupportHeader := func(hdr http.Header) {
		if eventID == "" {
			if f.opts.Investigation != nil {
				eventID = f.opts.Investigation.NewEventID()
			} else {
				eventID = (*InvestigationStore)(nil).NewEventID()
			}
		}
		hdr.Set(HeaderWAFEvent, eventID)
		supportHeaderEmitted = true
	}

	rejectBodyProcessingFailure := func() bool {
		failed, err := requestBodyProcessingFailed(tx)
		if !failed && err == nil {
			return false
		}
		outcome = OutcomeInspectionError
		if err != nil {
			errorCategory = "transaction_state_unavailable"
			clientStatus = http.StatusInternalServerError
		} else {
			decision = "parse_guard"
			errorCategory = "request_body_processing_error"
			clientStatus = http.StatusBadRequest
		}
		mintSupportHeader(w.Header())
		w.WriteHeader(clientStatus)
		return true
	}

	// refuse answers a governor refusal or body-arrival failure after the
	// transaction exists; phase 5 still runs in the deferred logging.
	refuse := func(err error) int {
		outcome = OutcomeInspectionRefused
		errorCategory, _ = refusal(err)
		clientStatus = writeAdmissionError(w, r, err)
		return clientStatus
	}

	// collect copies the response interceptor's observations.
	collect := func() {
		originStatus = ic.originStatus
		clientStatus = ic.flushedStatus
		if clientStatus == 0 {
			clientStatus = ic.statusCode
		}
		partialResponseDelivered = ic.partialDelivered && (ic.responseInterrupted || ic.errCategory != "")
		hijacked = ic.isHijacked
		responseInterrupted = ic.responseInterrupted
		if ic.errCategory != "" && errorCategory == "" {
			errorCategory = ic.errCategory
		}
		if ic.responseInterrupted || ic.responseFailed || ic.errCategory != "" {
			middleware.ClearUpstreamResponder(r.Context())
		}
		if ic.admissionRefused && outcome == "" {
			outcome = OutcomeInspectionRefused
		}
	}

	// finish runs phase 5, records the outcome and ends transaction
	// ownership. It runs once: at a hijack commit point or on return.
	var finishOnce sync.Once
	var committed atomic.Bool
	var txBody *txBodyReader
	finish := func() {
		finishOnce.Do(func() {
			if observationID != "" {
				captureMode()
			}
			addPhase("logging")
			status := clientStatus
			if it := tx.Interruption(); it != nil {
				status = it.Status
			}
			f.prepareAudit(tx, a, w.Header(), ic, status)
			endLogging := a.logging()
			tx.ProcessLogging()
			endLogging()

			it := tx.Interruption()
			detIt := detectionOnlyInterruption(tx)
			rules, totalMatched, matchesTruncated := extractMatchedRules(tx.MatchedRules(), it, detIt)
			txCloseErr := tx.Close()
			if txCloseErr != nil {
				outcome = OutcomeInspectionError
				errorCategory = "transaction_close_error"
			}

			wouldInterrupt := false
			interruptedAction := ""
			interruptedRuleID := 0
			if it != nil {
				wouldInterrupt = true
				interruptedAction = it.Action
				interruptedRuleID = it.RuleID
			} else if detIt != nil {
				wouldInterrupt = true
				interruptedAction = detIt.Action
				interruptedRuleID = detIt.RuleID
			}

			if outcome == "" {
				switch {
				case responseInterrupted:
					if isBodyLimitInterruption(it) {
						outcome = OutcomeRejectedBodyLimit
						if errorCategory == "" {
							errorCategory = "response_body_limit"
						}
					} else {
						outcome = OutcomeInterruptedResponse
					}
				case errorCategory != "":
					outcome = OutcomeInspectionError
				case totalMatched > 0 || detIt != nil:
					outcome = OutcomeMatchedObserved
				default:
					outcome = OutcomeClean
				}
			}

			if f.opts.Hooks.OnTransaction != nil {
				f.opts.Hooks.OnTransaction(f.info.Mode, outcome)
			}
			if decision == "" {
				switch outcome {
				case OutcomeRejectedBodyLimit:
					decision = "size_guard"
				case OutcomeInspectionRefused, OutcomeInspectionError:
					decision = "inspection_guard"
				}
			}

			if observationID != "" {
				var generation uint64
				if genFn != nil {
					generation = genFn()
				}
				responderBinding, poolBinding, upstreamStatus := verificationResponder(r, f.opts.Versions)
				f.opts.Verification.Record(VerificationExchange{
					ID: observationID, Time: startTime, Generation: generation,
					RouteID: route.RouteID, Listen: route.Listen, Scope: route.Scope, Mode: f.info.Mode,
					PolicyDigest: f.info.PolicyDigest, ExternalDigest: f.info.ExternalDigest, Outcome: outcome,
					Status: clientStatus, OriginStatus: upstreamStatus, EnteredHandler: originReached,
					ResponderBinding: responderBinding, PoolBinding: poolBinding,
					RequestHeadBinding: requestHeadBinding,
					ControlBinding:     controlBinding, RuleBinding: ruleBinding, Enforcement: enforcement, Decision: decision,
					UpstreamResponse:  responderBinding != "",
					PartialOrHijacked: partialResponseDelivered || hijacked,
					Incomplete:        !slices.Contains(phases, "request_headers"),
				})
			}

			if outcome != OutcomeClean && f.opts.Investigation != nil && f.opts.Investigation.Enabled() {
				if eventID == "" {
					eventID = f.opts.Investigation.NewEventID()
				}
				var genID uint64
				if genFn != nil {
					genID = genFn()
				}
				ev := TransactionEvent{
					EventID:                  eventID,
					Time:                     startTime,
					Outcome:                  outcome,
					Mode:                     f.info.Mode,
					Enforcement:              enforcement,
					Decision:                 decision,
					RuleBinding:              ruleBinding,
					WouldInterrupt:           wouldInterrupt,
					InterruptedAction:        interruptedAction,
					InterruptedRuleID:        interruptedRuleID,
					ClientStatus:             clientStatus,
					OriginReached:            originReached,
					OriginStatus:             originStatus,
					PartialResponseDelivered: partialResponseDelivered,
					Hijacked:                 hijacked,
					PhasesEvaluated:          phases,
					Method:                   r.Method,
					Host:                     resolveTransactionHost(r, route),
					Path:                     r.URL.Path,
					QueryOmitted:             r.URL.RawQuery != "" || r.URL.Fragment != "",
					Route:                    route,
					Generation:               genID,
					PolicyDigest:             f.info.PolicyDigest,
					ExternalDigest:           f.info.ExternalDigest,
					CRSVersion:               f.info.CRSVersion,
					Paranoia:                 f.info.Paranoia,
					MatchedRules:             rules,
					TotalMatchedRules:        totalMatched,
					MatchesTruncated:         matchesTruncated,
					SupportHeaderEmitted:     supportHeaderEmitted,
					RequestIDHint:            middleware.RequestIDFrom(r.Context()),
					TraceIDHint:              middleware.TraceIDFrom(r.Context()),
					ErrorCategory:            errorCategory,
				}
				if res, ok := f.opts.Investigation.Record(ev); ok {
					middleware.RecordWAFEvent(r.Context(), eventID)
					if f.opts.Hooks.OnInvestigationEvent != nil {
						f.opts.Hooks.OnInvestigationEvent(res)
					}
				}
			}

			// Only now is the transaction state unreachable.
			a.release()
		})
	}
	defer func() {
		if ic != nil {
			collect()
		}
		finish()
	}()

	// Phase 1: connection, URI, request headers. ProcessURI parses ARGS_GET,
	// so the slot and R1 are taken before it and held through phase 1.
	addPhase("request_headers")
	var client string
	var cport int
	if idx := strings.LastIndexByte(r.RemoteAddr, ':'); idx != -1 {
		client = r.RemoteAddr[:idx]
		cport, _ = strconv.Atoi(r.RemoteAddr[idx+1:])
	}
	if id, ok := clientaddr.FromContext(r.Context()); ok && id.Client.IsValid() {
		client = id.Client.String()
		cport = 0
	}
	uri := requestTargetURI(r)
	var h uint64
	a.reqHeaderCount, a.reqHeaderBytes, h = requestHeaderShape(r, uri)
	a.uri, a.host, a.client = len(uri), len(r.Host), len(client)
	r1Worst := r1Estimate(min(f.argumentLimit(), queryPairs(r.URL.RawQuery)), h)
	var phase1 *types.Interruption
	if err := a.evaluate(a.drained, func() error { return a.reserveState(&a.r1, &a.r1Amount, r1Worst) }, func() {
		tx.ProcessConnection(client, cport, "", 0)
		tx.ProcessURI(uri, r.Method, r.Proto)
		for k, vr := range r.Header {
			for _, v := range vr {
				tx.AddRequestHeader(k, v)
			}
		}
		if r.Host != "" {
			tx.AddRequestHeader("Host", r.Host)
			tx.SetServerName(r.Host)
		}
		for _, te := range r.TransferEncoding {
			tx.AddRequestHeader("Transfer-Encoding", te)
		}
		phase1 = tx.ProcessRequestHeaders()
	}); err != nil {
		refuse(err)
		return
	}
	if n, ok := argsHeld(tx, true); ok {
		a.trueDown(a.r1, &a.r1Amount, r1Estimate(n, h))
	}

	if observationID != "" || phase1 != nil {
		captureMode()
	}
	if it := phase1; it != nil {
		captureDenial(it, types.PhaseRequestHeaders)
		if decision == "policy_interruption" && enforcement == "enforced" && requestHeadBinding != "" {
			controlBinding = requestHeadBinding
		}
		outcome = OutcomeInterruptedRequest
		clientStatus = interruptionStatus(it, f.info.BlockStatus)
		mintSupportHeader(w.Header())
		w.WriteHeader(clientStatus)
		return
	}

	// Phase 2: request body buffering and inspection. Jul's read loop
	// replaces ReadRequestBodyFrom so no slot is held while reading the
	// network (ADR 0032 §3).
	addPhase("request_body")
	phase2 := false
	// A phase-1 ctl:ruleEngine=Off makes Coraza ignore body writes, so the
	// body is forwarded untouched, as ReadRequestBodyFrom did.
	if !websocketx.IsExtendedRequest(r) && tx.IsRequestBodyAccessible() && !tx.IsRuleEngineOff() && r.Body != nil && r.Body != http.NoBody {
		limit, err := txBodyLimit(tx, "RequestBodyLimit")
		if err != nil {
			outcome = OutcomeInspectionError
			errorCategory = "transaction_state_unavailable"
			clientStatus = http.StatusInternalServerError
			mintSupportHeader(w.Header())
			w.WriteHeader(clientStatus)
			return
		}
		// Header-only rules have run; upload pacing admits before the first
		// body read, so its 429 never replaces a phase-1 refusal.
		if status, ok := middleware.UploadPacingAdmission(w, r); !ok {
			outcome = OutcomeInspectionRefused
			errorCategory = "request_body_upload_pacing"
			clientStatus = status
			return
		}
		origBody := r.Body
		var controlHash hash.Hash
		if controlHead != "" {
			controlHash = sha256.New()
		}
		res, ran := f.readRequestBody(w, r, tx, a, limit, controlHash)
		phase2 = ran
		a.bodyBytes = uint64(max(res.written, 0))
		if res.admission != nil {
			refuse(res.admission)
			return
		}
		if controlHash != nil && res.complete && res.written == r.ContentLength && len(r.Trailer) == 0 {
			controlBinding = f.opts.Versions.Digest("waf-reviewed-body-control-v1", controlHash.Sum([]byte(controlHead)))
		}
		if err := errors.Join(res.readErr, res.writeErr); err != nil {
			var maxBytesErr *http.MaxBytesError
			var paced interface{ UploadPacingStatus() int }
			if errors.As(err, &maxBytesErr) {
				outcome = OutcomeRejectedBodyLimit
				errorCategory = "request_body_limit"
				clientStatus = http.StatusRequestEntityTooLarge
			} else if errors.As(err, &paced) {
				outcome = OutcomeInspectionError
				errorCategory = "request_body_upload_pacing"
				clientStatus = paced.UploadPacingStatus()
			} else {
				outcome = OutcomeInspectionError
				errorCategory = "request_body_read_error"
				clientStatus = http.StatusBadRequest
			}
			mintSupportHeader(w.Header())
			w.WriteHeader(clientStatus)
			return
		}
		if it := res.it; it != nil {
			captureMode()
			captureDenial(it, types.PhaseRequestBody)
			if isBodyLimitInterruption(it) {
				outcome = OutcomeRejectedBodyLimit
				errorCategory = "request_body_limit"
			} else {
				outcome = OutcomeInterruptedRequest
			}
			clientStatus = interruptionStatus(it, f.info.BlockStatus)
			mintSupportHeader(w.Header())
			w.WriteHeader(clientStatus)
			return
		}
		if rejectBodyProcessingFailure() {
			return
		}
		rbr, err := tx.RequestBodyReader()
		if err != nil {
			outcome = OutcomeInspectionError
			errorCategory = "request_body_buffer_error"
			clientStatus = http.StatusBadRequest
			mintSupportHeader(w.Header())
			w.WriteHeader(clientStatus)
			return
		}
		txBody = &txBodyReader{r: rbr}
		if origBody == http.NoBody || r.ContentLength == 0 || (res.written == 0 && len(res.leftover) == 0) {
			txBody.drained.Store(true)
		}
		body := io.MultiReader(txBody, origBody)
		if len(res.leftover) > 0 {
			body = io.MultiReader(txBody, bytes.NewReader(res.leftover), origBody)
		}
		r.Body = bodyReadCloser{Reader: body, Closer: origBody}
	}

	var (
		it  *types.Interruption
		err error
	)
	if phase2 {
		// Phase 2 already ran inside the write that reached the limit;
		// this call returns without evaluating.
		it, err = tx.ProcessRequestBody()
	} else {
		r2Worst := r2Estimate(f.argumentLimit(), a.bodyBytes)
		if aerr := a.evaluate(a.drained, func() error { return a.reserveState(&a.r2, &a.r2Amount, r2Worst) }, func() {
			it, err = tx.ProcessRequestBody()
		}); aerr != nil {
			refuse(aerr)
			return
		}
	}
	if n, ok := argsHeld(tx, false); ok {
		a.trueDown(a.r2, &a.r2Amount, r2Estimate(n, a.bodyBytes))
	}
	if observationID != "" || it != nil {
		captureMode()
	}
	if err != nil && it == nil {
		outcome = OutcomeInspectionError
		errorCategory = "request_body_process_error"
		clientStatus = http.StatusBadRequest
		mintSupportHeader(w.Header())
		w.WriteHeader(clientStatus)
		return
	}
	if it != nil {
		captureDenial(it, types.PhaseRequestBody)
		if isBodyLimitInterruption(it) {
			outcome = OutcomeRejectedBodyLimit
			errorCategory = "request_body_limit"
		} else {
			outcome = OutcomeInterruptedRequest
			if it.RuleID == 200002 || it.RuleID == 200003 {
				errorCategory = "request_body_parse_error"
			}
		}
		clientStatus = interruptionStatus(it, f.info.BlockStatus)
		mintSupportHeader(w.Header())
		w.WriteHeader(clientStatus)
		return
	}
	if rejectBodyProcessingFailure() {
		return
	}

	// Request passed WAF phases 1 & 2; invoke the inner handler / origin.
	originReached = true
	var wrappedWriter http.ResponseWriter
	ic, wrappedWriter = newWAFResponseInterceptor(w, r, tx, f.info.BlockStatus, addPhase, mintSupportHeader)
	ic.observationID = observationID
	ic.admission = a
	ic.onAdmissionFailure = refuse
	ic.responseBodyLimit = f.state.responseBodyLimit
	ic.responseBodyLimitReject = f.state.responseBodyLimitReject
	ic.argumentLimit = f.argumentLimit()
	// A hijack or an unbuffered response commit point ends transaction
	// ownership once inspection is complete (ADR 0032, long-lived exchanges).
	// An undrained inspected body still reads the transaction's buffer, so
	// ownership remains until that buffer is drained or the handler returns.
	ic.onCommit = func() bool {
		if txBody != nil && !txBody.drained.Load() {
			return false
		}
		committed.Store(true)
		collect()
		finish()
		endLease()
		return true
	}
	next.ServeHTTP(wrappedWriter, r)
	if committed.Load() {
		return
	}
	_ = ic.finishResponse()
	collect()
}

func resolveTransactionHost(r *http.Request, route RouteAttribution) string {
	if len(route.ServerNames) > 0 && route.ServerNames[0] != "" && !strings.Contains(route.ServerNames[0], "*") {
		return strings.ToLower(route.ServerNames[0])
	}
	h := strings.TrimSpace(r.Host)
	if h == "" {
		return "_unmatched"
	}
	if hostOnly, _, err := net.SplitHostPort(h); err == nil && hostOnly != "" {
		h = hostOnly
	}
	return sanitizeEventHost(h)
}

func requestTargetURI(r *http.Request) string {
	if r == nil || r.URL == nil {
		return "/"
	}
	if reqURI := r.URL.RequestURI(); reqURI != "" {
		return reqURI
	}
	return r.URL.String()
}

type wafHijackerTracker struct {
	hijacker    http.Hijacker
	interceptor *wafResponseInterceptor
}

func (h *wafHijackerTracker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := h.hijacker.Hijack()
	if err != nil {
		return conn, rw, err
	}
	h.interceptor.isHijacked = true
	if h.interceptor.onCommit != nil && h.interceptor.onCommit() {
		h.interceptor.committed = true
	}
	return conn, rw, nil
}

type wafResponseInterceptor struct {
	w                             http.ResponseWriter
	req                           *http.Request
	tx                            types.Transaction
	proto                         string
	blockStatus                   int
	addPhase                      func(string)
	mintSupportHeader             func(http.Header)
	observationID                 string
	originStatus                  int
	statusCode                    int
	flushedStatus                 int
	isWriteHeaderFlush            bool
	wroteHeader                   bool
	wroteBufferedBodyToDownstream bool
	partialDelivered              bool
	isHijacked                    bool
	allowFlushing                 bool
	responseInterrupted           bool
	responseFailed                bool
	admissionRefused              bool
	phase4Evaluated               bool
	errCategory                   string
	// respBodyBytes counts response bytes handed to Coraza (audit part E).
	respBodyBytes           uint64
	admission               *wafAdmission
	onAdmissionFailure      func(error) int
	responseBodyLimit       int64
	responseBodyLimitRaised bool
	responseBodyLimitReject bool
	argumentLimit           uint64
	// onCommit ends transaction ownership at a hijack; once committed the
	// transaction is closed (and may be pooled), so it is never touched.
	onCommit  func() bool
	committed bool
}

type wafWrappedResponseWriter interface {
	http.ResponseWriter
	io.ReaderFrom
	http.Flusher
	FlushError() error
	EnableFullDuplex() error
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

var _ wafWrappedResponseWriter = (*wafResponseInterceptor)(nil)

func newWAFResponseInterceptor(
	w http.ResponseWriter,
	r *http.Request,
	tx types.Transaction,
	blockStatus int,
	addPhase func(string),
	mintSupportHeader func(http.Header),
) (*wafResponseInterceptor, http.ResponseWriter) {
	ic := &wafResponseInterceptor{
		w:                 w,
		req:               r,
		tx:                tx,
		proto:             r.Proto,
		blockStatus:       blockStatus,
		addPhase:          addPhase,
		mintSupportHeader: mintSupportHeader,
		originStatus:      http.StatusOK,
		statusCode:        http.StatusOK,
	}

	hijacker, isHijacker := w.(http.Hijacker)
	pusher, isPusher := w.(http.Pusher)
	switch {
	case !isHijacker && isPusher:
		return ic, struct {
			wafWrappedResponseWriter
			http.Pusher
		}{ic, pusher}
	case isHijacker && !isPusher:
		return ic, struct {
			wafWrappedResponseWriter
			http.Hijacker
		}{ic, &wafHijackerTracker{hijacker: hijacker, interceptor: ic}}
	case isHijacker && isPusher:
		return ic, struct {
			wafWrappedResponseWriter
			http.Hijacker
			http.Pusher
		}{ic, &wafHijackerTracker{hijacker: hijacker, interceptor: ic}, pusher}
	default:
		return ic, struct {
			wafWrappedResponseWriter
		}{ic}
	}
}

func (i *wafResponseInterceptor) Header() http.Header {
	return i.w.Header()
}

func (i *wafResponseInterceptor) WriteHeader(statusCode int) {
	if i.committed {
		i.w.WriteHeader(statusCode)
		return
	}
	if i.responseFailed {
		return
	}
	if i.wroteHeader {
		return
	}
	if statusCode >= 100 && statusCode < 200 && statusCode != http.StatusSwitchingProtocols {
		// Prevent an upstream from forging a WAF event support header on 1xx
		// informational responses (such as 103 Early Hints), and forward the
		// informational header without latching final response state or running
		// phase-3 response-header inspection prematurely.
		i.w.Header().Del(HeaderWAFEvent)
		i.w.Header().Del(HeaderWAFObservation)
		i.w.WriteHeader(statusCode)
		return
	}
	i.wroteHeader = true
	i.originStatus = statusCode
	// Prevent an upstream from forging a WAF event support header.
	i.w.Header().Del(HeaderWAFEvent)
	i.w.Header().Del(HeaderWAFObservation)

	headerBytes := responseHeaderShape(i.w.Header())
	headerLimit := uint64(config.InspectionDefaultMaxResponseHeaderBytes)
	mode := inspection.Enforce
	if i.admission != nil {
		headerLimit = i.admission.maxResponseHeaderBytes()
		if i.admission.governed() {
			mode = i.admission.mode
			if headerBytes > headerLimit {
				if err := i.admission.gov.RecordRejection(inspection.WAFStateSaturated, mode); err != nil {
					i.failAdmission(err)
					return
				}
			}
		}
	}
	if headerBytes > headerLimit && mode != inspection.Observe {
		i.failResponse("response_header_limit")
		return
	}

	i.statusCode = statusCode
	var it *types.Interruption
	process := func() {
		i.addPhase("response_headers")
		for k, values := range i.w.Header() {
			for _, value := range values {
				i.tx.AddResponseHeader(k, value)
			}
		}
		it = i.tx.ProcessResponseHeaders(statusCode, i.proto)
	}
	var admissionErr error
	if i.admission != nil {
		admissionErr = i.admission.evaluate(i.admission.drained, func() error {
			return i.admission.reserveState(&i.admission.r3, &i.admission.r3Amount, r3Estimate(headerBytes))
		}, process)
	} else {
		process()
	}
	if admissionErr != nil {
		i.failAdmission(admissionErr)
		return
	}
	if it != nil {
		i.responseInterrupted = true
		i.cleanHeaders()
		i.w.Header().Set("Content-Length", "0")
		i.statusCode = interruptionStatus(it, i.blockStatus)
		if !i.isWriteHeaderFlush {
			i.mintSupportHeader(i.w.Header())
		}
		i.flushWriteHeader()
		return
	}

	inspectBody := i.tx.IsResponseBodyAccessible() && i.tx.IsResponseBodyProcessable()
	if inspectBody {
		limit, err := txBodyLimit(i.tx, "ResponseBodyLimit")
		if err != nil {
			i.failResponse("transaction_state_unavailable")
			return
		}
		i.responseBodyLimitRaised = limit > i.responseBodyLimit
		i.responseBodyLimit = min(limit, i.responseBodyLimit)
	}
	if statusCode == http.StatusSwitchingProtocols {
		i.flushWriteHeader()
	}
	if (websocketx.IsExtendedRequest(i.req) && statusCode == http.StatusOK) || !inspectBody {
		i.allowFlushing = true
	}
}

func (i *wafResponseInterceptor) responseBufferLimit() uint64 {
	return uint64(max(i.responseBodyLimit, 0))
}

func (i *wafResponseInterceptor) responseBufferWriteBytes(b []byte) uint64 {
	limit := i.responseBufferLimit()
	if i.respBodyBytes >= limit {
		return 0
	}
	return min(uint64(len(b)), limit-i.respBodyBytes)
}

func (i *wafResponseInterceptor) trueDownResponseState() {
	if i.admission == nil || !i.admission.governed() || i.admission.r4 == nil {
		return
	}
	if args, ok := responseArgsHeld(i.tx); ok {
		i.admission.trueDown(i.admission.r4, &i.admission.r4Amount, r4Estimate(args, i.respBodyBytes))
	}
}

func (i *wafResponseInterceptor) failAdmission(err error) {
	i.responseFailed = true
	i.admissionRefused = true
	i.errCategory, i.statusCode = refusal(err)
	if i.isWriteHeaderFlush {
		i.statusCode = i.flushedStatus
		panic(http.ErrAbortHandler)
	}
	i.cleanHeaders()
	var status int
	if i.onAdmissionFailure != nil {
		status = i.onAdmissionFailure(err)
	} else {
		status = writeAdmissionError(i.w, i.req, err)
	}
	i.statusCode = status
	i.flushedStatus = status
	i.isWriteHeaderFlush = true
}

func (i *wafResponseInterceptor) failResponse(category string) {
	i.responseFailed = true
	i.errCategory = category
	if i.isWriteHeaderFlush {
		panic(http.ErrAbortHandler)
	}
	i.cleanHeaders()
	i.w.Header().Set("Content-Length", "0")
	i.statusCode = http.StatusInternalServerError
	i.flushWriteHeader()
}

func (i *wafResponseInterceptor) commitAfterInspection() {
	if !i.committed && i.onCommit != nil && i.onCommit() {
		i.committed = true
	}
}

func (i *wafResponseInterceptor) Write(b []byte) (int, error) {
	if i.committed {
		return i.w.Write(b)
	}
	if i.responseFailed {
		return len(b), nil
	}
	if i.tx.IsInterrupted() {
		return len(b), nil
	}
	if !i.wroteHeader {
		i.WriteHeader(http.StatusOK)
		if i.responseFailed {
			return len(b), nil
		}
		if i.tx.IsInterrupted() {
			return len(b), nil
		}
	}

	if i.tx.IsResponseBodyAccessible() && i.tx.IsResponseBodyProcessable() && !i.wroteBufferedBodyToDownstream {
		potential := i.responseBufferWriteBytes(b)
		if i.responseBodyLimitRaised && potential < uint64(len(b)) {
			i.failResponse("response_body_buffer_error")
			return 0, errCompiledBodyLimit
		}
		if i.admission != nil && potential > 0 {
			if err := i.admission.chargeBuffer(satMul(2, potential)); err != nil {
				i.failAdmission(err)
				return len(b), nil
			}
		}
		var (
			it  *types.Interruption
			n   int
			err error
		)
		process := func() {
			i.addPhase("response_body")
			it, n, err = i.tx.WriteResponseBody(b)
		}
		// Reaching Jul's cap is not enough to trigger Coraza's implicit phase 4
		// when the transaction's limit is higher.
		implicitPhase4 := !i.responseBodyLimitRaised && !i.responseBodyLimitReject &&
			satAdd(i.respBodyBytes, uint64(len(b))) >= i.responseBufferLimit()
		var admissionErr error
		if i.admission != nil && implicitPhase4 {
			r4Bytes := min(i.responseBufferLimit(), satAdd(i.respBodyBytes, uint64(len(b))))
			admissionErr = i.admission.evaluate(i.admission.drained, func() error {
				return i.admission.reserveState(&i.admission.r4, &i.admission.r4Amount, r4Estimate(i.argumentLimit, r4Bytes))
			}, process)
		} else {
			process()
		}
		if admissionErr != nil {
			i.failAdmission(admissionErr)
			return len(b), nil
		}
		if n > 0 {
			i.respBodyBytes += uint64(n)
		}
		if err == nil && uint64(max(n, 0)) < potential && i.admission != nil {
			i.admission.refundBuffer(satMul(2, potential-uint64(max(n, 0))))
		}
		if implicitPhase4 && err == nil {
			if state, ok := txState(i.tx); ok && state.LastPhase() == types.PhaseResponseBody {
				i.phase4Evaluated = true
				i.trueDownResponseState()
			}
		}
		if it != nil {
			i.responseInterrupted = true
			i.cleanHeaders()
			i.w.Header().Set("Content-Length", "0")
			i.statusCode = interruptionStatus(it, i.blockStatus)
			if !i.isWriteHeaderFlush {
				i.mintSupportHeader(i.w.Header())
			}
			i.flushWriteHeader()
			return len(b), nil
		}
		if err != nil {
			i.errCategory = "response_body_buffer_error"
			return n, err
		}
		if n == len(b) {
			return n, nil
		}
		if err := i.writeBufferedResponseBodyToDownstream(); err != nil {
			return n, err
		}
		n2, err := i.w.Write(b[n:])
		if n2 > 0 {
			i.partialDelivered = true
		}
		if i.allowFlushing {
			i.commitAfterInspection()
		}
		return n + n2, err
	}

	i.flushWriteHeader()
	n, err := i.w.Write(b)
	if n > 0 {
		i.partialDelivered = true
	}
	if i.allowFlushing {
		i.commitAfterInspection()
	}
	return n, err
}

func (i *wafResponseInterceptor) ReadFrom(r io.Reader) (int64, error) {
	return io.Copy(struct{ io.Writer }{i}, r)
}

// SetReadDeadline forwards a request-body read deadline to the underlying
// writer so http.ResponseController can bound an inner body read (for example
// plugin body preparation, #699). Only the read side is exposed: Unwrap would
// also let callers flush or write around response inspection.
func (i *wafResponseInterceptor) SetReadDeadline(t time.Time) error {
	return http.NewResponseController(i.w).SetReadDeadline(t)
}

// SupportsReadDeadline reports whether SetReadDeadline reaches a writer that
// applies it, so a deadline owner does not mistake the forwarder for support.
func (i *wafResponseInterceptor) SupportsReadDeadline() bool {
	return reqdeadline.WriterSupports(i.w)
}

func (i *wafResponseInterceptor) EnableFullDuplex() error {
	return http.NewResponseController(i.w).EnableFullDuplex()
}

func (i *wafResponseInterceptor) SetWriteDeadline(t time.Time) error {
	return http.NewResponseController(i.w).SetWriteDeadline(t)
}

func (i *wafResponseInterceptor) Flush() {
	_ = i.FlushError()
}

func (i *wafResponseInterceptor) FlushError() error {
	if i.isHijacked {
		return nil
	}
	if i.committed {
		return http.NewResponseController(i.w).Flush()
	}
	if i.responseFailed || i.responseInterrupted {
		return io.ErrClosedPipe
	}
	if !i.wroteHeader {
		i.WriteHeader(http.StatusOK)
	}
	if i.responseFailed || i.responseInterrupted {
		return io.ErrClosedPipe
	}
	if i.allowFlushing {
		i.flushWriteHeader()
		if err := http.NewResponseController(i.w).Flush(); err != nil {
			return err
		}
		i.commitAfterInspection()
	}
	return nil
}

func (i *wafResponseInterceptor) finishResponse() error {
	if i.isHijacked || i.responseFailed {
		return nil
	}
	if i.tx.IsInterrupted() {
		return nil
	}
	if !i.wroteHeader {
		i.WriteHeader(http.StatusOK)
		if i.responseFailed || i.tx.IsInterrupted() {
			return nil
		}
	}

	if i.tx.IsResponseBodyAccessible() && i.tx.IsResponseBodyProcessable() && !i.wroteBufferedBodyToDownstream {
		var (
			it  *types.Interruption
			err error
		)
		if !i.phase4Evaluated {
			process := func() {
				i.addPhase("response_body")
				it, err = i.tx.ProcessResponseBody()
			}
			if i.admission != nil {
				worst := r4Estimate(i.argumentLimit, i.respBodyBytes)
				if admissionErr := i.admission.evaluate(i.admission.drained, func() error {
					return i.admission.reserveState(&i.admission.r4, &i.admission.r4Amount, worst)
				}, process); admissionErr != nil {
					i.failAdmission(admissionErr)
					return nil
				}
			} else {
				process()
			}
			if err == nil {
				i.trueDownResponseState()
			}
		}
		if err != nil {
			i.errCategory = "response_body_process_error"
			i.statusCode = http.StatusInternalServerError
			if !i.isWriteHeaderFlush {
				i.mintSupportHeader(i.w.Header())
			}
			i.flushWriteHeader()
			return err
		}
		if it != nil {
			i.responseInterrupted = true
			i.cleanHeaders()
			i.w.Header().Set("Content-Length", "0")
			i.statusCode = interruptionStatus(it, i.blockStatus)
			if !i.isWriteHeaderFlush {
				i.mintSupportHeader(i.w.Header())
			}
			i.flushWriteHeader()
			return nil
		}
		return i.writeBufferedResponseBodyToDownstream()
	}

	i.allowFlushing = true
	i.flushWriteHeader()
	return nil
}

func (i *wafResponseInterceptor) writeBufferedResponseBodyToDownstream() error {
	if i.wroteBufferedBodyToDownstream {
		return nil
	}
	reader, err := i.tx.ResponseBodyReader()
	if err != nil {
		i.errCategory = "response_body_reader_error"
		i.statusCode = http.StatusInternalServerError
		if !i.isWriteHeaderFlush {
			i.mintSupportHeader(i.w.Header())
		}
		i.flushWriteHeader()
		return fmt.Errorf("failed to release the response body reader: %v", err)
	}
	i.flushWriteHeader()
	written, err := io.Copy(i.w, reader)
	if written > 0 {
		i.partialDelivered = true
	}
	if err != nil {
		return fmt.Errorf("failed to copy the response body: %v", err)
	}
	i.wroteBufferedBodyToDownstream = true
	i.allowFlushing = true
	return nil
}

func (i *wafResponseInterceptor) flushWriteHeader() {
	if !i.isWriteHeaderFlush {
		if i.observationID != "" {
			i.w.Header().Set(HeaderWAFObservation, i.observationID)
		}
		i.w.WriteHeader(i.statusCode)
		i.flushedStatus = i.statusCode
		i.isWriteHeaderFlush = true
	}
}

func (i *wafResponseInterceptor) cleanHeaders() {
	for k := range i.w.Header() {
		i.w.Header().Del(k)
	}
}
