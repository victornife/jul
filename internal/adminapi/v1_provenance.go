// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package adminapi

// Configuration provenance labels. Route Test and config export read the
// configuration source; neither reads the serving generation (#807).
const (
	// ProvenanceSavedConfiguration is the configuration Jul saved under
	// managed authority.
	ProvenanceSavedConfiguration = "saved_configuration"
	// ProvenanceConfigurationSource is the operator-owned configuration source
	// under file-owned authority.
	ProvenanceConfigurationSource = "configuration_source"
)

// ConfigProvenance names the configuration a source-based read evaluated.
//
// The source and the serving generation are different things. They differ
// until a reload or apply publishes the source, and they also differ while a
// reload is pending, refused, failed or waiting for a restart. A client that
// needs to know whether the source is published compares ServingBaseVersion
// with SourceVersion (raw configuration revisions); the effective serving
// identity is serving_version in GET /api/v1/status.
type ConfigProvenance struct {
	// Source is saved_configuration under managed authority and
	// configuration_source under file-owned authority. It never names the
	// serving generation.
	Source string `json:"source"`
	// ConfigAuthority is the authority mode the label was chosen from.
	ConfigAuthority string `json:"config_authority"`
	// SourceVersion is the canonical version of the configuration that was
	// read. It is the same value as the response's base_version.
	SourceVersion string `json:"source_version"`
	// ServingBaseVersion is the raw configuration revision of the serving
	// snapshot, read when this response was built. It hashes unresolved
	// configuration the same way as SourceVersion, so equal values mean the
	// source and the serving snapshot had the same raw configuration revision;
	// resolved secret and environment values are not compared. It is not
	// GET /api/v1/status serving_version, which identifies the effective
	// configuration. Empty when no serving generation is observable.
	ServingBaseVersion string `json:"serving_base_version,omitempty"`
}
