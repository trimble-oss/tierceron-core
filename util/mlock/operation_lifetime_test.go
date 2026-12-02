package mlock

import (
	"errors"
	"sync"
	"testing"
)

func TestOperationLifetimeReleasesOnlyWhenIdle(t *testing.T) {
	var lifetime operationLifetime
	releases := 0
	want := errors.New("release failed")
	release := func() error {
		releases++
		if lifetime.active != 0 {
			t.Error("reclamation ran while an operation was active")
		}
		return want
	}
	first := lifetime.begin(release)
	second := lifetime.begin(release)
	if err := first(); err != nil || releases != 0 {
		t.Fatal("ending an overlapping operation triggered reclamation")
	}
	if err := first(); err != nil || lifetime.active != 1 {
		t.Fatal("ending an operation twice changed the active count")
	}
	if err := second(); !errors.Is(err, want) || releases != 1 {
		t.Fatal("last operation did not report reclamation failure")
	}
	if err := second(); !errors.Is(err, want) || releases != 1 {
		t.Fatal("repeated end did not preserve the result")
	}
}

func TestOperationLifetimeBlocksAdmissionDuringReclamation(t *testing.T) {
	var lifetime operationLifetime
	releasing := make(chan struct{})
	resume := make(chan struct{})
	end := lifetime.begin(func() error {
		close(releasing)
		<-resume
		return nil
	})
	ended := make(chan error, 1)
	go func() { ended <- end() }()
	<-releasing
	if lifetime.TryLock() {
		lifetime.Unlock()
		t.Error("reclamation did not hold the admission mutex")
	}

	entered := make(chan struct{})
	nextEnded := make(chan error, 1)
	go func() {
		nextEnd := lifetime.begin(func() error { return nil })
		close(entered)
		nextEnded <- nextEnd()
	}()
	select {
	case <-entered:
		t.Error("new operation entered during reclamation")
	default:
	}
	close(resume)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if err := <-nextEnded; err != nil {
		t.Fatal(err)
	}
}

func TestOperationLifetimeConcurrentEnds(t *testing.T) {
	var lifetime operationLifetime
	releases := 0
	release := func() error {
		releases++
		return nil
	}
	const operations = 32
	ends := make([]func() error, operations)
	for i := range ends {
		ends[i] = lifetime.begin(release)
	}
	var workers sync.WaitGroup
	for _, end := range ends {
		for range 2 {
			workers.Go(func() {
				if err := end(); err != nil {
					t.Error(err)
				}
			})
		}
	}
	workers.Wait()
	if lifetime.active != 0 || releases != 1 {
		t.Fatalf("got %d active operations and %d reclamations", lifetime.active, releases)
	}
}
