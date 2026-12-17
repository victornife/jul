// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

//go:build askjul || mcp

package docscorpus

import (
	"regexp"
	"runtime"
	"runtime/debug"

	"jul/internal/buildcaps"
	"jul/internal/buildmeta"
)

var sourceRevisionPattern = regexp.MustCompile(`^[0-9a-fA-F]{40,64}$`)

type BuildIdentity struct {
	Product        string          `json:"product"`
	Version        string          `json:"version"`
	Commit         string          `json:"commit"`
	Dirty          bool            `json:"dirty"`
	SourcePinned   bool            `json:"-"`
	OS             string          `json:"os"`
	Arch           string          `json:"arch"`
	ManifestDigest string          `json:"manifest_digest"`
	Capabilities   map[string]bool `json:"capabilities"`
}

func CurrentBuildIdentity(product string) BuildIdentity {
	identity := BuildIdentity{
		Product:      product,
		Version:      buildmeta.Version,
		Commit:       "unknown",
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		Capabilities: make(map[string]bool),
	}
	for _, flag := range buildcaps.Compiled().Named() {
		identity.Capabilities[flag.Name] = flag.Enabled
	}
	var revision, modified string
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified = setting.Value
			}
		}
	}
	if sourceRevisionPattern.MatchString(revision) {
		identity.Commit = revision
		identity.SourcePinned = modified == "false"
	}
	identity.Dirty = modified == "true"
	return identity
}

type SourceReference struct {
	TopicID      string `json:"topic_id"`
	Heading      string `json:"heading"`
	Source       string `json:"source"`
	Anchor       string `json:"anchor"`
	SourceDigest string `json:"source_digest"`
	SourceCommit string `json:"source_commit,omitempty"`
	SourcePinned bool   `json:"source_pinned"`
}

func (c *Corpus) SourceReference(topicID string, identity BuildIdentity) (SourceReference, bool) {
	topic, ok := c.Topic(topicID)
	if !ok {
		return SourceReference{}, false
	}
	return SourceReferenceForTopic(topic, identity), true
}

func SourceReferenceForTopic(topic Topic, identity BuildIdentity) SourceReference {
	ref := SourceReference{
		TopicID:      topic.ID,
		Heading:      topic.Heading,
		Source:       topic.Source,
		Anchor:       topic.Anchor,
		SourceDigest: topic.SHA256,
		SourcePinned: topic.ID != "build-capabilities" && identity.SourcePinned && !identity.Dirty,
	}
	if ref.SourcePinned {
		ref.SourceCommit = identity.Commit
	}
	return ref
}
