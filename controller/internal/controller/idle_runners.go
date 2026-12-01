package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/leo-runners/ci-platform/controller/internal/github"
	"github.com/leo-runners/ci-platform/controller/internal/state"
)

// IdleRunnerSource lists the self-hosted runners GitHub reports in the scope the
// controller serves.
type IdleRunnerSource func(ctx context.Context) ([]github.JITRunner, error)

// ReleaseIdleRunners terminates runners the controller created that have
// nothing to do, and returns their IDs.
//
// A runner is created for each queued job, but GitHub gives a job to any idle
// runner, so a job cancelled while queued leaves its runner idle with nobody to
// run. Without this it waits for another job or for its lifetime.
//
// A runner is released only when all of these hold:
//   - No job is waiting (queued, provisioning or assigned). An idle runner then
//     has no one to serve, and a new job creates its own runner.
//   - GitHub lists a runner with the name the controller gave it, online, and
//     not busy. A runner still registering, offline, or busy is never touched,
//     and neither is a runner without a record here.
//   - It has been seen idle for IdleAfter, counted from when it last became idle.
//   - A second look at GitHub, taken right before terminating, still shows it
//     online and not busy.
//
// Any GitHub error releases nothing.
func (s *Service) ReleaseIdleRunners(ctx context.Context, now time.Time) ([]string, error) {
	if s.IdleRunners == nil || s.State == nil {
		return nil, nil
	}
	jobs, err := s.State.ListJobs(ctx)
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	for _, job := range jobs {
		if job.State == state.JobQueued || job.State == state.JobProvisioning || job.State == state.JobAssigned {
			s.forgetIdle(nil)
			return nil, nil
		}
	}
	listed, err := s.IdleRunners(ctx)
	if err != nil {
		return nil, fmt.Errorf("list GitHub runners: %w", err)
	}
	idle := idleNames(listed)

	candidates, err := s.runnersByGitHubName(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	for name := range candidates {
		if idle[name] {
			seen[name] = true
		}
	}
	due := s.markIdle(seen, now)
	if len(due) == 0 {
		return nil, nil
	}

	listed, err = s.IdleRunners(ctx)
	if err != nil {
		return nil, fmt.Errorf("list GitHub runners: %w", err)
	}
	idle = idleNames(listed)

	var released []string
	var errs []error
	for _, name := range due {
		if !idle[name] {
			continue
		}
		target := candidates[name]
		if err := s.terminateRunnerRecord(ctx, target.runner, target.lease); err != nil {
			errs = append(errs, fmt.Errorf("release idle runner %s: %w", name, err))
			continue
		}
		s.forgetIdleName(name)
		released = append(released, target.runner.ID)
	}
	return released, errors.Join(errs...)
}

type idleCandidate struct {
	runner state.Runner
	lease  state.Lease
}

// runnersByGitHubName maps the GitHub name of each live runner the controller
// created to its records. The name is "<prefix>-<job number>-<attempt>", built
// from the job the runner was created for.
func (s *Service) runnersByGitHubName(ctx context.Context) (map[string]idleCandidate, error) {
	leases, err := s.State.ListLeases(ctx)
	if err != nil {
		return nil, fmt.Errorf("list leases: %w", err)
	}
	prefix := s.RunnerNamePrefix
	if prefix == "" {
		prefix = "leo-runner"
	}
	out := make(map[string]idleCandidate)
	for _, lease := range leases {
		runner, err := s.State.GetRunner(ctx, lease.RunnerID)
		if errors.Is(err, state.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if runner.State == state.RunnerTerminated || runner.State == state.RunnerTerminating {
			continue
		}
		job, err := s.State.GetJob(ctx, lease.JobID)
		if errors.Is(err, state.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[fmt.Sprintf("%s-%d-%d", prefix, job.JobID, job.Attempt)] = idleCandidate{runner: runner, lease: lease}
	}
	return out, nil
}

func idleNames(listed []github.JITRunner) map[string]bool {
	idle := make(map[string]bool, len(listed))
	for _, runner := range listed {
		if strings.EqualFold(runner.Status, "online") && !runner.Busy {
			idle[runner.Name] = true
		}
	}
	return idle
}

// markIdle records which runners are idle now, drops the ones that are not, and
// returns those that have been idle for IdleAfter.
func (s *Service) markIdle(idleNow map[string]bool, now time.Time) []string {
	s.idleMu.Lock()
	defer s.idleMu.Unlock()
	if s.idleSince == nil {
		s.idleSince = make(map[string]time.Time)
	}
	for name := range s.idleSince {
		if !idleNow[name] {
			delete(s.idleSince, name)
		}
	}
	var due []string
	for name := range idleNow {
		since, known := s.idleSince[name]
		if !known {
			s.idleSince[name] = now
			since = now
		}
		if now.Sub(since) >= s.IdleAfter {
			due = append(due, name)
		}
	}
	return due
}

func (s *Service) forgetIdle(keep map[string]bool) {
	s.idleMu.Lock()
	defer s.idleMu.Unlock()
	for name := range s.idleSince {
		if !keep[name] {
			delete(s.idleSince, name)
		}
	}
}

func (s *Service) forgetIdleName(name string) {
	s.idleMu.Lock()
	defer s.idleMu.Unlock()
	delete(s.idleSince, name)
}

// NewGitHubIdleSource lists runners from GitHub for the configured scope: every
// allowed organization at organization scope, every allowed repository (as
// owner/name) otherwise. The result may repeat a runner; names are unique.
func NewGitHubIdleSource(client *github.Client, organization bool, organizations, repositories []string) IdleRunnerSource {
	return func(ctx context.Context) ([]github.JITRunner, error) {
		var all []github.JITRunner
		var targets int
		if organization {
			for _, org := range organizations {
				targets++
				listed, err := client.ListOrganizationRunners(ctx, org)
				if err != nil {
					return nil, err
				}
				all = append(all, listed...)
			}
		} else {
			for _, full := range repositories {
				owner, repo, ok := strings.Cut(full, "/")
				if !ok {
					continue
				}
				targets++
				listed, err := client.ListRunners(ctx, owner, repo)
				if err != nil {
					return nil, err
				}
				all = append(all, listed...)
			}
		}
		if targets == 0 {
			return nil, errors.New("no allowed organization or repository to list runners for")
		}
		return all, nil
	}
}
