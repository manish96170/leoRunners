package controller

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/leo-runners/ci-platform/controller/internal/github"
	"github.com/leo-runners/ci-platform/controller/internal/providers"
	"github.com/leo-runners/ci-platform/controller/internal/state"
)

// A runner created for a job that was cancelled while queued ran nothing. These
// tests pin when the controller may release such an idle runner, and, as
// important, everything it must never terminate.

var idleStart = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

type fakeGitHubRunners struct {
	runners []github.JITRunner
	err     error
	calls   int
}

func (f *fakeGitHubRunners) list(context.Context) ([]github.JITRunner, error) {
	f.calls++
	return f.runners, f.err
}

func online(name string, busy bool) github.JITRunner {
	return github.JITRunner{ID: int64(len(name)), Name: name, Status: "online", Busy: busy}
}

func idleService(t *testing.T, gh *fakeGitHubRunners) (*Service, *providers.FakeProvider) {
	t.Helper()
	svc, provider := queueTwo(t)
	svc.IdleRunners = gh.list
	svc.IdleAfter = time.Minute
	return svc, provider
}

func cancelQueued(t *testing.T, svc *Service, id int) {
	t.Helper()
	event := workflowEvent(t, endedPayload("cancelled", id, ""), fmt.Sprintf("cancel-%d", id))
	if err := svc.HandleWorkflowJob(context.Background(), event); err != nil {
		t.Fatal(err)
	}
}

// Jobs 10 and 20 each got a runner; 20 is cancelled while queued; 10 is cancelled
// too so nothing is waiting.
func TestIdleRunnerOfACancelledJobIsReleasedAfterTheGracePeriod(t *testing.T) {
	gh := &fakeGitHubRunners{runners: []github.JITRunner{online("leo-runner-10-1", false), online("leo-runner-20-1", false)}}
	svc, provider := idleService(t, gh)
	cancelQueued(t, svc, 10)
	cancelQueued(t, svc, 20)

	released, err := svc.ReleaseIdleRunners(context.Background(), idleStart)
	if err != nil || len(released) != 0 || provider.Active() != 2 {
		t.Fatalf("first sight: released=%v err=%v active=%d, want nothing released yet", released, err, provider.Active())
	}
	released, err = svc.ReleaseIdleRunners(context.Background(), idleStart.Add(30*time.Second))
	if err != nil || len(released) != 0 || provider.Active() != 2 {
		t.Fatalf("inside the grace period: released=%v err=%v active=%d", released, err, provider.Active())
	}
	released, err = svc.ReleaseIdleRunners(context.Background(), idleStart.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(released) != 2 || provider.Active() != 0 {
		t.Fatalf("after the grace period: released=%v active=%d, want both idle runners released", released, provider.Active())
	}
	for _, number := range []int{10, 20} {
		if got := runnerOfJob(t, svc, number).State; got != state.RunnerTerminated {
			t.Fatalf("runner for job %d is %s, want terminated", number, got)
		}
	}
}

func TestABusyRunnerIsNeverReleased(t *testing.T) {
	gh := &fakeGitHubRunners{runners: []github.JITRunner{online("leo-runner-10-1", true), online("leo-runner-20-1", false)}}
	svc, provider := idleService(t, gh)
	// Job 20 was cancelled while queued. Its runner is idle. The runner made for
	// job 10 is busy running some job, whatever job 10 itself did.
	cancelQueued(t, svc, 20)
	cancelQueued(t, svc, 10)
	svc.ReleaseIdleRunners(context.Background(), idleStart)
	released, err := svc.ReleaseIdleRunners(context.Background(), idleStart.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(released) != 1 || provider.Active() != 1 {
		t.Fatalf("released=%v active=%d, want only the idle runner released", released, provider.Active())
	}
	if got := runnerOfJob(t, svc, 10).State; got == state.RunnerTerminated {
		t.Fatal("a busy runner was terminated")
	}
	if got := runnerOfJob(t, svc, 20).State; got != state.RunnerTerminated {
		t.Fatalf("idle runner is %s, want terminated", got)
	}
}

func TestARunnerThatBecomesBusyRestartsTheClock(t *testing.T) {
	gh := &fakeGitHubRunners{runners: []github.JITRunner{online("leo-runner-10-1", false), online("leo-runner-20-1", false)}}
	svc, provider := idleService(t, gh)
	cancelQueued(t, svc, 10)
	cancelQueued(t, svc, 20)
	svc.ReleaseIdleRunners(context.Background(), idleStart)
	gh.runners = []github.JITRunner{online("leo-runner-10-1", true), online("leo-runner-20-1", true)}
	svc.ReleaseIdleRunners(context.Background(), idleStart.Add(40*time.Second))
	gh.runners = []github.JITRunner{online("leo-runner-10-1", false), online("leo-runner-20-1", false)}
	released, _ := svc.ReleaseIdleRunners(context.Background(), idleStart.Add(90*time.Second))
	if len(released) != 0 || provider.Active() != 2 {
		t.Fatalf("released=%v active=%d: idle time must count from when the runner last became idle", released, provider.Active())
	}
}

func TestNothingIsReleasedWhileAJobIsStillWaiting(t *testing.T) {
	gh := &fakeGitHubRunners{runners: []github.JITRunner{online("leo-runner-10-1", false), online("leo-runner-20-1", false)}}
	svc, provider := idleService(t, gh)
	cancelQueued(t, svc, 10) // job 20 is still queued and will take an idle runner
	svc.ReleaseIdleRunners(context.Background(), idleStart)
	released, err := svc.ReleaseIdleRunners(context.Background(), idleStart.Add(10*time.Minute))
	if err != nil || len(released) != 0 || provider.Active() != 2 {
		t.Fatalf("released=%v err=%v active=%d, want everything kept for the waiting job", released, err, provider.Active())
	}
}

func TestARunnerStillRegisteringOrOfflineIsNeverReleased(t *testing.T) {
	for name, runners := range map[string][]github.JITRunner{
		"not listed yet": nil,
		"offline":        {{ID: 1, Name: "leo-runner-10-1", Status: "offline"}, {ID: 2, Name: "leo-runner-20-1", Status: "offline"}},
	} {
		t.Run(name, func(t *testing.T) {
			gh := &fakeGitHubRunners{runners: runners}
			svc, provider := idleService(t, gh)
			cancelQueued(t, svc, 10)
			cancelQueued(t, svc, 20)
			svc.ReleaseIdleRunners(context.Background(), idleStart)
			released, err := svc.ReleaseIdleRunners(context.Background(), idleStart.Add(10*time.Minute))
			if err != nil || len(released) != 0 || provider.Active() != 2 {
				t.Fatalf("released=%v err=%v active=%d, want nothing released", released, err, provider.Active())
			}
		})
	}
}

func TestARunnerTheControllerDidNotCreateIsNeverReleased(t *testing.T) {
	gh := &fakeGitHubRunners{runners: []github.JITRunner{online("someone-elses-runner", false), online("leo-runner-999-1", false)}}
	svc, provider := idleService(t, gh)
	cancelQueued(t, svc, 10)
	cancelQueued(t, svc, 20)
	svc.ReleaseIdleRunners(context.Background(), idleStart)
	released, err := svc.ReleaseIdleRunners(context.Background(), idleStart.Add(10*time.Minute))
	if err != nil || len(released) != 0 || provider.Active() != 2 {
		t.Fatalf("released=%v err=%v active=%d: only runners with a record may be touched", released, err, provider.Active())
	}
}

func TestAGitHubFailureReleasesNothing(t *testing.T) {
	gh := &fakeGitHubRunners{runners: []github.JITRunner{online("leo-runner-10-1", false), online("leo-runner-20-1", false)}}
	svc, provider := idleService(t, gh)
	cancelQueued(t, svc, 10)
	cancelQueued(t, svc, 20)
	svc.ReleaseIdleRunners(context.Background(), idleStart)
	gh.err = errors.New("GitHub unavailable")
	released, err := svc.ReleaseIdleRunners(context.Background(), idleStart.Add(10*time.Minute))
	if err == nil || len(released) != 0 || provider.Active() != 2 {
		t.Fatalf("released=%v err=%v active=%d, want the error reported and nothing terminated", released, err, provider.Active())
	}
}

func TestReleasingIsOffUnlessConfigured(t *testing.T) {
	svc, provider := queueTwo(t)
	cancelQueued(t, svc, 10)
	cancelQueued(t, svc, 20)
	released, err := svc.ReleaseIdleRunners(context.Background(), idleStart.Add(time.Hour))
	if err != nil || len(released) != 0 || provider.Active() != 2 {
		t.Fatalf("released=%v err=%v active=%d, want no action without a GitHub source", released, err, provider.Active())
	}
}

// The runner is idle when listed first, then takes a job before the controller
// terminates it. The list is read again right before termination.
func TestARunnerThatTookAJobAtTheLastMomentIsKept(t *testing.T) {
	gh := &fakeGitHubRunners{runners: []github.JITRunner{online("leo-runner-10-1", false), online("leo-runner-20-1", false)}}
	svc, provider := idleService(t, gh)
	cancelQueued(t, svc, 10)
	cancelQueued(t, svc, 20)
	svc.ReleaseIdleRunners(context.Background(), idleStart)
	calls := 0
	svc.IdleRunners = func(context.Context) ([]github.JITRunner, error) {
		calls++
		if calls == 1 {
			return gh.runners, nil
		}
		return []github.JITRunner{online("leo-runner-10-1", true), online("leo-runner-20-1", false)}, nil
	}
	released, err := svc.ReleaseIdleRunners(context.Background(), idleStart.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(released) != 1 || provider.Active() != 1 {
		t.Fatalf("released=%v active=%d, want only the runner still idle on the second look", released, provider.Active())
	}
	if got := runnerOfJob(t, svc, 10).State; got == state.RunnerTerminated {
		t.Fatal("a runner that had just taken a job was terminated")
	}
}

func TestGitHubIdleSourceListsEachAllowedRepositoryOrOrganization(t *testing.T) {
	client, recorded := fakeGitHub(t)
	repoSource := NewGitHubIdleSource(client, false, []string{"acme"}, []string{"acme/widgets", "acme/gadgets", "bad-entry"})
	got, err := repoSource(context.Background())
	if err != nil || len(got) != 2 {
		t.Fatalf("runners = %v, error = %v", got, err)
	}
	orgSource := NewGitHubIdleSource(client, true, []string{"acme"}, []string{"acme/widgets"})
	if _, err := orgSource(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /repos/acme/widgets/actions/runners", "GET /repos/acme/gadgets/actions/runners", "GET /orgs/acme/actions/runners"}
	seen := recorded.seen()
	if len(seen) != len(want) {
		t.Fatalf("calls = %v, want %v", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("calls = %v, want %v", seen, want)
		}
	}
}

func TestGitHubIdleSourceWithNothingToListIsAnError(t *testing.T) {
	client, _ := fakeGitHub(t)
	if _, err := NewGitHubIdleSource(client, false, nil, nil)(context.Background()); err == nil {
		t.Fatal("expected an error when no repository or organization is configured")
	}
}
