// Copyright 2026 Victor Niharra <vniharrafe@gmail.com>
// SPDX-License-Identifier: agpl

package downloadbudget

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func enableManager(t *testing.T, m *Manager, p Policy) {
	t.Helper()
	guard, err := m.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	if err := guard.Activate(p); err != nil {
		t.Fatal(err)
	}
}

func TestManagerSelectionPinsServingStateThroughDisable(t *testing.T) {
	m, err := NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	enableManager(t, m, Policy{Rate: 100, Burst: 65536})
	old := m.Current()
	pinned, releasePin := make(chan struct{}), make(chan struct{})
	selected := make(chan Selection, 1)
	var generation atomic.Int64
	generation.Store(1)
	var selectedGeneration int64
	go func() {
		budget, lease, err := m.SelectTrackedWith(func() {
			close(pinned)
			<-releasePin
			selectedGeneration = generation.Load()
		})
		selected <- Selection{Budget: budget, Lease: lease, Err: err}
	}()
	<-pinned
	started, published := make(chan struct{}), make(chan error, 1)
	go func() {
		close(started)
		pub, err := m.PreparePublication(context.Background(), nil)
		if err == nil {
			pub.CommitWith(func() { generation.Store(2) })
			pub.Release()
		}
		published <- err
	}()
	<-started
	close(releasePin)
	selection := <-selected
	if selection.Lease != nil {
		defer selection.Lease.Done()
	}
	if selection.Err != nil || selection.Budget != old || selectedGeneration != 1 {
		t.Fatalf("mixed selection: budget=%p old=%p generation=%d error=%v",
			selection.Budget, old, selectedGeneration, selection.Err)
	}
	// Disable must complete even though the old selection's lease is held.
	select {
	case err := <-published:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("disable waited for the pinned old request")
	}
	budget, lease, err := m.SelectTrackedWith(func() { selectedGeneration = generation.Load() })
	if lease != nil {
		defer lease.Done()
	}
	if err != nil || budget != nil || selectedGeneration != 2 {
		t.Fatalf("disabled selection: budget=%p generation=%d error=%v", budget, selectedGeneration, err)
	}
}

func TestManagerPreparedPublicationPreservesLiveStateAndCredit(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(2, 2, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	initial := Policy{Rate: 10, Burst: 100}
	enableManager(t, m, initial)
	b := m.Current()
	settle(t, acquire(t, b, 100), 75)
	lower := Policy{Rate: 20, Burst: 50}
	lease, err := b.ProtectMinimumBurst(80)
	if err != nil {
		t.Fatal(err)
	}
	if publication, err := m.PreparePublication(context.Background(), &lower); !errors.Is(err, ErrInvalid) {
		if publication != nil {
			publication.Release()
		}
		t.Fatalf("conflicting active burst lease: %v", err)
	}
	lease.Release()
	publication, err := m.PreparePublication(context.Background(), &lower)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Select(); !errors.Is(err, ErrTransition) {
		t.Fatalf("selection during publication: %v", err)
	}
	if _, err := b.ProtectMinimumBurst(80); !errors.Is(err, ErrInvalid) {
		t.Fatalf("new conflicting burst lease: %v", err)
	}
	if err := b.Reconfigure(lower); !errors.Is(err, ErrTransition) {
		t.Fatalf("uncoordinated reconfiguration: %v", err)
	}
	if got := b.Snapshot(); got.Policy != initial || got.AvailableBytes != 25 {
		t.Fatalf("prepare changed live budget: %+v", got)
	}
	publication.Release()
	if got := b.Snapshot(); got.Policy != initial || got.AvailableBytes != 25 {
		t.Fatalf("aborted publication changed live budget: %+v", got)
	}
	publication, err = m.PreparePublication(context.Background(), &lower)
	if err != nil {
		t.Fatal(err)
	}
	c.advance(time.Second)
	publication.Commit()
	publication.Release()
	if got := b.Snapshot(); got.Policy != lower || got.AvailableBytes != 35 || m.Current() != b {
		t.Fatalf("committed publication: %+v", got)
	}
}

func TestManagerScopePublicationDrainsTrackedUnpacedSelections(t *testing.T) {
	m, err := NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	policy := Policy{Rate: 1, Burst: 10}
	enableManager(t, m, policy)
	budget, unpaced, err := m.SelectTracked()
	if err != nil || budget != m.Current() || unpaced == nil {
		t.Fatalf("tracked selection: budget %p lease %p error %v", budget, unpaced, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		publication, err := m.PreparePublication(ctx, &policy)
		if publication != nil {
			publication.Release()
		}
		result <- err
	}()
	waitFor(t, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.enabling
	})
	if _, _, err := m.SelectTracked(); !errors.Is(err, ErrTransition) {
		t.Fatalf("selection during scope change: %v", err)
	}
	select {
	case err := <-result:
		t.Fatalf("publication passed an active unpaced selection: %v", err)
	default:
	}
	unpaced.Done()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("publication did not finish after the selection drained")
	}
	if m.Current() != budget {
		t.Fatal("aborted scope publication changed the budget")
	}
	next, lease, err := m.SelectTracked()
	if err != nil || next != budget || lease == nil {
		t.Fatalf("selection after scope publication: budget %p lease %p error %v", next, lease, err)
	}
	lease.Done()
}

func TestManagerUnchangedScopeFencePreservesTrackedSelections(t *testing.T) {
	m, err := NewManager(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	policy := Policy{Rate: 1, Burst: 10}
	if _, err := m.PrepareUnchangedScopePublication(context.Background(), policy); !errors.Is(err, ErrTransition) {
		t.Fatalf("unchanged-scope fence accepted a disabled budget: %v", err)
	}
	enableManager(t, m, policy)
	budget, held, err := m.SelectTracked()
	if err != nil {
		t.Fatal(err)
	}
	defer held.Done()
	if _, err := m.PrepareUnchangedScopePublication(context.Background(), Policy{Rate: 2, Burst: 10}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unchanged-scope fence accepted a policy change: %v", err)
	}
	publication, err := m.PrepareUnchangedScopePublication(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.SelectTracked(); !errors.Is(err, ErrTransition) {
		publication.Release()
		t.Fatalf("selection during unchanged-scope fence: %v", err)
	}
	publication.Commit()
	publication.Release()
	selected, lease, err := m.SelectTracked()
	if err != nil || selected != budget || lease == nil {
		t.Fatalf("selection after fence: budget %p lease %p error %v", selected, lease, err)
	}
	lease.Done()
}

func TestManagerTuningKeepsSelectionsAndCredit(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(2, 4, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	initial := Policy{Rate: 10, Burst: 100}
	enableManager(t, m, initial)
	b := m.Current()
	settle(t, acquire(t, b, 80), 60)
	held := acquire(t, b, 15)

	tune := func(policy Policy, commit bool) {
		t.Helper()
		pub, err := m.PrepareTuning(context.Background(), policy)
		if err != nil {
			t.Fatal(err)
		}
		defer pub.Release()
		selected, lease, err := m.Select()
		if err != nil || selected != b || lease != nil {
			t.Fatalf("selection during tuning: budget %p, lease %v, error %v", selected, lease, err)
		}
		if err := m.Configure(nil); !errors.Is(err, ErrTransition) {
			t.Fatalf("concurrent disable: %v", err)
		}
		if _, err := m.PreparePublication(context.Background(), &policy); !errors.Is(err, ErrTransition) {
			t.Fatalf("concurrent publication: %v", err)
		}
		if commit {
			pub.Commit()
		}
	}
	check := func(policy Policy, credit int64) {
		t.Helper()
		got := b.Snapshot()
		if got.Policy != policy || got.AvailableBytes != credit || m.Current() != b {
			t.Fatalf("budget = %+v, want policy %+v and %d bytes", got, policy, credit)
		}
	}

	rateOnly := Policy{Rate: 20, Burst: 100}
	pub, err := m.PrepareTuning(context.Background(), rateOnly)
	if err != nil {
		t.Fatal(err)
	}
	if selected, lease, err := m.Select(); err != nil || selected != b || lease != nil {
		pub.Release()
		t.Fatalf("selection during rate edit: %p %v %v", selected, lease, err)
	}
	check(initial, 25)
	c.advance(time.Second)
	pub.Commit()
	pub.Release()
	check(rateOnly, 35)
	settle(t, held, 10)
	if err := held.Settle(0); !errors.Is(err, ErrSettled) {
		t.Fatalf("second settlement: %v", err)
	}
	check(rateOnly, 40)

	burstOnly := Policy{Rate: 20, Burst: 30}
	tune(burstOnly, true)
	check(burstOnly, 30)
	raised := Policy{Rate: 20, Burst: 120}
	tune(raised, true)
	check(raised, 30)
	c.advance(time.Second)
	combined := Policy{Rate: 5, Burst: 35}
	tune(combined, true)
	check(combined, 35)
	tune(Policy{Rate: 100, Burst: 100}, false)
	check(combined, 35)
	tune(initial, true)
	check(initial, 35)
}

func TestManagerTuningValidationAndReservation(t *testing.T) {
	m, err := NewManager(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	policy := Policy{Rate: 1, Burst: 100}
	if _, err := m.PrepareTuning(context.Background(), policy); !errors.Is(err, ErrTransition) {
		t.Fatalf("tuning while disabled: %v", err)
	}
	enableManager(t, m, policy)
	b := m.Current()
	lease, err := b.ProtectMinimumBurst(80)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PrepareTuning(context.Background(), Policy{Rate: 1, Burst: 50}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("conflicting active writer: %v", err)
	}
	lease.Release()
	publication, err := m.PrepareTuning(context.Background(), Policy{Rate: 2, Burst: 50})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.ProtectMinimumBurst(80); !errors.Is(err, ErrInvalid) {
		publication.Release()
		t.Fatalf("conflicting new writer: %v", err)
	}
	if _, _, err := m.Select(); err != nil {
		publication.Release()
		t.Fatalf("validation reservation fenced selection: %v", err)
	}
	publication.Release()
	lease, err = b.ProtectMinimumBurst(80)
	if err != nil {
		t.Fatalf("abort did not release burst reservation: %v", err)
	}
	lease.Release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.PrepareTuning(ctx, policy); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled tuning: %v", err)
	}
	if got := b.Snapshot().Policy; got != policy {
		t.Fatalf("failed tuning changed policy: %+v", got)
	}
}

func TestManagerTuningPublishesWholePolicies(t *testing.T) {
	m, err := NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	first, second := Policy{Rate: 10, Burst: 100}, Policy{Rate: 20, Burst: 200}
	enableManager(t, m, first)
	b := m.Current()
	published := first
	done := make(chan struct{})
	invalid := make(chan [2]Policy, 1)
	var readers sync.WaitGroup
	for i := 0; i < 4; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				b.mu.Lock()
				p, state := b.policy, published
				b.mu.Unlock()
				if p != state || (p != first && p != second) {
					select {
					case invalid <- [2]Policy{p, state}:
					default:
					}
					return
				}
			}
		}()
	}
	for i := 0; i < 500; i++ {
		policy := first
		if i%2 == 0 {
			policy = second
		}
		publication, err := m.PrepareTuning(context.Background(), policy)
		if err != nil {
			close(done)
			readers.Wait()
			t.Fatal(err)
		}
		publication.CommitWith(func() { published = policy })
		publication.Release()
	}
	close(done)
	readers.Wait()
	select {
	case p := <-invalid:
		t.Fatalf("observed inconsistent budget and published policy: %+v", p)
	default:
	}
}

func TestManagerPreparedPublicationCloseWaitsForRelease(t *testing.T) {
	m, err := NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	policy := Policy{Rate: 1, Burst: 10}
	publication, err := m.PreparePublication(context.Background(), &policy)
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() { m.Close(); close(closed) }()
	publication.Commit()
	publication.Release()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("close did not finish after publication")
	}
	if m.Current() != nil {
		t.Fatal("close left a budget active")
	}
}

func TestManagerPreparedPublicationCancellationAndClose(t *testing.T) {
	for _, action := range []string{"cancel", "close"} {
		t.Run(action, func(t *testing.T) {
			m, err := NewManager(1, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			_, lease, err := m.Select()
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Done()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				policy := Policy{Rate: 1, Burst: 10}
				p, err := m.PreparePublication(ctx, &policy)
				if p != nil {
					p.Release()
				}
				result <- err
			}()
			waitFor(t, func() bool {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.enabling
			})
			if _, err := m.PreparePublication(context.Background(), nil); !errors.Is(err, ErrTransition) {
				t.Fatalf("concurrent publication: %v", err)
			}
			want := context.Canceled
			if action == "cancel" {
				cancel()
			} else {
				m.Close()
				want = ErrClosed
			}
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("publication error = %v, want %v", err, want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("publication did not wake")
			}
			if m.Current() != nil {
				t.Fatal("failed publication changed current budget")
			}
			if action == "cancel" {
				_, next, err := m.Select()
				if err != nil || next == nil {
					t.Fatalf("selection after cancellation: %v", err)
				}
				next.Done()
			} else if _, err := m.PreparePublication(context.Background(), nil); !errors.Is(err, ErrClosed) {
				t.Fatalf("publication after close: %v", err)
			}
		})
	}
}

func TestManagerPreparedPublicationRejectsInvalidOrClosed(t *testing.T) {
	m, err := NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.PreparePublication(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("already cancelled: %v", err)
	}
	if _, err := m.PreparePublication(context.Background(), &Policy{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid policy: %v", err)
	}
	policy := Policy{Rate: 1, Burst: 10}
	enableManager(t, m, policy)
	m.Current().Close()
	if _, err := m.PreparePublication(context.Background(), &policy); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed budget: %v", err)
	}
	if _, _, err := m.Select(); err != nil {
		t.Fatalf("failed publication left selection fenced: %v", err)
	}
}

func TestManagerPreservesCreditAcrossDisableAndReenable(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(2, 2, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if m.Current() != nil {
		t.Fatal("new manager must be disabled")
	}
	first := Policy{Rate: 10, Burst: 10}
	if err := m.Configure(&first); !errors.Is(err, ErrTransition) {
		t.Fatalf("unguarded initial enable: %v", err)
	}
	enableManager(t, m, first)
	if err := m.Configure(&first); err != nil {
		t.Fatalf("active policy update: %v", err)
	}
	old := m.Current()
	grant := acquire(t, old, 10)
	settle(t, grant, 8)
	if err := m.Configure(nil); err != nil || m.Current() != nil {
		t.Fatalf("disable: error %v, current %p", err, m.Current())
	}
	if snapshot, enabled := m.Snapshot(); enabled || snapshot.Policy != first || snapshot.AvailableBytes != 2 {
		t.Fatalf("disabled snapshot lost retained budget: %+v, enabled %t", snapshot, enabled)
	}
	c.advance(200 * time.Millisecond)
	second := Policy{Rate: 20, Burst: 20}
	enableManager(t, m, second)
	if m.Current() != old {
		t.Fatal("re-enable replaced a budget retained by an old response")
	}
	if got := old.Snapshot().AvailableBytes; got != 4 {
		t.Fatalf("credit after re-enable = %d, want 2 remaining + 2 old-rate refill", got)
	}
	settle(t, acquire(t, old, 4), 4)
	for i := 0; i < 10; i++ {
		if err := m.Configure(nil); err != nil {
			t.Fatal(err)
		}
		enableManager(t, m, second)
	}
	if got := old.Snapshot().AvailableBytes; got != 0 {
		t.Fatalf("toggles minted %d bytes", got)
	}
	c.advance(250 * time.Millisecond)
	if got := old.Snapshot().AvailableBytes; got != 5 {
		t.Fatalf("new-rate refill = %d, want 5", got)
	}
}

func TestManagerReenableRespectsActiveBurstLease(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(1, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	policy := Policy{Rate: 10, Burst: 100}
	enableManager(t, m, policy)
	b := m.Current()
	lease, err := b.ProtectMinimumBurst(80)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	guard, err := m.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	reduced := Policy{Rate: 20, Burst: 50}
	if err := guard.Activate(reduced); !errors.Is(err, ErrInvalid) || m.Current() != nil {
		t.Fatalf("unsafe activation: error %v, current %p", err, m.Current())
	}
	if got := b.Snapshot().AvailableBytes; got != 100 {
		t.Fatalf("rejected activation changed credit: %d", got)
	}
	lease.Release()
	if err := guard.Activate(reduced); err != nil || m.Current() != b {
		t.Fatalf("activation after lease release: error %v, current %p", err, m.Current())
	}
}

func TestManagerPublicationFailureDoesNotChangeBudget(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(1, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	enableManager(t, m, Policy{Rate: 10, Burst: 100})
	b := m.Current()
	settle(t, acquire(t, b, 100), 30)
	lease, err := b.ProtectMinimumBurst(80)
	if err != nil {
		t.Fatal(err)
	}
	called := false
	policy := Policy{Rate: 20, Burst: 50}
	if err := m.ConfigureWith(&policy, func() error { called = true; return nil }); !errors.Is(err, ErrInvalid) || called {
		t.Fatalf("unsafe update: error %v, publish called %t", err, called)
	}
	lease.Release()
	failure := errors.New("publication failed")
	if err := m.ConfigureWith(&policy, func() error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("failed publication: %v", err)
	}
	if m.Current() != b || b.Snapshot().AvailableBytes != 70 {
		t.Fatal("failed publication changed the active budget")
	}
	c.advance(time.Second)
	if got := b.Snapshot().AvailableBytes; got != 80 {
		t.Fatalf("refill after failure = %d, want old rate", got)
	}
	if err := m.ConfigureWith(nil, func() error { return failure }); !errors.Is(err, failure) || m.Current() != b {
		t.Fatalf("failed disable: %v", err)
	}
	if err := m.ConfigureWith(nil, func() error { return nil }); err != nil || m.Current() != nil {
		t.Fatalf("disable: %v", err)
	}
	guard, err := m.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	if err := guard.ActivateWith(policy, func() error { return failure }); !errors.Is(err, failure) || m.Current() != nil {
		t.Fatalf("failed activation: %v", err)
	}
	if got := b.Snapshot().AvailableBytes; got != 80 {
		t.Fatalf("failed activation changed retained credit: %d", got)
	}
	if err := guard.ActivateWith(policy, func() error { return nil }); err != nil || m.Current() != b {
		t.Fatalf("activation after failed publication: %v", err)
	}
}

func TestManagerActivationFinalizesAfterUnlockOnSuccessAndFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure"}[fail], func(t *testing.T) {
			m, err := NewManager(0, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			guard, err := m.PrepareEnable(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer guard.Release()
			failure := errors.New("publication failed")
			finished := make(chan error, 1)
			result := make(chan error, 1)
			go func() {
				result <- guard.ActivateWithFinalizer(Policy{Rate: 1, Burst: 10}, func() (func(), error) {
					finalize := func() {
						_, lease, err := m.Select()
						if lease != nil {
							lease.Done()
						}
						finished <- err
					}
					if fail {
						return finalize, failure
					}
					return finalize, nil
				})
			}()
			select {
			case err := <-result:
				if fail && !errors.Is(err, failure) || !fail && err != nil {
					t.Fatalf("activation error = %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("activation finalizer could not acquire the manager lock")
			}
			select {
			case err := <-finished:
				if !errors.Is(err, ErrTransition) {
					t.Fatalf("finalizer selection = %v, want transition", err)
				}
			default:
				t.Fatal("activation did not run finalizer")
			}
			if (m.Current() == nil) != fail {
				t.Fatalf("current budget after activation = %p, failure = %t", m.Current(), fail)
			}
		})
	}
}

func TestManagerConfigurationFailureRunsFinalizerAfterUnlock(t *testing.T) {
	m, err := NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	policy := Policy{Rate: 1, Burst: 10}
	enableManager(t, m, policy)
	budget := m.Current()
	if err := m.ConfigureWithFinalizer(&policy, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil publication = %v", err)
	}
	failure := errors.New("publication failed")
	finalized := make(chan *Budget, 1)
	result := make(chan error, 1)
	go func() {
		result <- m.ConfigureWithFinalizer(nil, func() (func(), error) {
			return func() {
				current, lease, err := m.Select()
				if err != nil || lease != nil {
					if lease != nil {
						lease.Done()
					}
					finalized <- nil
					return
				}
				finalized <- current
			}, failure
		})
	}()
	select {
	case err := <-result:
		if !errors.Is(err, failure) {
			t.Fatalf("configuration error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("configuration finalizer could not acquire the manager lock")
	}
	if got := <-finalized; got != budget || m.Current() != budget {
		t.Fatal("failed publication disabled the existing budget")
	}
}

func TestManagerPublicationSerializesBurstProtection(t *testing.T) {
	m, err := NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	enableManager(t, m, Policy{Rate: 1, Burst: 100})
	b := m.Current()
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	updated := make(chan error, 1)
	go func() {
		policy := Policy{Rate: 1, Burst: 60}
		updated <- m.ConfigureWith(&policy, func() error {
			// A test-only barrier makes the publication critical section observable.
			close(started)
			<-release
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("publication did not start")
	}
	protected := make(chan error, 1)
	go func() {
		lease, err := b.ProtectMinimumBurst(80)
		if lease != nil {
			lease.Release()
		}
		protected <- err
	}()
	releaseOnce.Do(func() { close(release) })
	select {
	case err := <-updated:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("publication did not finish")
	}
	select {
	case err := <-protected:
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("burst lease after reduction: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("burst protection did not finish")
	}
}

func TestManagerPublicationUsesValidatedPolicySnapshot(t *testing.T) {
	m, err := NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	enableManager(t, m, Policy{Rate: 1, Burst: 100})
	policy := Policy{Rate: 1, Burst: 50}
	if err := m.ConfigureWith(&policy, func() error {
		policy.Burst = 0
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := m.Current().Snapshot().AvailableBytes; got != 50 {
		t.Fatalf("committed credit = %d, want validated burst 50", got)
	}
}

func TestManagerPublicationRejectsClosedBudget(t *testing.T) {
	m, err := NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	policy := Policy{Rate: 1, Burst: 10}
	enableManager(t, m, policy)
	m.Current().Close()
	called := false
	err = m.ConfigureWith(&policy, func() error {
		called = true
		return nil
	})
	if !errors.Is(err, ErrClosed) || called {
		t.Fatalf("closed budget: error %v, publish called %t", err, called)
	}
}

func TestManagerActivationCommitsAfterSuccessfulPublication(t *testing.T) {
	m, err := NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	guard, err := m.PrepareEnable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	if err := guard.ActivateWith(Policy{Rate: 1, Burst: 1}, func() error {
		cancel()
		return nil
	}); err != nil {
		t.Fatalf("activation after successful publication: %v", err)
	}
	if m.Current() == nil {
		t.Fatal("successful publication did not activate the budget")
	}
}

type activationNotifyingContext struct {
	context.Context
	checked chan struct{}
	once    sync.Once
}

func (c *activationNotifyingContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.checked) })
	return err
}

func TestManagerActivationCancellationWhileWaitingForBudget(t *testing.T) {
	m, err := NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	policy := Policy{Rate: 1, Burst: 10}
	enableManager(t, m, policy)
	b := m.Current()
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	guard, err := m.PrepareEnable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	notifying := &activationNotifyingContext{Context: ctx, checked: make(chan struct{})}
	guard.ctx = notifying
	b.mu.Lock()
	var unlock sync.Once
	defer unlock.Do(b.mu.Unlock)
	called := make(chan struct{}, 1)
	result := make(chan error, 1)
	go func() {
		result <- guard.ActivateWith(policy, func() error {
			called <- struct{}{}
			return nil
		})
	}()
	select {
	case <-notifying.checked:
	case <-time.After(time.Second):
		t.Fatal("activation did not check its context")
	}
	cancel()
	unlock.Do(b.mu.Unlock)
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("activation error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("activation did not finish")
	}
	select {
	case <-called:
		t.Fatal("publication ran after cancellation")
	default:
	}
	if m.Current() != nil {
		t.Fatal("cancelled activation changed the active budget")
	}
}

func TestManagerDisablePreservesWaitersAndCloseWakesThem(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(1, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := Policy{Rate: 1, Burst: 1}
	enableManager(t, m, p)
	old := m.Current()
	grant := acquire(t, old, 1)
	result := make(chan error, 1)
	go func() {
		_, err := old.Acquire(context.Background(), 1)
		result <- err
	}()
	waitFor(t, func() bool { return old.Snapshot().Waiters == 1 })
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	if old.Snapshot().Closed || m.Current() != nil {
		t.Fatal("disable closed the old budget or left it selected")
	}
	m.Close()
	if err := <-result; !errors.Is(err, ErrClosed) {
		t.Fatalf("waiter error = %v, want closed", err)
	}
	settle(t, grant, 0)
	if err := m.Configure(&p); !errors.Is(err, ErrClosed) {
		t.Fatalf("configure after close = %v", err)
	}
	m.Close()
}

func TestManagerDisabledWaiterContinuesOnSameBudget(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(1, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := Policy{Rate: 1, Burst: 1}
	enableManager(t, m, p)
	old := m.Current()
	held := acquire(t, old, 1)
	result := make(chan *Grant, 1)
	errs := make(chan error, 1)
	go func() {
		grant, err := old.Acquire(context.Background(), 1)
		if err != nil {
			errs <- err
			return
		}
		result <- grant
	}()
	waitFor(t, func() bool { return old.Snapshot().Waiters == 1 })
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	settle(t, held, 0)
	var granted *Grant
	select {
	case granted = <-result:
	case err := <-errs:
		t.Fatalf("disabled waiter failed: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("disabled waiter did not resume")
	}
	enableManager(t, m, p)
	if m.Current() != old || old.Snapshot().Outstanding != 1 || old.Snapshot().AvailableBytes != 0 {
		t.Fatalf("re-enable lost outstanding grant: %+v", old.Snapshot())
	}
	settle(t, granted, 1)
}

func TestManagerReenableClampsRefundFromOldGrant(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(0, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := Policy{Rate: 1, Burst: 10}
	enableManager(t, m, p)
	old := m.Current()
	grant := acquire(t, old, 10)
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	reduced := Policy{Rate: 1, Burst: 3}
	enableManager(t, m, reduced)
	settle(t, grant, 0)
	if m.Current() != old || old.Snapshot().AvailableBytes != 3 {
		t.Fatalf("refund across re-enable = %+v, want three bytes", old.Snapshot())
	}
}

func TestManagerRejectsInvalidConfigurationWithoutChangingState(t *testing.T) {
	for _, limits := range [][2]int{{-1, 1}, {MaxWaiters + 1, 1}, {0, 0}, {0, MaxOutstanding + 1}} {
		if _, err := NewManager(limits[0], limits[1]); !errors.Is(err, ErrInvalid) {
			t.Fatalf("limits %v: %v", limits, err)
		}
	}
	if _, err := newManager(0, 1, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil clock: %v", err)
	}
	m, err := NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	invalid := Policy{Rate: 0, Burst: 4}
	if err := m.Configure(&invalid); !errors.Is(err, ErrInvalid) || m.Current() != nil {
		t.Fatalf("invalid initial update: error %v, current %p", err, m.Current())
	}
	p := Policy{Rate: 1, Burst: 2}
	enableManager(t, m, p)
	old := m.Current()
	if err := m.Configure(&invalid); !errors.Is(err, ErrInvalid) || m.Current() != old {
		t.Fatalf("invalid update: error %v, current %p", err, m.Current())
	}
	if got := old.Snapshot().AvailableBytes; got != 2 {
		t.Fatalf("invalid update changed available credit to %d", got)
	}
}

func TestManagerConcurrentSelectionsAndReconfiguration(t *testing.T) {
	m, err := NewManager(0, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	p := Policy{Rate: MaxRate, Burst: 1024}
	enableManager(t, m, p)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for range 300 {
				if budget := m.Current(); budget != nil {
					grant, err := budget.Acquire(context.Background(), 1)
					if err != nil {
						if !errors.Is(err, ErrQueueFull) {
							t.Errorf("acquire: %v", err)
						}
						continue
					}
					if err := grant.Settle(1); err != nil {
						t.Errorf("settle: %v", err)
					}
				}
			}
		})
	}
	for range 300 {
		if err := m.Configure(nil); err != nil {
			t.Fatal(err)
		}
		enableManager(t, m, p)
	}
	workers.Wait()
}

func BenchmarkManagerDisabledTransitionTracking(b *testing.B) {
	m, err := NewManager(1, 1)
	if err != nil {
		b.Fatal(err)
	}
	defer m.Close()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			budget, lease, err := m.Select()
			if err != nil || budget != nil || lease == nil {
				b.Errorf("disabled selection: budget %p lease %p error %v", budget, lease, err)
				return
			}
			lease.Done()
		}
	})
}

func TestManagerEnableDrainsUnpacedSelections(t *testing.T) {
	c := &clock{now: time.Unix(1, 0)}
	m, err := newManager(1, 1, c.read)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	budget, lease, err := m.Select()
	if err != nil || budget != nil || lease == nil {
		t.Fatalf("disabled selection: budget %p lease %p error %v", budget, lease, err)
	}
	_, secondLease, err := m.Select()
	if err != nil || secondLease == nil {
		t.Fatalf("second disabled selection: %v", err)
	}
	p := Policy{Rate: 1, Burst: 10}
	if err := m.Configure(&p); !errors.Is(err, ErrTransition) {
		t.Fatalf("unguarded enable with unpaced response: %v", err)
	}
	result := make(chan *EnableGuard, 1)
	errs := make(chan error, 1)
	go func() {
		guard, err := m.PrepareEnable(context.Background())
		if err != nil {
			errs <- err
			return
		}
		result <- guard
	}()
	waitFor(t, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.enabling
	})
	if _, _, err := m.Select(); !errors.Is(err, ErrTransition) {
		t.Fatalf("selection during drain: %v", err)
	}
	if _, err := m.PrepareEnable(context.Background()); !errors.Is(err, ErrTransition) {
		t.Fatalf("concurrent prepare: %v", err)
	}
	if err := m.Configure(nil); !errors.Is(err, ErrTransition) {
		t.Fatalf("configuration during drain: %v", err)
	}
	select {
	case <-result:
		t.Fatal("enable prepared before the unpaced response finished")
	default:
	}
	lease.Done()
	lease.Done()
	m.mu.Lock()
	select {
	case <-m.drained:
		m.mu.Unlock()
		t.Fatal("drain completed with another unpaced response still active")
	default:
	}
	m.mu.Unlock()
	secondLease.Done()
	var guard *EnableGuard
	select {
	case guard = <-result:
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("enable did not finish draining")
	}
	if _, _, err := m.Select(); !errors.Is(err, ErrTransition) {
		t.Fatalf("selection before publication: %v", err)
	}
	if err := guard.Activate(p); err != nil {
		t.Fatal(err)
	}
	if err := guard.Activate(p); !errors.Is(err, ErrSettled) {
		t.Fatalf("second activation: %v", err)
	}
	if _, _, err := m.Select(); !errors.Is(err, ErrTransition) {
		t.Fatalf("selection during publication: %v", err)
	}
	guard.Release()
	guard.Release()
	budget, lease, err = m.Select()
	if err != nil || budget == nil || lease != nil {
		t.Fatalf("enabled selection: budget %p lease %p error %v", budget, lease, err)
	}
	settle(t, acquire(t, budget, 7), 7)
	if err := m.Configure(nil); err != nil {
		t.Fatal(err)
	}
	_, lease, err = m.Select()
	if err != nil || lease == nil {
		t.Fatalf("disabled selection after disable: %v", err)
	}
	if err := m.Configure(&p); !errors.Is(err, ErrTransition) {
		t.Fatalf("re-enable ignored active unpaced response: %v", err)
	}
	lease.Done()
	guard, err = m.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Release()
	if err := guard.Activate(p); err != nil || m.Current() != budget {
		t.Fatalf("re-enable lost previous budget: %v", err)
	}
	if got := budget.Snapshot().AvailableBytes; got != 3 {
		t.Fatalf("re-enable changed existing credit: got %d, want 3", got)
	}
}

func TestManagerEnableCancellationAndClose(t *testing.T) {
	for _, action := range []string{"cancel", "close"} {
		t.Run(action, func(t *testing.T) {
			m, err := NewManager(1, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			_, lease, err := m.Select()
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Done()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				guard, err := m.PrepareEnable(ctx)
				if guard != nil {
					guard.Release()
				}
				result <- err
			}()
			waitFor(t, func() bool {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.enabling
			})
			want := context.Canceled
			if action == "cancel" {
				cancel()
			} else {
				m.Close()
				want = ErrClosed
			}
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("prepare error = %v, want %v", err, want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("prepare did not wake")
			}
			if m.Current() != nil {
				t.Fatal("failed enable changed current budget")
			}
			if action == "cancel" {
				_, next, err := m.Select()
				if err != nil || next == nil {
					t.Fatalf("selection after cancellation: %v", err)
				}
				next.Done()
			}
		})
	}
}

func TestManagerEnableGuardRejectsCanceledAndInvalidActivation(t *testing.T) {
	m, err := NewManager(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx, cancel := context.WithCancel(context.Background())
	guard, err := m.PrepareEnable(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Activate(Policy{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid activation: %v", err)
	}
	cancel()
	if err := guard.Activate(Policy{Rate: 1, Burst: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled activation: %v", err)
	}
	guard.Release()
	if m.Current() != nil {
		t.Fatal("failed activation changed current budget")
	}
	if err := guard.Activate(Policy{Rate: 1, Burst: 1}); !errors.Is(err, ErrSettled) {
		t.Fatalf("released guard activation: %v", err)
	}
	if _, err := m.PrepareEnable(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("prepare with canceled context: %v", err)
	}
	guard, err = m.PrepareEnable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.Close()
	if err := guard.Activate(Policy{Rate: 1, Burst: 1}); !errors.Is(err, ErrClosed) {
		t.Fatalf("activation after close: %v", err)
	}
	guard.Release()
	if _, _, err := m.Select(); !errors.Is(err, ErrClosed) {
		t.Fatalf("selection after close: %v", err)
	}
}

func TestManagerEnableConcurrentSelections(t *testing.T) {
	m, err := NewManager(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	var workers sync.WaitGroup
	stop := make(chan struct{})
	for range 4 {
		workers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				budget, lease, err := m.Select()
				if err != nil {
					if !errors.Is(err, ErrTransition) {
						t.Errorf("selection: %v", err)
					}
					continue
				}
				if (budget == nil) == (lease == nil) {
					t.Errorf("selection budget %p lease %p", budget, lease)
				}
				if lease != nil {
					lease.Done()
				}
			}
		})
	}
	defer func() {
		close(stop)
		workers.Wait()
	}()
	p := Policy{Rate: 1, Burst: 1}
	for range 20 {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		guard, err := m.PrepareEnable(ctx)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if err := guard.Activate(p); err != nil {
			guard.Release()
			cancel()
			t.Fatal(err)
		}
		guard.Release()
		cancel()
		if err := m.Configure(nil); err != nil {
			t.Fatal(err)
		}
	}
}

func TestUnrelatedSelectionContinuesDuringScopedClassification(t *testing.T) {
	m, err := NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	_, lease, err := m.SelectScopedWith(nil, "affected")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Done()
	_, active, err := m.SelectScopedWith(nil, "affected")
	if err != nil {
		t.Fatal(err)
	}
	defer active.Done()
	entered := make(chan struct{})
	proceed := make(chan struct{})
	finish := sync.OnceFunc(func() { close(proceed) })
	defer finish()
	classifying := sync.OnceFunc(func() { close(entered) })
	staged := make(chan error, 1)
	match := func(scope any) bool { return scope == "affected" }
	go func() {
		pub, err := m.PrepareScopedPublication(t.Context(), nil, match, func(scope any) bool {
			classifying()
			<-proceed
			return match(scope)
		})
		if pub != nil {
			pub.CommitWith(nil)
			pub.Release()
		}
		staged <- err
	}()
	<-entered
	unrelated := make(chan error, 1)
	go func() {
		_, other, err := m.SelectScopedWith(nil, "unrelated")
		if other != nil {
			other.Done()
		}
		unrelated <- err
	}()
	select {
	case err := <-unrelated:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("classification held the selection lock")
	}
	if err := active.Begin(); err != nil {
		t.Fatalf("preexisting lease could not begin during classification: %v", err)
	}
	finish()
	deadline := time.After(time.Second)
	for {
		m.mu.Lock()
		draining := m.scopedDraining
		m.mu.Unlock()
		if draining == 1 {
			break
		}
		select {
		case err := <-staged:
			t.Fatalf("publication missed the lease that began during classification: %v", err)
		case <-deadline:
			t.Fatal("publication did not reconcile the active lease")
		case <-time.After(time.Millisecond):
		}
	}
	active.Done()
	if err := <-staged; err != nil {
		t.Fatal(err)
	}
	if err := lease.Begin(); !errors.Is(err, ErrTransition) {
		t.Fatalf("affected lease was not revoked at publication: %v", err)
	}
}

func TestLiveScopeClassificationDoesNotHoldEitherSelectionLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	makeManager := func() *Manager {
		t.Helper()
		m, err := NewManager(4, 4)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		return m
	}
	outer, inner := makeManager(), makeManager()
	classifying, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	fence := func(scope any) bool {
		if scope != "affected" {
			return false
		}
		close(classifying)
		<-finish
		return true
	}
	publication, err := inner.PrepareScopedPublication(ctx, nil, fence, func(any) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	defer publication.Release()
	selectBoth := func(scope string, pin func()) error {
		a, b := SelectScopedPair(outer, inner, scope, pin)
		for _, result := range []Selection{a, b} {
			if result.Lease != nil {
				result.Lease.Done()
			}
		}
		return errors.Join(a.Err, b.Err)
	}
	affected := make(chan error, 1)
	pins := 0
	go func() { affected <- selectBoth("affected", func() { pins++ }) }()
	select {
	case <-classifying:
	case <-ctx.Done():
		t.Fatal("request never reached the live fence")
	}
	unrelated := make(chan error, 1)
	go func() { unrelated <- selectBoth("unrelated", nil) }()
	select {
	case err := <-unrelated:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("live fence classification held a selection lock")
	}
	publication.Release()
	release()
	if err := <-affected; err != nil || pins != 1 {
		t.Fatalf("removed fence returned a stale refusal or pinned more than once: err=%v, pins=%d", err, pins)
	}
}

// Scoped publications reject invalid input and concurrent transitions, and a
// drain that is canceled or outlives the manager lifts the fence and keeps
// every lease.
func TestScopedPublicationRefusalsAndAbort(t *testing.T) {
	all := func(any) bool { return true }
	m, err := NewManager(4, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.PrepareScopedPublication(t.Context(), nil, nil, all); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil predicate: %v", err)
	}
	if _, _, err := m.SelectScopedWith(nil, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil scope: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.PrepareScopedPublication(canceled, nil, all, all); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context: %v", err)
	}
	if _, err := m.PrepareScopedPublication(t.Context(), &Policy{Rate: -1}, all, all); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid policy: %v", err)
	}

	// A begun lease the candidate would pace is drained; the drain times out
	// and the fence lifts with the lease intact.
	_, lease, err := m.SelectScopedWith(nil, "PUT")
	if err != nil {
		t.Fatal(err)
	}
	if err := lease.Begin(); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stop()
	if _, err := m.PrepareScopedPublication(short, &Policy{Rate: 1 << 20, Burst: 1 << 20}, all, all); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drain timeout: %v", err)
	}
	if _, other, err := m.SelectScopedWith(nil, "PUT"); err != nil {
		t.Fatalf("fence not lifted after abort: %v", err)
	} else {
		other.Done()
	}

	// While one publication is prepared, another is refused.
	held, err := m.PrepareScopedPublication(t.Context(), nil, func(any) bool { return false }, func(any) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PrepareScopedPublication(t.Context(), nil, all, all); !errors.Is(err, ErrTransition) {
		t.Fatalf("concurrent publication: %v", err)
	}
	held.Release()

	// Closing the manager during a drain aborts the publication.
	result := make(chan error, 1)
	go func() {
		_, err := m.PrepareScopedPublication(t.Context(), nil, all, all)
		result <- err
	}()
	for {
		if _, _, err := m.SelectScopedWith(nil, "GET"); errors.Is(err, ErrTransition) {
			break
		} else if err == nil {
			time.Sleep(time.Millisecond)
		}
	}
	m.Close()
	if err := <-result; !errors.Is(err, ErrClosed) {
		t.Fatalf("closed during drain: %v", err)
	}
	if _, err := m.PrepareScopedPublication(t.Context(), nil, all, all); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed manager: %v", err)
	}
	if _, _, err := m.SelectScopedWith(nil, "PUT"); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed selection: %v", err)
	}
	lease.Done()
}
