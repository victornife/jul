// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"encoding/hex"
	"fmt"
	"strings"

	"jul/internal/config"
)

func applyAdmissionPolicySet(c *config.Config, patch *admissionPolicyPatch) (string, error) {
	if patch == nil {
		return "", fmt.Errorf("admission_policy_set: admission_policy payload is required")
	}
	name := strings.TrimSpace(patch.Name)
	if !validAdmissionPatchName(name) {
		return "", fmt.Errorf("admission_policy_set: name must contain 1..64 ASCII letters, digits, '_' or '-'")
	}
	if patch.MaxCallers < 1 || patch.MaxCallers > 4096 {
		return "", fmt.Errorf("admission_policy_set: max_callers must be between 1 and 4096")
	}
	if len(patch.Classes) == 0 || len(patch.Classes) > 8 {
		return "", fmt.Errorf("admission_policy_set: classes must contain between 1 and 8 entries")
	}
	if len(patch.Certificates) > 256 {
		return "", fmt.Errorf("admission_policy_set: at most 256 certificate mappings are supported")
	}

	policy := config.AdmissionPolicyConfig{
		MaxCallers:   patch.MaxCallers,
		Classes:      make(map[string]config.AdmissionClassConfig, len(patch.Classes)),
		Certificates: make([]config.AdmissionCertificateMatch, 0, len(patch.Certificates)),
	}
	for _, certificate := range patch.Certificates {
		policy.Certificates = append(policy.Certificates, config.AdmissionCertificateMatch{
			SHA256: certificate.SHA256,
			Class:  certificate.Class,
		})
	}
	totalActive, totalRate, totalBurst := 0, 0, 0
	for name, class := range patch.Classes {
		if !validAdmissionPatchName(name) {
			return "", fmt.Errorf("admission_policy_set: invalid class name %q", name)
		}
		if class.Attempts.Rate < 1 || class.Attempts.Rate > 1_000_000_000 ||
			class.Attempts.Burst < 1 || class.Attempts.Burst > 1_000_000_000 {
			return "", fmt.Errorf("admission_policy_set: class %q attempts rate and burst must be between 1 and 1000000000", name)
		}
		if class.MaxActive < 1 || class.MaxActive > 10_000_000 {
			return "", fmt.Errorf("admission_policy_set: class %q max_active must be between 1 and 10000000", name)
		}
		if class.MaxActivePerCaller < 0 || class.MaxActivePerCaller > class.MaxActive {
			return "", fmt.Errorf("admission_policy_set: class %q max_active_per_caller must be between 0 and max_active", name)
		}
		if class.PerCallerAttempts != nil &&
			(class.PerCallerAttempts.Rate < 1 || class.PerCallerAttempts.Rate > class.Attempts.Rate ||
				class.PerCallerAttempts.Burst < 1 || class.PerCallerAttempts.Burst > class.Attempts.Burst) {
			return "", fmt.Errorf("admission_policy_set: class %q per_caller_attempts must be positive and cannot exceed attempts", name)
		}
		if class.MaxActive > 10_000_000-totalActive {
			return "", fmt.Errorf("admission_policy_set: total class max_active exceeds 10000000")
		}
		totalActive += class.MaxActive
		if class.Attempts.Rate > 1_000_000_000-totalRate || class.Attempts.Burst > 1_000_000_000-totalBurst {
			return "", fmt.Errorf("admission_policy_set: total class attempts exceed the 1000000000 request/second and burst ceiling")
		}
		totalRate += class.Attempts.Rate
		totalBurst += class.Attempts.Burst
		attempts := config.QuotaLimitConfig{Rate: class.Attempts.Rate, Burst: class.Attempts.Burst}
		var perCaller *config.QuotaLimitConfig
		if class.PerCallerAttempts != nil {
			perCaller = &config.QuotaLimitConfig{
				Rate:  class.PerCallerAttempts.Rate,
				Burst: class.PerCallerAttempts.Burst,
			}
		}
		policy.Classes[name] = config.AdmissionClassConfig{
			Attempts:           attempts,
			PerCallerAttempts:  perCaller,
			MaxActive:          class.MaxActive,
			MaxActivePerCaller: class.MaxActivePerCaller,
		}
	}
	if _, ok := policy.Classes["public"]; !ok {
		return "", fmt.Errorf("admission_policy_set: required public class is missing")
	}

	mappedClasses := make(map[string]bool)
	seenFingerprints := make(map[string]bool)
	for _, certificate := range policy.Certificates {
		if len(certificate.SHA256) != 64 || strings.ToLower(certificate.SHA256) != certificate.SHA256 {
			return "", fmt.Errorf("admission_policy_set: certificate SHA-256 must be lowercase 64-character hexadecimal")
		}
		if _, err := hex.DecodeString(certificate.SHA256); err != nil {
			return "", fmt.Errorf("admission_policy_set: certificate SHA-256 must be hexadecimal")
		}
		if seenFingerprints[certificate.SHA256] {
			return "", fmt.Errorf("admission_policy_set: certificate fingerprint %q is assigned more than once", certificate.SHA256)
		}
		seenFingerprints[certificate.SHA256] = true
		if certificate.Class == "" || certificate.Class == "public" {
			return "", fmt.Errorf("admission_policy_set: certificate class must name a non-public class")
		}
		if _, ok := policy.Classes[certificate.Class]; !ok {
			return "", fmt.Errorf("admission_policy_set: certificate mapping names unknown class %q", certificate.Class)
		}
		mappedClasses[certificate.Class] = true
	}
	for class := range policy.Classes {
		if class != "public" && !mappedClasses[class] {
			return "", fmt.Errorf("admission_policy_set: non-public class %q has no certificate mapping", class)
		}
	}
	if c.AdmissionPolicies == nil {
		c.AdmissionPolicies = make(map[string]config.AdmissionPolicyConfig)
	}
	c.AdmissionPolicies[name] = policy
	return fmt.Sprintf("admission policy %s saved", name), nil
}

func applyAdmissionPolicyRemove(c *config.Config, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("admission_policy_remove: policy name is required")
	}
	if _, ok := c.AdmissionPolicies[name]; !ok {
		return "", fmt.Errorf("admission_policy_remove: policy %q does not exist", name)
	}
	for i := range c.Servers {
		for j := range c.Servers[i].Locations {
			if c.Servers[i].Locations[j].AdmissionPolicy == name {
				return "", fmt.Errorf("admission_policy_remove: policy %q is still attached to a route", name)
			}
		}
	}
	delete(c.AdmissionPolicies, name)
	return fmt.Sprintf("admission policy %s removed", name), nil
}

func applyRouteAdmissionPolicy(c *config.Config, req patchRequest) (string, error) {
	location, err := findLocation(c, req.locationTarget())
	if err != nil {
		return "", err
	}
	if req.RouteAdmission == nil {
		return "", fmt.Errorf("route_set_admission_policy: route_admission payload is required")
	}
	name := strings.TrimSpace(req.RouteAdmission.Policy)
	if name == "" {
		location.AdmissionPolicy = ""
		return fmt.Sprintf("route %s%s early admission detached", req.Listen, req.Path), nil
	}
	if _, ok := c.AdmissionPolicies[name]; !ok {
		return "", fmt.Errorf("route_set_admission_policy: policy %q does not exist", name)
	}
	location.AdmissionPolicy = name
	return fmt.Sprintf("route %s%s early admission policy %s", req.Listen, req.Path, name), nil
}

func validAdmissionPatchName(name string) bool {
	if len(name) < 1 || len(name) > 64 {
		return false
	}
	for i := range name {
		ch := name[i]
		if ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' ||
			ch >= '0' && ch <= '9' || ch == '_' || ch == '-' {
			continue
		}
		return false
	}
	return true
}
