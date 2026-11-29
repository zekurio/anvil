package controlapi

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/zekurio/anvil/pkg/config"
	"github.com/zekurio/anvil/pkg/domain"
	"github.com/zekurio/anvil/pkg/store"
)

type recoveryStore struct {
	Store
	stale, all store.StaleRecovery
	calls      []string
}

func (s *recoveryStore) RecoverStaleJobs(context.Context, int, time.Time) (store.StaleRecovery, error) {
	s.calls = append(s.calls, "stale")
	return s.stale, nil
}

func (s *recoveryStore) RecoverAllLeasedJobs(context.Context, int, time.Time) (store.StaleRecovery, error) {
	s.calls = append(s.calls, "all")
	return s.all, nil
}

// Recovery stops the worker that held each released lease, by its worker
// id: the job itself may already be leased to another worker that must keep
// running.
func TestRecoveryStopsTheWorkersOfReleasedLeases(t *testing.T) {
	released := []store.ReleasedLease{{JobID: 1, WorkerID: "anvil-worker-3"}, {JobID: 2, WorkerID: "anvil-worker-5"}}
	state := &recoveryStore{
		stale: store.StaleRecovery{Recovered: 2, Released: released},
		all:   store.StaleRecovery{Recovered: 1, Released: released[:1]},
	}
	var stopped []string
	service := Service{
		Store:  state,
		Config: func() config.Config { return config.Default() },
		CancelLease: func(worker string) bool {
			stopped = append(stopped, worker)
			return true
		},
		CancelRunningJob: func(domain.JobID) bool {
			t.Error("recovery stopped every worker of a job")
			return false
		},
	}
	recovered, err := service.RecoverStaleJobs(context.Background())
	if err != nil || recovered != 2 {
		t.Fatalf("RecoverStaleJobs = %d, %v", recovered, err)
	}
	if !slices.Equal(stopped, []string{"anvil-worker-3", "anvil-worker-5"}) {
		t.Fatalf("stopped workers = %v", stopped)
	}
	stopped = nil
	recovered, err = service.RecoverAllLeasedJobs(context.Background())
	if err != nil || recovered != 1 || !slices.Equal(stopped, []string{"anvil-worker-3"}) {
		t.Fatalf("RecoverAllLeasedJobs = %d, %v, stopped %v", recovered, err, stopped)
	}
	if !slices.Equal(state.calls, []string{"stale", "all"}) {
		t.Fatalf("store calls = %v", state.calls)
	}
}
