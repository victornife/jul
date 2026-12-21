// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package admin

import (
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"time"
)

func testProposalReview(now time.Time) proposalReview {
	digest := sha256.Sum256([]byte("fixture"))
	return proposalReview{
		identity: digest, target: digest, source: digest, intent: digest,
		evidence: digest, assessment: digest, expires: now.Add(proposalReviewLifetime),
	}
}

func TestProposalReviewStoreBoundsAndExpiry(t *testing.T) {
	var store proposalReviewStore
	now := time.Now()
	review := testProposalReview(now)
	token, err := store.put(now, review)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := store.get(now, token); !ok || got != review {
		t.Fatal("review binding was not retained")
	}
	if _, ok := store.get(review.expires, token); ok {
		t.Fatal("expired review must not be returned")
	}
	if _, ok := store.get(now, "unknown"); ok {
		t.Fatal("unknown review must not be returned")
	}
	for i := 0; i < proposalReviewCapacity; i++ {
		if _, err := store.put(now, review); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.put(now, review); !errors.Is(err, errProposalReviewFull) {
		t.Fatalf("capacity error = %v", err)
	}
	later := review.expires
	if _, err := store.put(later, testProposalReview(later)); err != nil {
		t.Fatalf("expired reviews were not pruned: %v", err)
	}
}

func TestProposalReviewStoreRejectsIncompleteBindings(t *testing.T) {
	now := time.Now()
	for _, mutate := range []func(*proposalReview){
		func(r *proposalReview) { r.identity = [sha256.Size]byte{} },
		func(r *proposalReview) { r.target = [sha256.Size]byte{} },
		func(r *proposalReview) { r.source = [sha256.Size]byte{} },
		func(r *proposalReview) { r.intent = [sha256.Size]byte{} },
		func(r *proposalReview) { r.evidence = [sha256.Size]byte{} },
		func(r *proposalReview) { r.assessment = [sha256.Size]byte{} },
		func(r *proposalReview) { r.expires = now },
		func(r *proposalReview) { r.expires = now.Add(proposalReviewLifetime + time.Nanosecond) },
	} {
		review := testProposalReview(now)
		mutate(&review)
		var store proposalReviewStore
		if _, err := store.put(now, review); !errors.Is(err, errProposalReviewInvalid) {
			t.Fatalf("invalid review error = %v", err)
		}
	}
}

func TestProposalReviewStoreConcurrentReads(t *testing.T) {
	var store proposalReviewStore
	now := time.Now()
	review := testProposalReview(now)
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token, err := store.put(now, review)
			if err != nil {
				t.Error(err)
				return
			}
			if got, ok := store.get(now, token); !ok || got != review {
				t.Error("concurrent review was not retained")
			}
		}()
	}
	wg.Wait()
}
