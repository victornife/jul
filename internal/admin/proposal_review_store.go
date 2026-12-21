// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

const (
	proposalReviewCapacity = 128
	proposalReviewLifetime = time.Minute
)

var (
	errProposalReviewInvalid = errors.New("invalid or expired proposal review binding")
	errProposalReviewFull    = errors.New("proposal review capacity reached")
)

// proposalReview retains only fixed-size digests, not configuration or evidence.
type proposalReview struct {
	identity   [sha256.Size]byte
	target     [sha256.Size]byte
	source     [sha256.Size]byte
	intent     [sha256.Size]byte
	evidence   [sha256.Size]byte
	assessment [sha256.Size]byte
	expires    time.Time
}

type proposalReviewStore struct {
	mu      sync.Mutex
	reviews map[string]proposalReview
}

func (s *proposalReviewStore) put(now time.Time, review proposalReview) (string, error) {
	empty := [sha256.Size]byte{}
	if review.identity == empty || review.target == empty || review.source == empty ||
		review.intent == empty || review.evidence == empty || review.assessment == empty ||
		!review.expires.After(now) || review.expires.After(now.Add(proposalReviewLifetime)) {
		return "", errProposalReviewInvalid
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	token := "prv2_" + hex.EncodeToString(random[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reviews == nil {
		s.reviews = make(map[string]proposalReview)
	}
	for key, existing := range s.reviews {
		if !existing.expires.After(now) {
			delete(s.reviews, key)
		}
	}
	if len(s.reviews) >= proposalReviewCapacity {
		return "", errProposalReviewFull
	}
	if _, exists := s.reviews[token]; exists {
		return "", errors.New("proposal review token collision")
	}
	s.reviews[token] = review
	return token, nil
}

func (s *proposalReviewStore) get(now time.Time, token string) (proposalReview, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	review, ok := s.reviews[token]
	if !ok {
		return proposalReview{}, false
	}
	if !review.expires.After(now) {
		delete(s.reviews, token)
		return proposalReview{}, false
	}
	return review, true
}
