// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package config

import (
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	maxAdmissionPolicies     = 8
	maxAdmissionClasses      = 8
	maxAdmissionCertificates = 256
	maxAdmissionCallers      = 4_096
	maxAdmissionCallerState  = 32_768
	maxAdmissionActive       = 10_000_000
)

func validateAdmissionPolicies(c *Config) []error {
	var errs []error
	if len(c.AdmissionPolicies) > maxAdmissionPolicies {
		errs = append(errs, fmt.Errorf("admission_policies: at most %d policies are supported", maxAdmissionPolicies))
	}

	for name, policy := range c.AdmissionPolicies {
		where := "admission_policies." + name
		if !validQuotaName(name) {
			errs = append(errs, fmt.Errorf("%s: name must be 1..%d ASCII letters, digits, '_' or '-'", where, maxQuotaNameBytes))
		}
		if policy.MaxCallers < 1 || policy.MaxCallers > maxAdmissionCallers {
			errs = append(errs, fmt.Errorf("%s.max_callers: must be between 1 and %d", where, maxAdmissionCallers))
		}
		if len(policy.Classes) == 0 {
			errs = append(errs, fmt.Errorf("%s.classes: at least one class is required", where))
		}
		if len(policy.Classes) > maxAdmissionClasses {
			errs = append(errs, fmt.Errorf("%s.classes: at most %d classes are supported", where, maxAdmissionClasses))
		}
		if len(policy.Classes) > 0 && policy.MaxCallers > maxAdmissionCallerState/len(policy.Classes) {
			errs = append(errs, fmt.Errorf("%s.max_callers: caller stores across classes are limited to %d entries", where, maxAdmissionCallerState))
		}
		if _, ok := policy.Classes["public"]; !ok {
			errs = append(errs, fmt.Errorf("%s.classes: required public fallback class is missing", where))
		}

		totalActive := 0
		totalAttemptRate, totalAttemptBurst := 0, 0
		for className, class := range policy.Classes {
			classWhere := where + ".classes." + className
			if !validQuotaName(className) {
				errs = append(errs, fmt.Errorf("%s: invalid class name", classWhere))
			}
			if err := validateQuotaLimit(class.Attempts); err != nil {
				errs = append(errs, fmt.Errorf("%s.attempts: %w", classWhere, err))
			} else {
				if class.Attempts.Rate > maxQuotaRate-totalAttemptRate {
					errs = append(errs, fmt.Errorf("%s.attempts.rate: total class attempt allocations exceed %d", classWhere, maxQuotaRate))
				} else {
					totalAttemptRate += class.Attempts.Rate
				}
				if class.Attempts.Burst > maxQuotaRate-totalAttemptBurst {
					errs = append(errs, fmt.Errorf("%s.attempts.burst: total class attempt allocations exceed %d", classWhere, maxQuotaRate))
				} else {
					totalAttemptBurst += class.Attempts.Burst
				}
			}
			if class.PerCallerAttempts != nil {
				if err := validateQuotaLimit(*class.PerCallerAttempts); err != nil {
					errs = append(errs, fmt.Errorf("%s.per_caller_attempts: %w", classWhere, err))
				} else if class.PerCallerAttempts.Rate > class.Attempts.Rate ||
					class.PerCallerAttempts.Burst > class.Attempts.Burst {
					errs = append(errs, fmt.Errorf("%s.per_caller_attempts: cannot exceed the class attempts limit", classWhere))
				}
			}
			if class.MaxActive < 1 || class.MaxActive > maxAdmissionActive {
				errs = append(errs, fmt.Errorf("%s.max_active: must be between 1 and %d", classWhere, maxAdmissionActive))
			} else if class.MaxActive > maxAdmissionActive-totalActive {
				errs = append(errs, fmt.Errorf("%s.max_active: total class reservations exceed %d", classWhere, maxAdmissionActive))
			} else {
				totalActive += class.MaxActive
			}
			if class.MaxActivePerCaller < 0 || class.MaxActivePerCaller > class.MaxActive {
				errs = append(errs, fmt.Errorf("%s.max_active_per_caller: must be between 0 and max_active", classWhere))
			}
		}

		classesByFingerprint := make(map[string]string, len(policy.Certificates))
		if len(policy.Certificates) > maxAdmissionCertificates {
			errs = append(errs, fmt.Errorf("%s.certificates: at most %d mappings are supported", where, maxAdmissionCertificates))
		}
		for i, match := range policy.Certificates {
			matchWhere := fmt.Sprintf("%s.certificates[%d]", where, i)
			if len(match.SHA256) != 64 || strings.ToLower(match.SHA256) != match.SHA256 {
				errs = append(errs, fmt.Errorf("%s.sha256: must be a lowercase 64-character SHA-256 fingerprint", matchWhere))
			} else if _, err := hex.DecodeString(match.SHA256); err != nil {
				errs = append(errs, fmt.Errorf("%s.sha256: must be hexadecimal", matchWhere))
			}
			if match.Class == "" || match.Class == "public" {
				errs = append(errs, fmt.Errorf("%s.class: must name a non-public class", matchWhere))
			} else if _, ok := policy.Classes[match.Class]; !ok {
				errs = append(errs, fmt.Errorf("%s.class: unknown class %q", matchWhere, match.Class))
			}
			if previous, ok := classesByFingerprint[match.SHA256]; ok {
				errs = append(errs, fmt.Errorf("%s.sha256: fingerprint is already assigned to class %q", matchWhere, previous))
			} else {
				classesByFingerprint[match.SHA256] = match.Class
			}
		}

		for className := range policy.Classes {
			if className == "public" {
				continue
			}
			mapped := false
			for _, mappedClass := range classesByFingerprint {
				if mappedClass == className {
					mapped = true
					break
				}
			}
			if !mapped {
				errs = append(errs, fmt.Errorf("%s.classes.%s: non-public class has no authorized certificate mapping", where, className))
			}
		}
	}

	usedTLS := make(map[string]bool)
	for i, server := range c.Servers {
		for j, location := range server.Locations {
			if location.AdmissionPolicy == "" {
				continue
			}
			where := fmt.Sprintf("servers[%d].locations[%d].admission_policy", i, j)
			policy, ok := c.AdmissionPolicies[location.AdmissionPolicy]
			if !ok {
				errs = append(errs, fmt.Errorf("%s: unknown policy %q", where, location.AdmissionPolicy))
				continue
			}
			listener, _ := SummarizeListenerAccessInputs(c, server.Listen)
			if len(policy.Certificates) > 0 && listener.TLSEnabled && listener.ClientAuthMode != "none" {
				usedTLS[location.AdmissionPolicy] = true
			}
		}
	}
	for name, policy := range c.AdmissionPolicies {
		if len(policy.Certificates) > 0 && !usedTLS[name] {
			errs = append(errs, fmt.Errorf("admission_policies.%s.certificates: requires an attached route on a TLS listener with client_auth enabled", name))
		}
	}

	return errs
}
